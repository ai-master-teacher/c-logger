package ui

import (
	"bytes"
	"encoding/json"
	"strings"
)

// indentJSON re-indents a JSON document without touching the strings inside
// it, so escapes such as \n and < survive. ok is false when data is not
// valid JSON.
func indentJSON(data []byte) (indented []byte, ok bool) {
	var buf bytes.Buffer
	if err := json.Indent(&buf, data, "", "  "); err != nil {
		return nil, false
	}
	return buf.Bytes(), true
}

// prettyRequest is the display form of a recorded request body: re-indented
// if it parses as JSON, otherwise exactly as recorded.
func prettyRequest(data []byte) []byte {
	if out, ok := indentJSON(bytes.TrimSpace(data)); ok {
		return out
	}
	return data
}

// prettyResponse is the display form of a recorded response body. A body
// that is a single JSON document is re-indented. Otherwise it is treated as
// an event stream: every line is kept as recorded except `data:` lines
// carrying JSON, which are re-indented in place. A body with nothing to
// re-indent comes back unchanged.
func prettyResponse(data []byte) []byte {
	if out, ok := indentJSON(bytes.TrimSpace(data)); ok {
		return out
	}

	lines := strings.Split(string(data), "\n")
	for i, line := range lines {
		payload, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		// Keep a CRLF line ending outside the payload.
		eol := ""
		if strings.HasSuffix(payload, "\r") {
			eol, payload = "\r", strings.TrimSuffix(payload, "\r")
		}
		payload = strings.TrimSpace(payload)
		if out, ok := indentJSON([]byte(payload)); ok {
			lines[i] = "data: " + string(out) + eol
		}
	}
	return []byte(strings.Join(lines, "\n"))
}
