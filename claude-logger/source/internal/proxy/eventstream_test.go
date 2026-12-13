package proxy

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// eventStreamFrame encodes one AWS event-stream message: total length,
// headers length, prelude CRC, string headers (name/value pairs, in order),
// payload, message CRC.
func eventStreamFrame(headers [][2]string, payload []byte) []byte {
	var h bytes.Buffer
	for _, kv := range headers {
		h.WriteByte(byte(len(kv[0])))
		h.WriteString(kv[0])
		h.WriteByte(7) // header value type: string
		binary.Write(&h, binary.BigEndian, uint16(len(kv[1])))
		h.WriteString(kv[1])
	}
	frame := binary.BigEndian.AppendUint32(nil, uint32(12+h.Len()+len(payload)+4))
	frame = binary.BigEndian.AppendUint32(frame, uint32(h.Len()))
	frame = binary.BigEndian.AppendUint32(frame, crc32.ChecksumIEEE(frame))
	frame = append(frame, h.Bytes()...)
	frame = append(frame, payload...)
	return binary.BigEndian.AppendUint32(frame, crc32.ChecksumIEEE(frame))
}

// bedrockChunk wraps one Anthropic stream event (JSON) the way Bedrock does:
// a "chunk" event frame whose payload carries the event base64-encoded.
func bedrockChunk(event string) []byte {
	payload := `{"bytes":"` + base64.StdEncoding.EncodeToString([]byte(event)) + `"}`
	return eventStreamFrame([][2]string{
		{":event-type", "chunk"},
		{":content-type", "application/json"},
		{":message-type", "event"},
	}, []byte(payload))
}

// bedrockStream builds a whole Bedrock response body from Anthropic events.
func bedrockStream(events ...string) []byte {
	var body []byte
	for _, ev := range events {
		body = append(body, bedrockChunk(ev)...)
	}
	return body
}

const bedrockPath = "/model/eu.anthropic.claude-x-v1%3A0/invoke-with-response-stream"

// captureOf sends one model turn through a proxy whose upstream answers with
// body, and returns the formatted.json written for it.
func captureOf(t *testing.T, contentType string, body []byte) FormattedCapture {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(captureDirOf(t, contentType, body), "formatted.json"))
	if err != nil {
		t.Fatalf("failed to read formatted.json: %v", err)
	}
	var doc FormattedCapture
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("formatted.json did not parse: %v", err)
	}
	return doc
}

// captureDirOf sends one model turn through a proxy whose upstream answers
// with body, and returns the capture directory written for it.
func captureDirOf(t *testing.T, contentType string, body []byte) string {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.Write(body)
		w.(http.Flusher).Flush()
	}))
	defer upstream.Close()

	logsDir := t.TempDir()
	proxySrv := newTestProxyWithLogsDir(t, upstream, logsDir)

	resp, err := http.Post(proxySrv.URL+bedrockPath, "application/json", strings.NewReader(`{"messages":[]}`))
	if err != nil {
		t.Fatalf("request through proxy failed: %v", err)
	}
	io.ReadAll(resp.Body)
	resp.Body.Close()
	// Close waits for the handler to return, so the capture is complete.
	proxySrv.Close()

	dirs := captureDirs(t, logsDir)
	if len(dirs) != 1 {
		t.Fatalf("got %d capture directories, want 1: %v", len(dirs), dirs)
	}
	return dirs[0]
}

func TestProxy_WritesRawAndDecodedBedrockResponse(t *testing.T) {
	body := bedrockStream(
		`{"type":"message_start","message":{"role":"assistant"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"a\nb <"}}`,
		`{"type":"message_stop"}`,
	)
	dir := captureDirOf(t, "application/vnd.amazon.eventstream", body)

	raw, err := os.ReadFile(filepath.Join(dir, "response.raw"))
	if err != nil {
		t.Fatalf("failed to read response.raw: %v", err)
	}
	if !bytes.Equal(raw, body) {
		t.Errorf("response.raw = %q, want the exact bytes received %q", raw, body)
	}

	decoded, err := os.ReadFile(filepath.Join(dir, "response.decoded"))
	if err != nil {
		t.Fatalf("failed to read response.decoded: %v", err)
	}
	want := "event: message_start\n" +
		`data: {"type":"message_start","message":{"role":"assistant"}}` + "\n\n" +
		"event: content_block_delta\n" +
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"a\nb <"}}` + "\n\n" +
		"event: message_stop\n" +
		`data: {"type":"message_stop"}` + "\n\n"
	if string(decoded) != want {
		t.Errorf("response.decoded = %q, want %q", decoded, want)
	}
}

func TestProxy_DecodedSiblingOfGzippedBedrockStream(t *testing.T) {
	var compressed bytes.Buffer
	zw := gzip.NewWriter(&compressed)
	zw.Write(bedrockStream(`{"type":"message_stop"}`))
	zw.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		w.Write(compressed.Bytes())
	}))
	defer upstream.Close()
	logsDir := t.TempDir()
	proxySrv := newPreserveHostProxy(t, upstream, logsDir, false)

	resp, err := http.Post(proxySrv.URL+bedrockPath, "application/json", strings.NewReader(`{"messages":[]}`))
	if err != nil {
		t.Fatalf("request through proxy failed: %v", err)
	}
	io.ReadAll(resp.Body)
	resp.Body.Close()
	proxySrv.Close() // waits for the capture to be written

	dirs := captureDirs(t, logsDir)
	if len(dirs) != 1 {
		t.Fatalf("got %d capture directories, want 1: %v", len(dirs), dirs)
	}
	decoded, err := os.ReadFile(filepath.Join(dirs[0], "response.decoded"))
	if err != nil {
		t.Fatalf("failed to read response.decoded: %v", err)
	}
	if want := "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"; string(decoded) != want {
		t.Errorf("response.decoded = %q, want %q", decoded, want)
	}
}

func TestProxy_NoDecodedSiblingForAnthropicResponses(t *testing.T) {
	for name, tc := range map[string]struct{ contentType, body string }{
		"sse":  {"text/event-stream", "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"},
		"json": {"application/json", `{"role":"assistant","content":[]}`},
	} {
		t.Run(name, func(t *testing.T) {
			dir := captureDirOf(t, tc.contentType, []byte(tc.body))

			if _, err := os.Stat(filepath.Join(dir, "response.decoded")); !os.IsNotExist(err) {
				t.Errorf("stat response.decoded = %v, want it not to exist", err)
			}
		})
	}
}

func TestProxy_DecodesStreamedBedrockResponse(t *testing.T) {
	doc := captureOf(t, "application/vnd.amazon.eventstream", bedrockStream(
		`{"type":"message_start","message":{"role":"assistant","usage":{"input_tokens":10}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hel"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"lo"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_stop"}`,
	))

	if doc.Response == nil {
		t.Fatalf("Response is nil, rawFallback = %+v", doc.RawFallback)
	}
	if doc.Response.Role != "assistant" {
		t.Errorf("Role = %q, want assistant", doc.Response.Role)
	}
	if got := mustBlock(t, doc.Response.Content, 0, "text").Text; got != "hello" {
		t.Errorf("Text = %q, want hello", got)
	}
	if doc.RawFallback != nil {
		t.Errorf("RawFallback = %+v, want nil", doc.RawFallback)
	}
}

func TestProxy_BedrockStreamBlocksStopReasonAndUsage(t *testing.T) {
	doc := captureOf(t, "application/vnd.amazon.eventstream", bedrockStream(
		`{"type":"message_start","message":{"role":"assistant","usage":{"input_tokens":10,"cache_read_input_tokens":200,"cache_creation_input_tokens":30,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"need the "}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"weather"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"let me check"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{}}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"city\""}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":":\"NYC\"}"}}`,
		`{"type":"content_block_stop","index":2}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":42}}`,
		`{"type":"message_stop","amazon-bedrock-invocationMetrics":{"inputTokenCount":10}}`,
	))

	if doc.Response == nil {
		t.Fatalf("Response is nil, rawFallback = %+v", doc.RawFallback)
	}
	if len(doc.Response.Content) != 3 {
		t.Fatalf("got %d blocks, want 3: %+v", len(doc.Response.Content), doc.Response.Content)
	}
	if got := mustBlock(t, doc.Response.Content, 0, "thinking").Thinking; got != "need the weather" {
		t.Errorf("Thinking = %q, want %q", got, "need the weather")
	}
	if got := mustBlock(t, doc.Response.Content, 1, "text").Text; got != "let me check" {
		t.Errorf("Text = %q, want %q", got, "let me check")
	}
	tool := mustBlock(t, doc.Response.Content, 2, "tool_use")
	if tool.ID != "toolu_1" || tool.Name != "get_weather" {
		t.Errorf("tool_use = %+v, want id toolu_1 name get_weather", tool)
	}
	var input map[string]string
	if err := json.Unmarshal(tool.Input, &input); err != nil || input["city"] != "NYC" {
		t.Errorf("tool_use.Input = %s, want {\"city\":\"NYC\"}", tool.Input)
	}
	if doc.Response.StopReason != "tool_use" {
		t.Errorf("StopReason = %q, want tool_use", doc.Response.StopReason)
	}
	var usage map[string]int
	if err := json.Unmarshal(doc.Response.Usage, &usage); err != nil {
		t.Fatalf("Usage %s did not decode: %v", doc.Response.Usage, err)
	}
	want := map[string]int{"input_tokens": 10, "cache_read_input_tokens": 200, "cache_creation_input_tokens": 30, "output_tokens": 42}
	for k, v := range want {
		if usage[k] != v {
			t.Errorf("usage[%q] = %d, want %d", k, usage[k], v)
		}
	}
}

// Detection rests on the binary framing alone, so a misleading content type
// makes no difference.
func TestProxy_DetectsEventStreamByFramingNotContentType(t *testing.T) {
	doc := captureOf(t, "application/json", bedrockStream(
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"hi"}}`,
	))

	if doc.Response == nil {
		t.Fatalf("Response is nil, rawFallback = %+v", doc.RawFallback)
	}
	if got := mustBlock(t, doc.Response.Content, 0, "text").Text; got != "hi" {
		t.Errorf("Text = %q, want hi", got)
	}
}

func TestProxy_StreamsBedrockResponseUntouchedAsItArrives(t *testing.T) {
	const contentType = "application/vnd.amazon.eventstream"
	first := bedrockChunk(`{"type":"message_start","message":{"role":"assistant"}}`)
	second := bedrockChunk(`{"type":"message_stop"}`)

	// The upstream holds back the second frame until the caller has the
	// first, so a buffering proxy would time out rather than pass.
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.Write(first)
		w.(http.Flusher).Flush()
		select {
		case <-release:
			w.Write(second)
		case <-time.After(2 * time.Second):
		}
	}))
	defer upstream.Close()

	logsDir := t.TempDir()
	proxySrv := newTestProxyWithLogsDir(t, upstream, logsDir)
	defer proxySrv.Close()

	resp, err := http.Post(proxySrv.URL+bedrockPath, "application/json", strings.NewReader(`{"messages":[]}`))
	if err != nil {
		t.Fatalf("request through proxy failed: %v", err)
	}
	defer resp.Body.Close()
	if got := resp.Header.Get("Content-Type"); got != contentType {
		t.Errorf("Content-Type = %q, want %q", got, contentType)
	}

	gotFirst := make([]byte, len(first))
	if _, err := io.ReadFull(resp.Body, gotFirst); err != nil {
		t.Fatalf("failed to read first frame: %v", err)
	}
	close(release)
	rest, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("failed to read rest of body: %v", err)
	}
	if !bytes.Equal(gotFirst, first) || !bytes.Equal(rest, second) {
		t.Errorf("caller got %q + %q, want the upstream's bytes %q + %q", gotFirst, rest, first, second)
	}

	dirs := captureDirs(t, logsDir)
	if len(dirs) != 1 {
		t.Fatalf("got %d capture directories, want 1: %v", len(dirs), dirs)
	}
	raw, err := os.ReadFile(filepath.Join(dirs[0], "response.raw"))
	if err != nil {
		t.Fatalf("failed to read response.raw: %v", err)
	}
	if want := bytes.Join([][]byte{first, second}, nil); !bytes.Equal(raw, want) {
		t.Errorf("response.raw = %q, want the exact bytes received %q", raw, want)
	}
}
