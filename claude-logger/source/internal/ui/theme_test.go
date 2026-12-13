package ui

import (
	"regexp"
	"strings"
	"testing"
)

// themeDoc exercises every block kind the visual polish styles: params,
// headers, thinking, a tool call answered by an ordinary result and another
// answered by an error result.
const themeDoc = `{
	"meta": {"timestamp": "2026-01-01T09:00:00Z", "model": "claude-theme", "endpoint": "POST /v1/messages", "statusCode": 200},
	"headers": {"content-type": "application/json"},
	"params": {"max_tokens": 1024},
	"messages": [
		{"role": "user", "content": [{"type": "text", "text": "hello"}]},
		{"role": "assistant", "content": [
			{"type": "thinking", "thinking": "hmm"},
			{"type": "tool_use", "id": "toolu_ok", "name": "read_file", "input": {"path": "a"}},
			{"type": "tool_use", "id": "toolu_bad", "name": "read_file", "input": {"path": "b"}}
		]},
		{"role": "user", "content": [
			{"type": "tool_result", "toolUseId": "toolu_ok", "content": [{"type": "text", "text": "fine"}]},
			{"type": "tool_result", "toolUseId": "toolu_bad", "isError": true, "content": [{"type": "text", "text": "boom"}]}
		]}
	],
	"response": {"role": "assistant", "content": [{"type": "text", "text": "done"}], "stopReason": "end_turn"}
}`

func themePage(t *testing.T) string {
	t.Helper()
	return getCapturePage(t, themeDoc)
}

func TestTheme_PaletteIsDrivenByPageLevelSetting(t *testing.T) {
	page := themePage(t)

	if !strings.Contains(page, `[data-theme="dark"]`) {
		t.Errorf("page has no dark palette keyed to a page-level theme setting")
	}
	if !strings.Contains(page, "prefers-color-scheme: dark") {
		t.Errorf("page never consults the OS preference for the initial theme")
	}
}

func TestTheme_MessageCardsCarryRoleClass(t *testing.T) {
	page := themePage(t)

	for _, role := range []string{"user", "assistant"} {
		if !strings.Contains(page, `class="card msg msg-`+role+`"`) {
			t.Errorf("no message card tinted for role %q", role)
		}
	}
	// Two user turns, one assistant turn, plus the response (assistant).
	if n := strings.Count(page, `class="card msg msg-user"`); n != 2 {
		t.Errorf("got %d user cards, want 2", n)
	}
	if n := strings.Count(page, `class="card msg msg-assistant"`); n != 2 {
		t.Errorf("got %d assistant cards (messages + response), want 2", n)
	}
}

func TestTheme_HeadersAndParamsAreCollapsible(t *testing.T) {
	page := themePage(t)

	for _, name := range []string{"Params", "Headers"} {
		re := regexp.MustCompile(`(?s)<details class="card meta-card">\s*<summary>` + name + `</summary>`)
		if !re.MatchString(page) {
			t.Errorf("%s is not a collapsible card", name)
		}
	}
}

func TestTheme_ToolCallsResultsAndErrorsAreDistinct(t *testing.T) {
	page := themePage(t)

	if n := strings.Count(page, `class="block block-tool-use"`); n != 2 {
		t.Errorf("got %d tool-call blocks, want 2", n)
	}
	if n := strings.Count(page, `class="block block-tool-result"`); n != 1 {
		t.Errorf("got %d ordinary tool-result blocks, want 1", n)
	}
	if n := strings.Count(page, `class="block block-tool-result block-tool-error"`); n != 1 {
		t.Errorf("got %d error tool-result blocks, want 1", n)
	}
	if !strings.Contains(page, `class="block block-thinking"`) {
		t.Errorf("thinking block lost its muted class")
	}
}

func TestTheme_EmptyThinkingShowsPlaceholderNotBlankGap(t *testing.T) {
	page := getCapturePage(t, `{
		"meta": {"timestamp": "2026-01-01T09:00:00Z", "model": "m", "endpoint": "POST /v1/messages", "statusCode": 200},
		"messages": [{"role": "assistant", "content": [{"type": "thinking", "thinking": ""}]}]
	}`)

	re := regexp.MustCompile(`(?s)<div class="block block-thinking">(.*?)</div>`)
	m := re.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no thinking block rendered")
	}
	if strings.TrimSpace(m[1]) != "(thinking not recorded)" {
		t.Errorf("empty thinking rendered %q, want a placeholder", m[1])
	}
}
