package proxy

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const eventStreamType = "application/vnd.amazon.eventstream"

// bedrockException is the frame Bedrock sends when a stream fails part way:
// the exception type is a header and the payload carries the message.
func bedrockException(exceptionType, message string) []byte {
	return eventStreamFrame([][2]string{
		{":exception-type", exceptionType},
		{":content-type", "application/json"},
		{":message-type", "exception"},
	}, []byte(`{"message":"`+message+`"}`))
}

// partialStream is the start of a response that never finishes.
func partialStream() []byte {
	return bedrockStream(
		`{"type":"message_start","message":{"role":"assistant","usage":{"input_tokens":10}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"half an ans"}}`,
	)
}

// wantFallbackReason fails unless doc degraded with a reason containing each
// of wants.
func wantFallbackReason(t *testing.T, doc FormattedCapture, wants ...string) {
	t.Helper()
	if doc.RawFallback == nil {
		t.Fatalf("RawFallback is nil, Response = %+v", doc.Response)
	}
	for _, want := range wants {
		if !strings.Contains(doc.RawFallback.Reason, want) {
			t.Errorf("Reason = %q, want it to contain %q", doc.RawFallback.Reason, want)
		}
	}
}

// wantPartialResponse fails unless doc kept what partialStream carried.
func wantPartialResponse(t *testing.T, doc FormattedCapture) {
	t.Helper()
	if doc.Response == nil {
		t.Fatal("Response is nil, want the events decoded before the failure")
	}
	if got := mustBlock(t, doc.Response.Content, 0, "text").Text; got != "half an ans" {
		t.Errorf("Text = %q, want %q", got, "half an ans")
	}
}

func TestProxy_BedrockExceptionFrameDegradesNamingTheException(t *testing.T) {
	body := append(partialStream(), bedrockException("throttlingException", "Too many requests")...)

	doc := captureOf(t, eventStreamType, body)

	wantFallbackReason(t, doc, "throttlingException", "Too many requests")
	wantPartialResponse(t, doc)
}

// An exception can be the very first frame, with nothing decoded before it.
func TestProxy_BedrockExceptionOnlyStream(t *testing.T) {
	doc := captureOf(t, eventStreamType, bedrockException("modelTimeoutException", "Model timed out"))

	wantFallbackReason(t, doc, "modelTimeoutException", "Model timed out")
	if doc.Response != nil {
		t.Errorf("Response = %+v, want nil", doc.Response)
	}
}

// The event-stream protocol's other failure frame: code and message are both
// headers, and there is no payload.
func TestProxy_BedrockErrorFrameDegradesNamingTheError(t *testing.T) {
	frame := eventStreamFrame([][2]string{
		{":error-code", "InternalError"},
		{":error-message", "An internal error occurred"},
		{":message-type", "error"},
	}, nil)

	doc := captureOf(t, eventStreamType, append(partialStream(), frame...))

	wantFallbackReason(t, doc, "upstream stream failed with InternalError: An internal error occurred")
	wantPartialResponse(t, doc)
}

func TestBuildFormatted_BadRequestBodyDoesNotHideStreamException(t *testing.T) {
	body := bedrockException("throttlingException", "Too many requests")

	doc := buildFormatted([]byte("not json"), body, testReq(nil), 200)

	wantFallbackReason(t, *doc, "request body is not valid JSON", "throttlingException", "Too many requests")
}

func TestProxy_BedrockPlainErrorBodyShownAsUpstreamError(t *testing.T) {
	// AWS capitalises the member for some errors, such as access denied.
	for _, body := range []string{
		`{"message":"Too many requests, please wait before trying again."}`,
		`{"Message":"Too many requests, please wait before trying again."}`,
	} {
		doc := captureOf(t, "application/json", []byte(body))

		wantFallbackReason(t, doc, "upstream returned an error", "Too many requests, please wait before trying again.")
		if doc.RawFallback.Response != body {
			t.Errorf("RawFallback.Response = %q, want %q", doc.RawFallback.Response, body)
		}
		if doc.Response != nil {
			t.Errorf("Response = %+v, want nil", doc.Response)
		}
	}
}

// brokenStreams are partialStream followed by a frame that can't be decoded.
func brokenStreams() map[string][]byte {
	next := bedrockChunk(`{"type":"message_stop"}`)
	badChecksum := bytes.Clone(next)
	badChecksum[len(badChecksum)-1] ^= 0xff
	badPrelude := bytes.Clone(next)
	badPrelude[0] ^= 0xff
	return map[string][]byte{
		"cut off inside a frame":   append(partialStream(), next[:len(next)-7]...),
		"cut off inside a prelude": append(partialStream(), next[:5]...),
		"corrupt message checksum": append(partialStream(), badChecksum...),
		"corrupt prelude":          append(partialStream(), badPrelude...),
	}
}

func TestProxy_BrokenBedrockStreamKeepsWhatDecoded(t *testing.T) {
	for name, body := range brokenStreams() {
		t.Run(name, func(t *testing.T) {
			doc := captureOf(t, eventStreamType, body)

			wantFallbackReason(t, doc, "event stream is")
			wantPartialResponse(t, doc)
		})
	}
}

func TestProxy_BedrockStreamBrokenInFirstFrameFallsBackToRaw(t *testing.T) {
	first := bedrockChunk(`{"type":"message_start","message":{"role":"assistant"}}`)

	doc := captureOf(t, eventStreamType, first[:len(first)-7])

	wantFallbackReason(t, doc, "truncated")
	if doc.Response != nil {
		t.Errorf("Response = %+v, want nil", doc.Response)
	}
}

func TestProxy_FailedBedrockStreamReachesCallerUntouched(t *testing.T) {
	bodies := brokenStreams()
	bodies["exception"] = append(partialStream(), bedrockException("validationException", "bad input")...)

	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", eventStreamType)
				w.Write(body)
			}))
			defer upstream.Close()
			proxySrv := newTestProxyWithLogsDir(t, upstream, t.TempDir())
			defer proxySrv.Close()

			resp, err := http.Post(proxySrv.URL+bedrockPath, "application/json", strings.NewReader(`{"messages":[]}`))
			if err != nil {
				t.Fatalf("request through proxy failed: %v", err)
			}
			defer resp.Body.Close()
			got, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatalf("failed to read body: %v", err)
			}
			if resp.StatusCode != http.StatusOK || !bytes.Equal(got, body) {
				t.Errorf("caller got status %d body %q, want 200 and %q", resp.StatusCode, got, body)
			}
		})
	}
}
