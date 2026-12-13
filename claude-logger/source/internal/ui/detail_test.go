package ui

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeDetailFixture writes a capture directory containing formatted.json,
// request.json, and response.raw, with a formatted.json that interleaves an
// ordinary message with a tool_use/tool_result pair sharing an id.
func writeDetailFixture(t *testing.T, logsDir, dirName string) {
	t.Helper()
	dir := filepath.Join(logsDir, dirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("failed to create capture dir: %v", err)
	}

	formatted := `{
		"meta": {
			"timestamp": "2026-01-01T09:00:00Z",
			"model": "claude-detail",
			"endpoint": "POST /v1/messages",
			"statusCode": 200
		},
		"headers": {
			"content-type": "application/json"
		},
		"params": {
			"max_tokens": 1024
		},
		"system": [
			{"type": "text", "text": "base prompt"},
			{"type": "text", "text": "project context"}
		],
		"tools": [
			{"name": "read_file", "description": "reads a file"}
		],
		"messages": [
			{"role": "user", "content": [{"type": "text", "text": "please read foo.txt"}]},
			{"role": "assistant", "content": [
				{"type": "text", "text": "sure, one sec"},
				{"type": "tool_use", "id": "toolu_abc123", "name": "read_file", "input": {"path": "foo.txt"}}
			]},
			{"role": "user", "content": [
				{"type": "tool_result", "toolUseId": "toolu_abc123", "content": [{"type": "text", "text": "file contents here"}]}
			]},
			{"role": "assistant", "content": [{"type": "text", "text": "here's what's in foo.txt"}]}
		],
		"response": {
			"role": "assistant",
			"content": [{"type": "text", "text": "final reply"}],
			"stopReason": "end_turn"
		}
	}`
	if err := os.WriteFile(filepath.Join(dir, "formatted.json"), []byte(formatted), 0o644); err != nil {
		t.Fatalf("failed to write formatted.json: %v", err)
	}

	rawRequest := `{"model":"claude-detail","messages":[{"role":"user","content":"please read foo.txt"}]}`
	if err := os.WriteFile(filepath.Join(dir, "request.json"), []byte(rawRequest), 0o644); err != nil {
		t.Fatalf("failed to write request.json: %v", err)
	}

	rawResponse := "event: message_start\ndata: {\"type\":\"message_start\"}\n\n"
	if err := os.WriteFile(filepath.Join(dir, "response.raw"), []byte(rawResponse), 0o644); err != nil {
		t.Fatalf("failed to write response.raw: %v", err)
	}
}

func TestDetailPane_RendersFormattedView(t *testing.T) {
	logsDir := t.TempDir()
	archiveDir := filepath.Join(logsDir, "archive")
	writeDetailFixture(t, logsDir, "20260101T090000-000001")

	srv := httptest.NewServer(New(logsDir, archiveDir))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/captures/20260101T090000-000001")
	if err != nil {
		t.Fatalf("GET detail page failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	got := string(body)

	for _, want := range []string{
		"base prompt",
		"project context",
		"read_file",
		"please read foo.txt",
		"sure, one sec",
		"file contents here",
		"here&#39;s what&#39;s in foo.txt",
		"final reply",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("detail page missing %q, got:\n%s", want, got)
		}
	}

	// Ordering: the user message, then the assistant tool_use message,
	// then the tool_result message, then the final assistant reply — the
	// original interleaved order, not grouped by type.
	idxUser := strings.Index(got, "please read foo.txt")
	idxToolUse := strings.Index(got, "sure, one sec")
	idxToolResult := strings.Index(got, "file contents here")
	idxFinal := strings.Index(got, "here&#39;s what&#39;s in foo.txt")
	if !(idxUser < idxToolUse && idxToolUse < idxToolResult && idxToolResult < idxFinal) {
		t.Errorf("messages not rendered in original order: user=%d toolUse=%d toolResult=%d final=%d", idxUser, idxToolUse, idxToolResult, idxFinal)
	}

	idxBasePrompt := strings.Index(got, "base prompt")
	idxProjectContext := strings.Index(got, "project context")
	if !(idxBasePrompt < idxProjectContext) {
		t.Errorf("system blocks not rendered in original order: basePrompt=%d projectContext=%d", idxBasePrompt, idxProjectContext)
	}

	if !strings.Contains(got, "max_tokens") || !strings.Contains(got, "1024") {
		t.Errorf("detail page missing params, got:\n%s", got)
	}
	if !strings.Contains(got, "content-type") {
		t.Errorf("detail page missing headers, got:\n%s", got)
	}

	// The list is still on the page alongside the detail.
	if rows := selectedRows(got); len(rows) != 1 || !strings.Contains(rows[0], `href="/captures/20260101T090000-000001"`) {
		t.Errorf("capture page should highlight its own list row, got selected rows %v", rows)
	}
}

func TestDetailPane_NoViewCallOrResultLinks(t *testing.T) {
	logsDir := t.TempDir()
	writeDetailFixture(t, logsDir, "20260101T090000-000001")

	srv := httptest.NewServer(New(logsDir, filepath.Join(logsDir, "archive")))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/captures/20260101T090000-000001")
	if err != nil {
		t.Fatalf("GET detail page failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	got := string(body)

	if !strings.Contains(got, "tool_use: read_file") || !strings.Contains(got, "tool_result") {
		t.Fatalf("fixture should render a tool call and result, got:\n%s", got)
	}
	for _, unwanted := range []string{"view call", "view result", `href="#result-`, `href="#tool-`} {
		if strings.Contains(got, unwanted) {
			t.Errorf("detail page still contains %q", unwanted)
		}
	}
}

func TestDetailPane_ModelInputAndOutputRules(t *testing.T) {
	const inputRule = `class="rule rule-input"`
	const outputRule = `class="rule rule-output"`

	t.Run("full capture places rules around the model input", func(t *testing.T) {
		page := getCapturePage(t, `{
			"meta": {"timestamp": "2026-01-01T09:00:00Z", "model": "m", "endpoint": "POST /v1/messages", "statusCode": 200},
			"headers": {"content-type": "application/json"},
			"params": {"max_tokens": 1024},
			"system": [{"type": "text", "text": "sys"}],
			"tools": [{"name": "t"}],
			"messages": [{"role": "user", "content": [{"type": "text", "text": "hi"}]}],
			"response": {"role": "assistant", "content": [{"type": "text", "text": "yo"}], "stopReason": "end_turn"}
		}`)

		if n := strings.Count(page, inputRule); n != 1 {
			t.Fatalf("got %d model input rules, want 1", n)
		}
		if n := strings.Count(page, outputRule); n != 1 {
			t.Fatalf("got %d model output rules, want 1", n)
		}
		idx := func(s string) int { return strings.Index(page, s) }
		order := []int{idx("<h1>"), idx(">Params<"), idx(">Headers<"), idx(inputRule), idx("<h2>System</h2>"), idx("<h2>Tools</h2>"), idx("<h2>Messages</h2>"), idx(outputRule), idx("<h2>Response</h2>")}
		for i := 1; i < len(order); i++ {
			if order[i-1] < 0 || order[i] < order[i-1] {
				t.Fatalf("unexpected element order, indexes: %v", order)
			}
		}
		if !strings.Contains(page, ">model input<") || !strings.Contains(page, ">model output<") {
			t.Errorf("rules missing their labels")
		}
	})

	t.Run("no params or headers still shows input rule", func(t *testing.T) {
		page := getCapturePage(t, `{
			"meta": {"timestamp": "2026-01-01T09:00:00Z", "model": "m", "endpoint": "POST /v1/messages", "statusCode": 200},
			"messages": [{"role": "user", "content": [{"type": "text", "text": "hi"}]}]
		}`)
		if !strings.Contains(page, inputRule) {
			t.Errorf("model input rule missing when there are no params or headers")
		}
	})

	t.Run("no response means no output rule", func(t *testing.T) {
		page := getCapturePage(t, `{
			"meta": {"timestamp": "2026-01-01T09:00:00Z", "model": "m", "endpoint": "POST /v1/messages", "statusCode": 200},
			"messages": [{"role": "user", "content": [{"type": "text", "text": "hi"}]}]
		}`)
		if strings.Contains(page, outputRule) || strings.Contains(page, "model output") {
			t.Errorf("model output rule present without a response")
		}
	})
}

func TestDetailPane_UnknownCaptureNotFound(t *testing.T) {
	logsDir := t.TempDir()
	archiveDir := filepath.Join(logsDir, "archive")

	srv := httptest.NewServer(New(logsDir, archiveDir))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/captures/does-not-exist")
	if err != nil {
		t.Fatalf("GET detail page failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
}

func TestDetailPane_RejectsPathTraversal(t *testing.T) {
	logsDir := t.TempDir()
	archiveDir := filepath.Join(logsDir, "archive")
	writeDetailFixture(t, logsDir, "20260101T090000-000001")

	srv := httptest.NewServer(New(logsDir, archiveDir))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/captures/..%2f..%2fetc/raw/request")
	if err != nil {
		t.Fatalf("GET failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Errorf("expected traversal attempt to be rejected, got 200")
	}
}
