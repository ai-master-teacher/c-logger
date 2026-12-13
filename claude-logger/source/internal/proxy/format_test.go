package proxy

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func mustBlock(t *testing.T, blocks []Block, i int, wantType string) Block {
	t.Helper()
	if i >= len(blocks) {
		t.Fatalf("blocks has %d entries, want at least %d", len(blocks), i+1)
	}
	if blocks[i].Type != wantType {
		t.Fatalf("blocks[%d].Type = %q, want %q", i, blocks[i].Type, wantType)
	}
	return blocks[i]
}

func TestBuildFormatted_MultiBlockSystemArray(t *testing.T) {
	req := `{
		"model": "claude-x",
		"system": [
			{"type": "text", "text": "base prompt"},
			{"type": "text", "text": "project context", "cache_control": {"type": "ephemeral"}}
		],
		"messages": []
	}`
	doc := buildFormatted([]byte(req), []byte(`{}`), testReq(nil), 200)

	if len(doc.System) != 2 {
		t.Fatalf("got %d system blocks, want 2: %+v", len(doc.System), doc.System)
	}
	mustBlock(t, doc.System, 0, "text")
	if doc.System[0].Text != "base prompt" {
		t.Errorf("System[0].Text = %q, want %q", doc.System[0].Text, "base prompt")
	}
	if doc.System[1].Text != "project context" {
		t.Errorf("System[1].Text = %q, want %q", doc.System[1].Text, "project context")
	}
}

func TestBuildFormatted_MultipleToolsInOriginalOrder(t *testing.T) {
	req := `{
		"model": "claude-x",
		"tools": [
			{"name": "Read", "description": "Read a file", "input_schema": {"type": "object"}},
			{"name": "Write", "description": "Write a file", "input_schema": {"type": "object"}}
		],
		"messages": []
	}`
	doc := buildFormatted([]byte(req), []byte(`{}`), testReq(nil), 200)

	if len(doc.Tools) != 2 {
		t.Fatalf("got %d tools, want 2", len(doc.Tools))
	}
	if !strings.Contains(string(doc.Tools[0]), `"Read"`) {
		t.Errorf("Tools[0] = %s, want it to contain Read first", doc.Tools[0])
	}
	if !strings.Contains(string(doc.Tools[1]), `"Write"`) {
		t.Errorf("Tools[1] = %s, want it to contain Write second", doc.Tools[1])
	}
}

func TestBuildFormatted_InterleavedMessageToolUseToolResultOrdering(t *testing.T) {
	req := `{
		"model": "claude-x",
		"messages": [
			{"role": "user", "content": "what's the weather?"},
			{"role": "assistant", "content": [
				{"type": "text", "text": "let me check"},
				{"type": "tool_use", "id": "toolu_1", "name": "get_weather", "input": {"city": "NYC"}}
			]},
			{"role": "user", "content": [
				{"type": "tool_result", "tool_use_id": "toolu_1", "content": "sunny"}
			]},
			{"role": "assistant", "content": "it's sunny"}
		]
	}`
	doc := buildFormatted([]byte(req), []byte(`{}`), testReq(nil), 200)

	if len(doc.Messages) != 4 {
		t.Fatalf("got %d messages, want 4", len(doc.Messages))
	}

	if doc.Messages[0].Role != "user" || doc.Messages[0].Content[0].Text != "what's the weather?" {
		t.Errorf("Messages[0] = %+v, want plain user text", doc.Messages[0])
	}

	assistantBlocks := doc.Messages[1].Content
	mustBlock(t, assistantBlocks, 0, "text")
	toolUse := mustBlock(t, assistantBlocks, 1, "tool_use")
	if toolUse.ID != "toolu_1" || toolUse.Name != "get_weather" {
		t.Errorf("tool_use block = %+v, want id toolu_1 name get_weather", toolUse)
	}

	toolResultMsg := doc.Messages[2]
	toolResult := mustBlock(t, toolResultMsg.Content, 0, "tool_result")
	if toolResult.ToolUseID != "toolu_1" {
		t.Errorf("tool_result.ToolUseID = %q, want toolu_1 (carried through unchanged)", toolResult.ToolUseID)
	}
	if len(toolResult.Content) != 1 || toolResult.Content[0].Text != "sunny" {
		t.Errorf("tool_result.Content = %+v, want a single text block \"sunny\"", toolResult.Content)
	}

	if doc.Messages[3].Content[0].Text != "it's sunny" {
		t.Errorf("Messages[3] = %+v, want final plain assistant text", doc.Messages[3])
	}
}

func TestBuildFormatted_ThinkingBlock(t *testing.T) {
	req := `{
		"model": "claude-x",
		"messages": [
			{"role": "assistant", "content": [
				{"type": "thinking", "thinking": "pondering the question"},
				{"type": "text", "text": "the answer is 42"}
			]}
		]
	}`
	doc := buildFormatted([]byte(req), []byte(`{}`), testReq(nil), 200)

	blocks := doc.Messages[0].Content
	thinking := mustBlock(t, blocks, 0, "thinking")
	if thinking.Thinking != "pondering the question" {
		t.Errorf("Thinking = %q, want %q", thinking.Thinking, "pondering the question")
	}
}

func TestBuildFormatted_ImageBlockNotInlined(t *testing.T) {
	req := `{
		"model": "claude-x",
		"messages": [
			{"role": "user", "content": [
				{"type": "image", "source": {"type": "base64", "media_type": "image/png", "data": "aGVsbG8="}}
			]}
		]
	}`
	doc := buildFormatted([]byte(req), []byte(`{}`), testReq(nil), 200)

	img := mustBlock(t, doc.Messages[0].Content, 0, "image")
	if img.MediaType != "image/png" {
		t.Errorf("MediaType = %q, want image/png", img.MediaType)
	}
	if img.ByteCount != len("aGVsbG8=") {
		t.Errorf("ByteCount = %d, want %d", img.ByteCount, len("aGVsbG8="))
	}
	if strings.Contains(string(mustMarshal(t, doc)), "aGVsbG8=") {
		t.Errorf("formatted document inlined the raw image bytes, want a placeholder only")
	}
}

func TestBuildFormatted_MalformedRequestBodyDegradesGracefully(t *testing.T) {
	doc := buildFormatted([]byte("not json at all"), []byte(`{}`), testReq(nil), 200)

	if doc.RawFallback == nil || doc.RawFallback.Request != "not json at all" {
		t.Fatalf("RawFallback = %+v, want the raw request text preserved", doc.RawFallback)
	}
	if doc.Meta.Endpoint != "POST /v1/messages" {
		t.Errorf("Meta.Endpoint = %q, still expected even for a malformed body", doc.Meta.Endpoint)
	}
}

func TestBuildFormatted_MalformedResponseBodyDegradesGracefully(t *testing.T) {
	req := `{"model": "claude-x", "messages": []}`
	doc := buildFormatted([]byte(req), []byte("not json, not sse either"), testReq(nil), 200)

	if doc.RawFallback == nil || doc.RawFallback.Response != "not json, not sse either" {
		t.Fatalf("RawFallback = %+v, want the raw response text preserved", doc.RawFallback)
	}
	if doc.Meta.Model != "claude-x" {
		t.Errorf("Meta.Model = %q, request side should still parse", doc.Meta.Model)
	}
}

func TestBuildFormatted_ReassemblesStreamedAnthropicResponse(t *testing.T) {
	respBody := "" +
		"data: {\"type\":\"message_start\",\"message\":{\"role\":\"assistant\",\"usage\":{\"input_tokens\":10}}}\n\n" +
		"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hel\"}}\n\n" +
		"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"lo\"}}\n\n" +
		"data: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"get_weather\"}}\n\n" +
		"data: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"city\\\"\"}}\n\n" +
		"data: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\":\\\"NYC\\\"}\"}}\n\n" +
		"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":5}}\n\n"

	req := `{"model": "claude-x", "messages": []}`
	doc := buildFormatted([]byte(req), []byte(respBody), testReq(nil), 200)

	if doc.Response == nil {
		t.Fatalf("Response is nil")
	}
	if doc.Response.Role != "assistant" {
		t.Errorf("Response.Role = %q, want assistant", doc.Response.Role)
	}
	if doc.Response.StopReason != "tool_use" {
		t.Errorf("Response.StopReason = %q, want tool_use", doc.Response.StopReason)
	}
	if len(doc.Response.Content) != 2 {
		t.Fatalf("got %d response blocks, want 2 (text then tool_use, in order): %+v", len(doc.Response.Content), doc.Response.Content)
	}
	text := mustBlock(t, doc.Response.Content, 0, "text")
	if text.Text != "hello" {
		t.Errorf("Text = %q, want %q (deltas joined)", text.Text, "hello")
	}
	toolUse := mustBlock(t, doc.Response.Content, 1, "tool_use")
	if toolUse.ID != "toolu_1" || toolUse.Name != "get_weather" {
		t.Errorf("tool_use = %+v, want id toolu_1 name get_weather", toolUse)
	}
	if string(toolUse.Input) != `{"city":"NYC"}` {
		t.Errorf("tool_use.Input = %s, want reassembled partial_json {\"city\":\"NYC\"}", toolUse.Input)
	}
}

func TestBuildFormatted_UpstreamErrorResponseDegradesGracefully(t *testing.T) {
	req := `{"model": "claude-x", "messages": []}`
	respBody := `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`
	doc := buildFormatted([]byte(req), []byte(respBody), testReq(nil), 529)

	if doc.RawFallback == nil || doc.RawFallback.Response != respBody {
		t.Fatalf("RawFallback = %+v, want the raw error body preserved", doc.RawFallback)
	}
	if doc.Response != nil {
		t.Errorf("Response = %+v, want nil (error body has no role/content/stopReason to reassemble)", doc.Response)
	}
	if want := "upstream returned an error: Overloaded"; doc.RawFallback.Reason != want {
		t.Errorf("Reason = %q, want %q", doc.RawFallback.Reason, want)
	}
	if doc.Meta.Model != "claude-x" {
		t.Errorf("Meta.Model = %q, request side should still parse", doc.Meta.Model)
	}
}

func TestBuildFormatted_UpstreamErrorWithoutMessage(t *testing.T) {
	doc := buildFormatted([]byte(`{"messages": []}`), []byte(`{"type":"error"}`), testReq(nil), 500)

	wantFallbackReason(t, *doc, "upstream returned an error response, not a message")
}

func TestBuildFormatted_RedactsHeadersButKeepsOthers(t *testing.T) {
	headers := http.Header{}
	headers.Set("Authorization", "Bearer secret")
	headers.Set("X-Api-Key", "secret-key")
	headers.Set("Content-Type", "application/json")

	doc := buildFormatted([]byte(`{"model":"claude-x","messages":[]}`), []byte(`{}`), testReq(headers), 200)

	if doc.Headers["Authorization"] != "[REDACTED]" {
		t.Errorf("Authorization header not redacted: %q", doc.Headers["Authorization"])
	}
	if doc.Headers["X-Api-Key"] != "[REDACTED]" {
		t.Errorf("X-Api-Key header not redacted: %q", doc.Headers["X-Api-Key"])
	}
	if doc.Headers["Content-Type"] != "application/json" {
		t.Errorf("Content-Type header = %q, want it preserved unredacted", doc.Headers["Content-Type"])
	}
}

func testReq(headers http.Header) requestInfo {
	return requestInfo{headers: headers, method: "POST", path: "/v1/messages", timestamp: time.Now()}
}

func mustMarshal(t *testing.T, doc *FormattedCapture) []byte {
	t.Helper()
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("failed to marshal formatted document: %v", err)
	}
	return data
}

func TestBuildFormatted_StreamedUsageMergesStartAndDelta(t *testing.T) {
	respBody := "" +
		"data: {\"type\":\"message_start\",\"message\":{\"role\":\"assistant\",\"usage\":{\"input_tokens\":10,\"cache_read_input_tokens\":200,\"cache_creation_input_tokens\":30,\"output_tokens\":1}}}\n\n" +
		"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":42}}\n\n"

	doc := buildFormatted([]byte(`{"model": "claude-x", "messages": []}`), []byte(respBody), testReq(nil), 200)

	if doc.Response == nil {
		t.Fatalf("Response is nil")
	}
	var usage map[string]int
	if err := json.Unmarshal(doc.Response.Usage, &usage); err != nil {
		t.Fatalf("Usage %s did not decode: %v", doc.Response.Usage, err)
	}
	want := map[string]int{"input_tokens": 10, "cache_read_input_tokens": 200, "cache_creation_input_tokens": 30, "output_tokens": 42}
	for k, v := range want {
		if usage[k] != v {
			t.Errorf("usage[%q] = %d, want %d (start fields kept, delta fields override): %s", k, usage[k], v, doc.Response.Usage)
		}
	}
}
