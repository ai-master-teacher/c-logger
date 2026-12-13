package ui

import (
	"regexp"
	"strings"
	"testing"
)

const foldDoc = `{
	"meta": {"timestamp": "2026-01-01T09:00:00Z", "model": "m", "endpoint": "POST /v1/messages", "statusCode": 200},
	"headers": {"content-type": "application/json"},
	"params": {"max_tokens": 1024},
	"system": [{"type": "text", "text": "a"}, {"type": "text", "text": "bb"}],
	"tools": [{"name": "t1"}, {"name": "t2"}],
	"messages": [
		{"role": "user", "content": [{"type": "text", "text": "hi"}]},
		{"role": "assistant", "content": [{"type": "text", "text": "yo"}]}
	],
	"response": {"role": "assistant", "content": [{"type": "text", "text": "done"}], "stopReason": "end_turn"}
}`

var (
	cardTagRe        = regexp.MustCompile(`<details class="card[^"]*"[^>]*>`)
	sectionRe        = regexp.MustCompile(`(?s)<section[^>]*>(.*?)</section>`)
	sectionHeadingRe = regexp.MustCompile(`<h2>([^<]*)</h2>`)
)

func TestFold_EveryCardRendersClosed(t *testing.T) {
	page := getCapturePage(t, foldDoc)

	cards := cardTagRe.FindAllString(page, -1)
	// Params, Headers, 2 system, 2 tools, 2 messages, Response.
	if len(cards) != 9 {
		t.Fatalf("got %d cards, want 9", len(cards))
	}
	for _, c := range cards {
		if strings.Contains(c, " open") {
			t.Errorf("card not closed by default: %s", c)
		}
	}
}

func TestFold_EverySectionHasHeadingAndItsOwnCollapseExpandPair(t *testing.T) {
	page := getCapturePage(t, foldDoc)

	var titles []string
	for _, m := range sectionRe.FindAllStringSubmatch(page, -1) {
		h := sectionHeadingRe.FindStringSubmatch(m[1])
		if h == nil {
			t.Errorf("section has no heading: %.80s", m[1])
			continue
		}
		titles = append(titles, h[1])
		for _, want := range []string{`data-fold="collapse"`, `data-fold="expand"`} {
			if n := strings.Count(m[1], want); n != 1 {
				t.Errorf("section %s has %d %s controls, want 1", h[1], n, want)
			}
		}
	}
	want := []string{"Metadata", "System", "Tools", "Messages", "Response"}
	if strings.Join(titles, ",") != strings.Join(want, ",") {
		t.Errorf("section headings = %v, want %v", titles, want)
	}
}

func TestFold_GlobalButtonsOnCapturePageOnly(t *testing.T) {
	pages := chromePages(t)

	m := topbarRe.FindStringSubmatch(pages["capture"])
	if m == nil {
		t.Fatalf("capture page has no top bar")
	}
	for _, id := range []string{`id="btn-collapse-all"`, `id="btn-expand-all"`} {
		if !strings.Contains(m[1], id) {
			t.Errorf("capture top bar missing %s", id)
		}
	}
	if strings.Index(m[1], `id="btn-collapse-all"`) > strings.Index(m[1], `id="btn-theme"`) {
		t.Errorf("collapse/expand all should come before the theme button")
	}
	for _, name := range []string{"root", "empty root"} {
		if strings.Contains(pages[name], "btn-collapse-all") || strings.Contains(pages[name], "btn-expand-all") {
			t.Errorf("%s: has global fold buttons with no capture selected", name)
		}
	}
}

func TestFold_SectionsAreOmittedWhenTheirDataIsAbsent(t *testing.T) {
	page := getCapturePage(t, `{
		"meta": {"timestamp": "2026-01-01T09:00:00Z", "model": "m", "endpoint": "POST /v1/messages", "statusCode": 200},
		"messages": [{"role": "user", "content": [{"type": "text", "text": "hi"}]}]
	}`)
	for _, gone := range []string{"<h2>Metadata</h2>", "<summary>Params</summary>", "<summary>Headers</summary>", "<h2>Response</h2>", "<h2>Tools</h2>"} {
		if strings.Contains(page, gone) {
			t.Errorf("page has %s with no data behind it", gone)
		}
	}
}
