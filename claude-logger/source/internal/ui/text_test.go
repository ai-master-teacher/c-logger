package ui

import (
	"html"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// pageLine is one line of a text block as a reader sees it on the page.
type pageLine struct {
	Heading bool
	Text    string
}

var textLineRe = regexp.MustCompile(`<div class="line( heading)?">(.*?)</div>`)

// getCapturePage serves a capture whose formatted.json is doc and returns the
// rendered page body.
func getCapturePage(t *testing.T, doc string) string {
	t.Helper()
	logsDir := t.TempDir()
	dir := filepath.Join(logsDir, "20260101T090000-000001")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "formatted.json"), []byte(doc), 0o644); err != nil {
		t.Fatalf("write formatted.json: %v", err)
	}
	srv := httptest.NewServer(New(logsDir, filepath.Join(logsDir, "archive")))
	defer srv.Close()

	status, body := getBody(t, srv.URL+"/captures/20260101T090000-000001")
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	return body
}

// pageTextLines returns every text line on the page, in document order.
func pageTextLines(page string) []pageLine {
	var lines []pageLine
	for _, m := range textLineRe.FindAllStringSubmatch(page, -1) {
		lines = append(lines, pageLine{Heading: m[1] != "", Text: html.UnescapeString(m[2])})
	}
	return lines
}

func assertLines(t *testing.T, got, want []pageLine) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d lines, want %d:\n got: %#v\nwant: %#v", len(got), len(want), got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("line %d = %#v, want %#v", i, got[i], want[i])
		}
	}
}

const textFixtureMeta = `"meta": {"timestamp": "2026-01-01T09:00:00Z", "model": "m", "endpoint": "POST /v1/messages", "statusCode": 200}`

func TestText_SystemBlockKeepsLineBreaksAndTagsHeadingsMidDocument(t *testing.T) {
	page := getCapturePage(t, `{`+textFixtureMeta+`, "system": [
		{"type": "text", "text": "You are an assistant.\n\n# Tone\nBe brief.\n## Tools <b>\n\nUse them."}
	]}`)

	assertLines(t, pageTextLines(page), []pageLine{
		{false, "You are an assistant."},
		{false, ""},
		{true, "# Tone"},
		{false, "Be brief."},
		{true, "## Tools <b>"},
		{false, ""},
		{false, "Use them."},
	})
}

func TestText_TrailingNewlineAddsNoBlankLine(t *testing.T) {
	page := getCapturePage(t, `{`+textFixtureMeta+`, "system": [{"type": "text", "text": "only line\n"}]}`)

	assertLines(t, pageTextLines(page), []pageLine{{false, "only line"}})
}

func TestText_NoHeadingsMeansNoHeadingTags(t *testing.T) {
	page := getCapturePage(t, `{`+textFixtureMeta+`, "system": [
		{"type": "text", "text": "line one\nline two with a # in the middle\n  #indented is not a heading"}
	]}`)

	assertLines(t, pageTextLines(page), []pageLine{
		{false, "line one"},
		{false, "line two with a # in the middle"},
		{false, "  #indented is not a heading"},
	})
}

func TestText_OtherMarkdownIsNotInterpreted(t *testing.T) {
	page := getCapturePage(t, `{`+textFixtureMeta+`, "system": [
		{"type": "text", "text": "- a bullet\n**bold** <tag>\n`+"```"+`"}
	]}`)

	for _, l := range pageTextLines(page) {
		if l.Heading {
			t.Errorf("line %q should not be a heading", l.Text)
		}
	}
	for _, bad := range []string{"<strong>bold", "<tag>", "<code>"} {
		if strings.Contains(page, bad) {
			t.Errorf("page should not contain %q", bad)
		}
	}
}

func TestText_EachSystemBlockIsItsOwnCard(t *testing.T) {
	page := getCapturePage(t, `{`+textFixtureMeta+`, "system": [
		{"type": "text", "text": "short block"},
		{"type": "text", "text": "long block\nwith lines"}
	]}`)

	if n := strings.Count(page, `class="card system-card"`); n != 2 {
		t.Errorf("system cards = %d, want 2", n)
	}
}

func TestText_EverySystemBlockIsClosedByDefault(t *testing.T) {
	page := getCapturePage(t, `{`+textFixtureMeta+`, "system": [
		{"type": "text", "text": "short block"},
		{"type": "text", "text": "the very long block\nwith many\nlines in it"},
		{"type": "text", "text": "other short"}
	]}`)

	if n := strings.Count(page, `<details class="card system-card">`); n != 3 {
		t.Errorf("closed system cards = %d, want 3", n)
	}
}

func TestText_MessageThinkingAndToolResultTextKeepLineBreaks(t *testing.T) {
	page := getCapturePage(t, `{`+textFixtureMeta+`, "messages": [
		{"role": "user", "content": [{"type": "text", "text": "first\n\n# Ask\nsecond"}]},
		{"role": "assistant", "content": [
			{"type": "thinking", "thinking": "hmm\nlet me think"},
			{"type": "tool_use", "id": "toolu_1", "name": "bash", "input": {"cmd": "ls"}}
		]},
		{"role": "user", "content": [
			{"type": "tool_result", "toolUseId": "toolu_1", "content": [{"type": "text", "text": "a.txt\nb.txt\n\n# done"}]}
		]}
	]}`)

	assertLines(t, pageTextLines(page), []pageLine{
		{false, "first"},
		{false, ""},
		{true, "# Ask"},
		{false, "second"},
		{false, "hmm"},
		{false, "let me think"},
		{false, "a.txt"},
		{false, "b.txt"},
		{false, ""},
		{true, "# done"},
	})
}
