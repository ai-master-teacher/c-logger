package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

// redactedHeaders lists header names (case-insensitive) whose values are
// secrets and must never appear in formatted.json.
var redactedHeaders = map[string]bool{
	"authorization":        true,
	"x-api-key":            true,
	"api-key":              true,
	"x-goog-api-key":       true,
	"x-amz-security-token": true,
}

// paramKeys are the sampling/config fields lifted verbatim from the request
// body into formatted.json's params section, when present.
var paramKeys = []string{
	"max_tokens",
	"temperature",
	"top_p",
	"top_k",
	"stream",
	"stop_sequences",
	"tool_choice",
	"thinking",
	"metadata",
	"anthropic_version",
	"anthropic_beta",
}

// FormattedCapture is the structured, ordered document written alongside the
// raw capture files, per capture. Field order here is output order.
type FormattedCapture struct {
	Meta        Meta                       `json:"meta"`
	Headers     map[string]string          `json:"headers,omitempty"`
	Params      map[string]json.RawMessage `json:"params,omitempty"`
	System      []Block                    `json:"system,omitempty"`
	Tools       []json.RawMessage          `json:"tools,omitempty"`
	Messages    []Message                  `json:"messages,omitempty"`
	Response    *Response                  `json:"response,omitempty"`
	RawFallback *RawFallback               `json:"rawFallback,omitempty"`
}

// Meta holds top-level information about the captured turn.
type Meta struct {
	Timestamp  string `json:"timestamp"`
	Model      string `json:"model,omitempty"`
	Endpoint   string `json:"endpoint"`
	StatusCode int    `json:"statusCode"`
}

// Message is one turn in the request's conversation history.
type Message struct {
	Role    string  `json:"role"`
	Content []Block `json:"content"`
}

// Block is a single, generic, wire-format-derived unit of content. Only the
// fields relevant to its Type are populated.
type Block struct {
	Type string `json:"type"`

	// text
	Text string `json:"text,omitempty"`

	// thinking
	Thinking string `json:"thinking,omitempty"`

	// tool_use
	ID    string          `json:"id,omitempty"`
	Name  string          `json:"name,omitempty"`
	Input json.RawMessage `json:"input,omitempty"`

	// tool_result
	ToolUseID string  `json:"toolUseId,omitempty"`
	IsError   bool    `json:"isError,omitempty"`
	Content   []Block `json:"content,omitempty"`

	// image
	MediaType string `json:"mediaType,omitempty"`
	ByteCount int    `json:"byteCount,omitempty"`

	// any block type not in the taxonomy above: preserved verbatim so no
	// information is lost, without inventing a new taxonomy entry for it.
	Raw json.RawMessage `json:"raw,omitempty"`
}

// Response is the reassembled reply, kept as a sibling of Messages rather
// than folded into it.
type Response struct {
	Role       string          `json:"role,omitempty"`
	Content    []Block         `json:"content,omitempty"`
	StopReason string          `json:"stopReason,omitempty"`
	Usage      json.RawMessage `json:"usage,omitempty"`
}

// RawFallback holds the untouched text for a request or response body that
// could not be parsed, so a malformed capture never loses information and
// never crashes the proxy.
type RawFallback struct {
	Request  string `json:"request,omitempty"`
	Response string `json:"response,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// buildFormatted assembles the structured document for a single capture. It
// never returns an error: any part of the request or response that cannot be
// parsed degrades into RawFallback instead of failing the capture.
func buildFormatted(reqBody, respBody []byte, req requestInfo, statusCode int) *FormattedCapture {
	doc := &FormattedCapture{
		Meta: Meta{
			Timestamp:  req.timestamp.UTC().Format(time.RFC3339Nano),
			Endpoint:   req.method + " " + req.path,
			StatusCode: statusCode,
		},
		Headers: redactHeaders(req.headers),
	}

	top, err := parseRequestBody(reqBody)
	if err != nil {
		doc.RawFallback = &RawFallback{
			Request: string(reqBody),
			Reason:  "request body is not valid JSON: " + err.Error(),
		}
	} else {
		doc.Meta.Model = rawString(top["model"])
		doc.Params = extractParams(top)
		doc.System = parseBlocks(top["system"])
		doc.Tools = parseTools(top["tools"])
		doc.Messages = parseMessages(top["messages"])
	}
	// Bedrock names the model in the URL rather than the body.
	if doc.Meta.Model == "" {
		doc.Meta.Model = modelFromPath(req.escapedPath)
	}

	resp, err := parseResponse(respBody)
	if err != nil {
		if doc.RawFallback == nil {
			doc.RawFallback = &RawFallback{}
		}
		doc.RawFallback.Response = string(respBody)
		switch {
		case doc.RawFallback.Reason == "":
			doc.RawFallback.Reason = fallbackReason(err)
		case hasValidPrelude(respBody):
			// Why a stream failed matters even when the request didn't
			// parse either.
			doc.RawFallback.Reason += "; " + fallbackReason(err)
		}
	}
	// A stream that failed part way has both an error and a partial response.
	doc.Response = resp

	return doc
}

// upstreamError is a failure reported by upstream itself, whose message is
// the reason as it stands.
type upstreamError struct{ reason string }

func (e *upstreamError) Error() string { return e.reason }

// errorResponse is upstream answering with an error body in place of a
// message.
func errorResponse(message string) error {
	if message == "" {
		return &upstreamError{"upstream returned an error response, not a message"}
	}
	return &upstreamError{"upstream returned an error: " + message}
}

func fallbackReason(err error) string {
	var upstream *upstreamError
	if errors.As(err, &upstream) {
		return upstream.reason
	}
	return "response body could not be parsed: " + err.Error()
}

func redactHeaders(headers http.Header) map[string]string {
	if len(headers) == 0 {
		return nil
	}
	out := make(map[string]string, len(headers))
	for name, values := range headers {
		if redactedHeaders[strings.ToLower(name)] {
			out[name] = "[REDACTED]"
			continue
		}
		out[name] = strings.Join(values, ", ")
	}
	return out
}

func parseRequestBody(reqBody []byte) (map[string]json.RawMessage, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(reqBody, &top); err != nil {
		return nil, err
	}
	return top, nil
}

// bedrockModelPath matches Bedrock's /model/<id>/<operation> paths in their
// escaped form, capturing the still-encoded model identifier.
var bedrockModelPath = regexp.MustCompile(`^/model/([^/]+)/[^/]+$`)

// modelFromPath returns the decoded model identifier of a Bedrock-style
// path, or "" for any other path.
func modelFromPath(escapedPath string) string {
	match := bedrockModelPath.FindStringSubmatch(escapedPath)
	if match == nil {
		return ""
	}
	model, err := url.PathUnescape(match[1])
	if err != nil {
		return ""
	}
	return model
}

func rawString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return s
}

func extractParams(top map[string]json.RawMessage) map[string]json.RawMessage {
	params := make(map[string]json.RawMessage)
	for _, key := range paramKeys {
		if v, ok := top[key]; ok {
			params[key] = v
		}
	}
	if len(params) == 0 {
		return nil
	}
	return params
}

func parseTools(raw json.RawMessage) []json.RawMessage {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	var tools []json.RawMessage
	if err := json.Unmarshal(raw, &tools); err != nil {
		return nil
	}
	return tools
}

func parseMessages(raw json.RawMessage) []Message {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil
	}
	messages := make([]Message, 0, len(items))
	for _, item := range items {
		var m struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal(item, &m); err != nil {
			continue
		}
		messages = append(messages, Message{Role: m.Role, Content: parseBlocks(m.Content)})
	}
	return messages
}

// parseBlocks parses a content field that may be a plain string (wrapped
// into a single text block) or an ordered array of typed blocks.
func parseBlocks(raw json.RawMessage) []Block {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err == nil {
			return []Block{{Type: "text", Text: s}}
		}
		return nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil
	}
	blocks := make([]Block, 0, len(items))
	for _, item := range items {
		blocks = append(blocks, parseBlock(item))
	}
	return blocks
}

func parseBlock(raw json.RawMessage) Block {
	var head struct {
		Type string `json:"type"`
	}
	json.Unmarshal(raw, &head)

	switch head.Type {
	case "text":
		var b struct {
			Text string `json:"text"`
		}
		json.Unmarshal(raw, &b)
		return Block{Type: "text", Text: b.Text}

	case "thinking":
		var b struct {
			Thinking string `json:"thinking"`
		}
		json.Unmarshal(raw, &b)
		return Block{Type: "thinking", Thinking: b.Thinking}

	case "tool_use":
		var b struct {
			ID    string          `json:"id"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		}
		json.Unmarshal(raw, &b)
		return Block{Type: "tool_use", ID: b.ID, Name: b.Name, Input: b.Input}

	case "tool_result":
		var b struct {
			ToolUseID string          `json:"tool_use_id"`
			IsError   bool            `json:"is_error"`
			Content   json.RawMessage `json:"content"`
		}
		json.Unmarshal(raw, &b)
		return Block{Type: "tool_result", ToolUseID: b.ToolUseID, IsError: b.IsError, Content: parseBlocks(b.Content)}

	case "image":
		var b struct {
			Source struct {
				MediaType string `json:"media_type"`
				Data      string `json:"data"`
			} `json:"source"`
		}
		json.Unmarshal(raw, &b)
		return Block{Type: "image", MediaType: b.Source.MediaType, ByteCount: len(b.Source.Data)}

	default:
		return Block{Type: head.Type, Raw: raw}
	}
}

// sseEvent is one decoded stream event, from a `data:` line or a Bedrock
// frame.
type sseEvent map[string]json.RawMessage

// parseResponse reassembles the raw response bytes (a single JSON object, an
// SSE stream of `data: {...}` lines, or a Bedrock binary event-stream) into
// the sibling response document.
func parseResponse(respBody []byte) (*Response, error) {
	// Checked before trimming: a binary frame may end in whitespace bytes.
	if hasValidPrelude(respBody) {
		return parseEventStream(respBody)
	}

	trimmed := bytes.TrimSpace(respBody)
	if len(trimmed) == 0 {
		return &Response{}, nil
	}

	if !looksLikeSSE(trimmed) {
		var whole struct {
			Type       string          `json:"type"`
			Role       string          `json:"role"`
			Content    json.RawMessage `json:"content"`
			StopReason string          `json:"stop_reason"`
			Usage      json.RawMessage `json:"usage"`
			Message    json.RawMessage `json:"message"` // also matches "Message"
			Error      json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal(trimmed, &whole); err != nil {
			return nil, err
		}
		if whole.Type == "error" {
			// Anthropic's error shape ({"type":"error","error":{...}}) has no
			// role/content/stop_reason to reassemble; degrade to the raw
			// fallback instead of silently discarding the error body.
			var detail struct {
				Message string `json:"message"`
			}
			json.Unmarshal(whole.Error, &detail) // no message if it fails
			return nil, errorResponse(detail.Message)
		}
		// Bedrock's error shape is a bare {"message":"..."}.
		if message := rawString(whole.Message); message != "" &&
			whole.Type == "" && whole.Role == "" && whole.Content == nil {
			return nil, errorResponse(message)
		}
		return &Response{
			Role:       whole.Role,
			Content:    parseBlocks(whole.Content),
			StopReason: whole.StopReason,
			Usage:      whole.Usage,
		}, nil
	}

	events, err := sseData(trimmed)
	if err != nil {
		return nil, err
	}
	if len(events) == 0 {
		return nil, errNoSSEEvents
	}
	return assembleAnthropicStream(events), nil
}

func looksLikeSSE(body []byte) bool {
	for _, line := range bytes.Split(body, []byte("\n")) {
		trimmed := bytes.TrimSpace(line)
		if bytes.HasPrefix(trimmed, []byte("data:")) || bytes.HasPrefix(trimmed, []byte("event:")) {
			return true
		}
	}
	return false
}

var errNoSSEEvents = errors.New("no parseable SSE data lines found")

// appendEvent adds the stream event encoded in data to events, skipping
// anything that isn't a JSON object.
func appendEvent(events []sseEvent, data []byte) []sseEvent {
	var ev sseEvent
	if err := json.Unmarshal(data, &ev); err != nil {
		return events
	}
	return append(events, ev)
}

// sseData pulls the JSON payloads out of `data: {...}` lines.
func sseData(raw []byte) ([]sseEvent, error) {
	var events []sseEvent
	for _, line := range bytes.Split(raw, []byte("\n")) {
		line = bytes.TrimRight(line, "\r")
		trimmed := bytes.TrimSpace(line)
		if !bytes.HasPrefix(trimmed, []byte("data:")) {
			continue
		}
		payload := bytes.TrimSpace(bytes.TrimPrefix(trimmed, []byte("data:")))
		if len(payload) == 0 || string(payload) == "[DONE]" {
			continue
		}
		events = appendEvent(events, payload)
	}
	return events, nil
}

// assembleAnthropicStream reassembles Anthropic's Messages API SSE event
// sequence (content_block_start/delta, message_start, message_delta) into
// the ordered content blocks and metadata that arrived over the wire.
func assembleAnthropicStream(events []sseEvent) *Response {
	type blockBuilder struct {
		index int
		block Block
		text  *strings.Builder
	}
	blocksByIndex := make(map[int]*blockBuilder)

	resp := &Response{}

	for _, ev := range events {
		evType := rawString(ev["type"])
		switch evType {
		case "message_start":
			var m struct {
				Message struct {
					Role  string          `json:"role"`
					Usage json.RawMessage `json:"usage"`
				} `json:"message"`
			}
			unmarshalInto(ev, &m)
			if m.Message.Role != "" {
				resp.Role = m.Message.Role
			}
			if len(m.Message.Usage) > 0 {
				resp.Usage = m.Message.Usage
			}

		case "content_block_start":
			var cb struct {
				Index        int `json:"index"`
				ContentBlock struct {
					Type   string          `json:"type"`
					Name   string          `json:"name"`
					ID     string          `json:"id"`
					Text   string          `json:"text"`
					Source json.RawMessage `json:"source"`
				} `json:"content_block"`
			}
			unmarshalInto(ev, &cb)
			b := Block{Type: cb.ContentBlock.Type, ID: cb.ContentBlock.ID, Name: cb.ContentBlock.Name}
			blocksByIndex[cb.Index] = &blockBuilder{index: cb.Index, block: b, text: &strings.Builder{}}
			if cb.ContentBlock.Text != "" {
				blocksByIndex[cb.Index].text.WriteString(cb.ContentBlock.Text)
			}

		case "content_block_delta":
			var cd struct {
				Index int `json:"index"`
				Delta struct {
					Text        string `json:"text"`
					Thinking    string `json:"thinking"`
					PartialJSON string `json:"partial_json"`
				} `json:"delta"`
			}
			unmarshalInto(ev, &cd)
			bd, ok := blocksByIndex[cd.Index]
			if !ok {
				continue
			}
			switch bd.block.Type {
			case "thinking":
				bd.text.WriteString(cd.Delta.Thinking)
			case "tool_use":
				bd.text.WriteString(cd.Delta.PartialJSON)
			default:
				bd.text.WriteString(cd.Delta.Text)
			}

		case "message_delta":
			var md struct {
				Delta struct {
					StopReason string `json:"stop_reason"`
				} `json:"delta"`
				Usage json.RawMessage `json:"usage"`
			}
			unmarshalInto(ev, &md)
			if md.Delta.StopReason != "" {
				resp.StopReason = md.Delta.StopReason
			}
			if len(md.Usage) > 0 {
				resp.Usage = mergeUsage(resp.Usage, md.Usage)
			}
		}
	}

	indices := make([]int, 0, len(blocksByIndex))
	for i := range blocksByIndex {
		indices = append(indices, i)
	}
	sort.Ints(indices)

	for _, i := range indices {
		bd := blocksByIndex[i]
		b := bd.block
		text := bd.text.String()
		switch b.Type {
		case "text":
			b.Text = text
		case "thinking":
			b.Thinking = text
		case "tool_use":
			if json.Valid([]byte(text)) {
				b.Input = json.RawMessage(text)
			} else if text != "" {
				b.Input = json.RawMessage("{}")
			}
		}
		resp.Content = append(resp.Content, b)
	}

	if resp.Role == "" {
		resp.Role = "assistant"
	}
	return resp
}

// mergeUsage overlays the fields of a message_delta usage onto the
// message_start usage. The delta's counts are cumulative but it may carry only
// output_tokens, so replacing the whole object would drop the input counts.
func mergeUsage(base, overlay json.RawMessage) json.RawMessage {
	merged := map[string]json.RawMessage{}
	if json.Unmarshal(base, &merged) != nil {
		merged = map[string]json.RawMessage{}
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(overlay, &fields) != nil {
		return overlay
	}
	for k, v := range fields {
		merged[k] = v
	}
	b, err := json.Marshal(merged)
	if err != nil {
		return overlay
	}
	return b
}

// unmarshalInto re-marshals an already-decoded event map and unmarshals it
// into a typed destination, so each event kind above can pick only the
// fields it needs.
func unmarshalInto(ev map[string]json.RawMessage, dst any) {
	b, err := json.Marshal(ev)
	if err != nil {
		return
	}
	json.Unmarshal(b, dst)
}
