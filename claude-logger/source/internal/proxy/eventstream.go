package proxy

// Decoding of Amazon Bedrock's streamed responses, which arrive as a binary
// AWS event-stream instead of SSE. Each message is framed as:
//
//	total length (4) | headers length (4) | prelude CRC32 (4)
//	headers | payload | message CRC32 (4)
//
// with all integers big-endian, the prelude CRC covering the first 8 bytes
// and the message CRC covering everything before it.

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
)

const (
	preludeLen    = 12
	messageCRCLen = 4
)

var (
	errTruncatedEventStream = errors.New("event stream is truncated")
	errCorruptEventStream   = errors.New("event stream is corrupt (bad length or checksum)")
	errNoStreamEvents       = errors.New("no Anthropic events found in event stream")
)

// hasValidPrelude reports whether body starts with a frame prelude whose
// checksum matches. That is how an event-stream is recognised: the framing
// itself is the evidence, so detection doesn't depend on the content type or
// URL.
func hasValidPrelude(body []byte) bool {
	return len(body) >= preludeLen &&
		crc32.ChecksumIEEE(body[:8]) == binary.BigEndian.Uint32(body[8:preludeLen])
}

// eventStreamPayloads splits body into its messages' payloads. On a truncated,
// corrupt, exception or error message it returns the payloads before it along
// with the error.
func eventStreamPayloads(body []byte) ([][]byte, error) {
	var payloads [][]byte
	for len(body) > 0 {
		if len(body) < preludeLen {
			return payloads, errTruncatedEventStream
		}
		if !hasValidPrelude(body) {
			return payloads, errCorruptEventStream
		}
		total := uint64(binary.BigEndian.Uint32(body[:4]))
		headersLen := uint64(binary.BigEndian.Uint32(body[4:8]))
		if total < preludeLen+headersLen+messageCRCLen {
			return payloads, errCorruptEventStream
		}
		if total > uint64(len(body)) {
			return payloads, errTruncatedEventStream
		}
		end := total - messageCRCLen
		if crc32.ChecksumIEEE(body[:end]) != binary.BigEndian.Uint32(body[end:total]) {
			return payloads, errCorruptEventStream
		}
		headers := stringHeaders(body[preludeLen : preludeLen+headersLen])
		payload := body[preludeLen+headersLen : end]
		switch headers[":message-type"] {
		case "exception":
			return payloads, exceptionError(headers[":exception-type"], payload)
		case "error":
			return payloads, streamError(headers[":error-code"], headers[":error-message"])
		}
		payloads = append(payloads, payload)
		body = body[total:]
	}
	return payloads, nil
}

// headerTypeString is the event-stream header value type for strings, the
// only one whose values are needed here.
const headerTypeString = 7

// headerValueLens gives the size of each fixed-size header value type: true,
// false, byte, short, int, long, timestamp and UUID.
var headerValueLens = map[byte]int{0: 0, 1: 0, 2: 1, 3: 2, 4: 4, 5: 8, 8: 8, 9: 16}

// stringHeaders returns the string-valued headers of a message, each encoded
// as name length (1), name, value type (1), value. Byte arrays and strings
// prefix their value with its length (2). It stops at anything malformed.
func stringHeaders(b []byte) map[string]string {
	headers := map[string]string{}
	for len(b) > 0 {
		nameEnd := 1 + int(b[0])
		if len(b) < nameEnd+1 {
			break
		}
		name, valueType := string(b[1:nameEnd]), b[nameEnd]
		b = b[nameEnd+1:]

		n, fixed := headerValueLens[valueType]
		if !fixed {
			if len(b) < 2 {
				break
			}
			n = int(binary.BigEndian.Uint16(b))
			b = b[2:]
		}
		if len(b) < n {
			break
		}
		if valueType == headerTypeString {
			headers[name] = string(b[:n])
		}
		b = b[n:]
	}
	return headers
}

// exceptionError describes an exception message, which Bedrock sends when a
// stream fails part way. Its payload is normally {"message": "..."}.
func exceptionError(exceptionType string, payload []byte) error {
	var body struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(payload, &body) != nil || body.Message == "" {
		body.Message = string(payload)
	}
	return streamError(exceptionType, body.Message)
}

// streamError is a failure upstream reported inside the stream, as either an
// exception or an error message.
func streamError(kind, message string) error {
	return &upstreamError{"upstream stream failed with " + kind + ": " + message}
}

// bedrockEvents unwraps the Anthropic stream events carried by a Bedrock
// event-stream: each payload is a JSON object whose base64 "bytes" member is
// one event. Messages without that member are skipped. This payload layout is
// known from AWS SDK behaviour and not yet confirmed against a real capture.
func bedrockEvents(body []byte) ([]json.RawMessage, error) {
	payloads, err := eventStreamPayloads(body)
	var events []json.RawMessage
	for _, payload := range payloads {
		var chunk struct {
			Bytes []byte `json:"bytes"` // encoding/json decodes the base64
		}
		if json.Unmarshal(payload, &chunk) != nil || len(chunk.Bytes) == 0 {
			continue
		}
		events = append(events, chunk.Bytes)
	}
	return events, err
}

// readableEventStream renders the Anthropic events of a Bedrock event-stream
// as SSE-style `event:` / `data:` text. A stream that is truncated, corrupt or
// ends in an exception yields the events before that. It returns nil if there
// are no events, as for any body that isn't an event-stream.
func readableEventStream(body []byte) []byte {
	events, _ := bedrockEvents(body) // parseResponse reports the error
	var out bytes.Buffer
	for _, ev := range events {
		data := []byte(ev)
		var compact bytes.Buffer
		if json.Compact(&compact, ev) == nil {
			data = compact.Bytes() // a data: field must stay on one line
		}
		var named struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(ev, &named) == nil && named.Type != "" {
			out.WriteString("event: " + named.Type + "\n")
		}
		out.WriteString("data: ")
		out.Write(data)
		out.WriteString("\n\n")
	}
	return out.Bytes()
}

// parseEventStream reassembles a Bedrock event-stream response, feeding its
// events to the same reassembly as Anthropic's SSE stream. A stream that
// fails part way returns both the response assembled up to that point and the
// error.
func parseEventStream(body []byte) (*Response, error) {
	raw, err := bedrockEvents(body)
	var events []sseEvent
	for _, data := range raw {
		events = appendEvent(events, data)
	}
	if len(events) == 0 {
		if err == nil {
			err = errNoStreamEvents
		}
		return nil, err
	}
	return assembleAnthropicStream(events), err
}
