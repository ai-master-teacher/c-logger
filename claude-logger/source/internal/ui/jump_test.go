package ui

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// jumpFormatted has one param, two system blocks, one tool, two messages and
// a response, matching the layout of jumpRequest below.
const jumpFormatted = `{
	"meta": {"timestamp": "2026-01-01T09:00:00Z", "model": "m", "endpoint": "POST /v1/messages", "statusCode": 200},
	"headers": {"content-type": "application/json"},
	"params": {"max_tokens": 1024},
	"system": [{"type": "text", "text": "s0"}, {"type": "text", "text": "s1"}],
	"tools": [{"name": "t0"}],
	"messages": [
		{"role": "user", "content": [{"type": "text", "text": "hi"}]},
		{"role": "assistant", "content": [{"type": "text", "text": "yo"}]}
	],
	"response": {"role": "assistant", "content": [{"type": "text", "text": "done"}], "stopReason": "end_turn"}
}`

// jumpRequest is already in the pretty-printed form the Raw request tab
// shows, so the line numbers below can be read straight off it:
//
//	 1 {
//	 2   "model": "m",
//	 3   "max_tokens": 1024,
//	 4   "system": [
//	 5     {
//	 ...
//	 9     {
//	14   "tools": [
//	15     {
//	19   "messages": [
//	20     {
//	24     {
const jumpRequest = `{
  "model": "m",
  "max_tokens": 1024,
  "system": [
    {
      "type": "text",
      "text": "s0"
    },
    {
      "type": "text",
      "text": "s1"
    }
  ],
  "tools": [
    {
      "name": "t0"
    }
  ],
  "messages": [
    {
      "role": "user",
      "content": "hi"
    },
    {
      "role": "assistant",
      "content": "yo"
    }
  ]
}`

// getJumpPage serves a capture with the given formatted.json and, when
// request is non-empty, request.json, and returns the capture page.
func getJumpPage(t *testing.T, formatted, request string) string {
	t.Helper()
	logsDir := t.TempDir()
	dir := filepath.Join(logsDir, "20260101T090000-000001")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	files := map[string]string{"formatted.json": formatted, "request.json": request}
	for name, content := range files {
		if content == "" {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	srv := httptest.NewServer(New(logsDir, filepath.Join(logsDir, "archive")))
	defer srv.Close()

	status, body := getBody(t, srv.URL+"/captures/20260101T090000-000001")
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	return body
}

var (
	rawButtonRe = regexp.MustCompile(`<button[^>]*class="raw-btn"[^>]*>`)
	rawLineRe   = regexp.MustCompile(`data-raw-line="(\d+)"`)
	rawTabRe    = regexp.MustCompile(`data-raw-tab="([^"]+)"`)
)

// sectionHTML returns the markup of the section with the given heading, or
// of the Metadata card (Params, Tokens, Headers) with that summary.
func sectionHTML(t *testing.T, page, heading string) string {
	t.Helper()
	for _, m := range sectionRe.FindAllStringSubmatch(page, -1) {
		if h := sectionHeadingRe.FindStringSubmatch(m[1]); h != nil && h[1] == heading {
			return m[1]
		}
	}
	card := regexp.MustCompile(`(?s)<details class="card meta-card">\s*<summary>` + regexp.QuoteMeta(heading) + `[\s<].*?</details>`)
	if m := card.FindString(page); m != "" {
		return m
	}
	t.Fatalf("no %s section on page", heading)
	return ""
}

// buttonLines returns the raw-request line of every raw button in html, in
// document order.
func buttonLines(t *testing.T, html string) []int {
	t.Helper()
	var lines []int
	for _, btn := range rawButtonRe.FindAllString(html, -1) {
		m := rawLineRe.FindStringSubmatch(btn)
		if m == nil {
			t.Errorf("raw button without a line: %s", btn)
			continue
		}
		n, _ := strconv.Atoi(m[1])
		lines = append(lines, n)
	}
	return lines
}

func joinInts(ns []int) string {
	parts := make([]string, len(ns))
	for i, n := range ns {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, ",")
}

func TestJump_RawButtonsCarryTheLineOfTheirElement(t *testing.T) {
	page := getJumpPage(t, jumpFormatted, jumpRequest)

	for _, tc := range []struct {
		section string
		want    []int
	}{
		{"Params", []int{3}},
		{"System", []int{5, 9}},
		{"Tools", []int{15}},
		{"Messages", []int{20, 24}},
	} {
		if got := buttonLines(t, sectionHTML(t, page, tc.section)); joinInts(got) != joinInts(tc.want) {
			t.Errorf("%s raw button lines = %v, want %v", tc.section, got, tc.want)
		}
	}
}

func TestJump_LinesMatchTheRawRequestEndpoint(t *testing.T) {
	// The numbers must index into the very text the Raw request tab shows,
	// even when the recorded body is compact.
	compact := strings.Join(strings.Fields(strings.NewReplacer("\n", "").Replace(jumpRequest)), "")
	logsDir := t.TempDir()
	dir := filepath.Join(logsDir, "20260101T090000-000001")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"formatted.json": jumpFormatted, "request.json": compact} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	srv := httptest.NewServer(New(logsDir, filepath.Join(logsDir, "archive")))
	defer srv.Close()

	_, page := getBody(t, srv.URL+"/captures/20260101T090000-000001")
	_, raw := getBody(t, srv.URL+"/captures/20260101T090000-000001/raw/request")
	rawRows := strings.Split(raw, "\n")

	for _, tc := range []struct{ section, wantLine string }{
		{"Params", `"max_tokens"`},
		{"System", `{`},
		{"Tools", `{`},
		{"Messages", `{`},
	} {
		for _, n := range buttonLines(t, sectionHTML(t, page, tc.section)) {
			if n < 1 || n > len(rawRows) || !strings.Contains(rawRows[n-1], tc.wantLine) {
				t.Errorf("%s: line %d of the raw request is %q, want it to contain %s", tc.section, n, rawRows[n-1], tc.wantLine)
			}
		}
	}
	if rows := rawRows[3]; !strings.Contains(rows, `"system"`) {
		t.Fatalf("test layout drifted: line 4 is %q", rows)
	}
}

func TestJump_HeadersHaveNoRawButton(t *testing.T) {
	page := getJumpPage(t, jumpFormatted, jumpRequest)

	if btns := rawButtonRe.FindAllString(sectionHTML(t, page, "Headers"), -1); len(btns) != 0 {
		t.Errorf("Headers has raw buttons: %v", btns)
	}
}

func TestJump_SystemRecordedAsPlainStringMapsToTheSystemKey(t *testing.T) {
	formatted := `{
		"meta": {"timestamp": "2026-01-01T09:00:00Z", "model": "m", "endpoint": "POST /v1/messages", "statusCode": 200},
		"system": [{"type": "text", "text": "be brief"}]
	}`
	request := `{"model":"m","system":"be brief","messages":[]}`

	page := getJumpPage(t, formatted, request)

	// Line 1 is `{`, 2 is "model", 3 is "system".
	if got := buttonLines(t, sectionHTML(t, page, "System")); joinInts(got) != "3" {
		t.Errorf("System raw button lines = %v, want [3]", got)
	}
}

func TestJump_EntriesWithoutARawCounterpartGetNoButton(t *testing.T) {
	// Two formatted system blocks but only one in the request, and a param
	// the request doesn't have: those entries cannot be located.
	formatted := `{
		"meta": {"timestamp": "2026-01-01T09:00:00Z", "model": "m", "endpoint": "POST /v1/messages", "statusCode": 200},
		"params": {"max_tokens": 1024, "temperature": 0},
		"system": [{"type": "text", "text": "a"}, {"type": "text", "text": "b"}]
	}`
	request := `{"max_tokens":1024,"system":[{"type":"text","text":"a"}]}`

	page := getJumpPage(t, formatted, request)

	if got := buttonLines(t, sectionHTML(t, page, "Params")); joinInts(got) != "2" {
		t.Errorf("Params raw button lines = %v, want [2] (max_tokens only)", got)
	}
	if got := buttonLines(t, sectionHTML(t, page, "System")); joinInts(got) != "4" {
		t.Errorf("System raw button lines = %v, want [4] (first block only)", got)
	}
}

func TestJump_NoRawButtonsWhenRequestBodyCannotBeRead(t *testing.T) {
	for name, request := range map[string]string{
		"missing":       "",
		"invalid JSON":  `{"system": [`,
		"not an object": `["system", "tools"]`,
	} {
		t.Run(name, func(t *testing.T) {
			page := getJumpPage(t, jumpFormatted, request)

			for _, section := range []string{"Params", "System", "Tools", "Messages", "Headers"} {
				if btns := rawButtonRe.FindAllString(sectionHTML(t, page, section), -1); len(btns) != 0 {
					t.Errorf("%s has raw buttons: %v", section, btns)
				}
			}
		})
	}
}

func TestJump_ResponseButtonTargetsTheRawResponseTab(t *testing.T) {
	page := getJumpPage(t, jumpFormatted, jumpRequest)

	btns := rawButtonRe.FindAllString(sectionHTML(t, page, "Response"), -1)
	if len(btns) != 1 {
		t.Fatalf("Response has %d raw buttons, want 1", len(btns))
	}
	if m := rawTabRe.FindStringSubmatch(btns[0]); m == nil || m[1] != "raw-response" {
		t.Errorf("Response button = %s, want data-raw-tab=raw-response", btns[0])
	}
	if rawLineRe.MatchString(btns[0]) {
		t.Errorf("Response button carries a request line: %s", btns[0])
	}

	// Even when the request body can't be read, the Response can still jump.
	page = getJumpPage(t, jumpFormatted, "")
	if btns := rawButtonRe.FindAllString(sectionHTML(t, page, "Response"), -1); len(btns) != 1 {
		t.Errorf("Response has %d raw buttons with no request body, want 1", len(btns))
	}
}

func TestJump_RequestButtonsTargetTheRawRequestTab(t *testing.T) {
	page := getJumpPage(t, jumpFormatted, jumpRequest)

	for _, section := range []string{"Params", "System", "Tools", "Messages"} {
		for _, btn := range rawButtonRe.FindAllString(sectionHTML(t, page, section), -1) {
			if m := rawTabRe.FindStringSubmatch(btn); m == nil || m[1] != "raw-request" {
				t.Errorf("%s button = %s, want data-raw-tab=raw-request", section, btn)
			}
		}
	}
}

// The scroll behaviour itself needs a browser; these pin the pieces of the
// page that make it work.
func TestJump_RawJumpRendersEveryRowOnceBeforeScrolling(t *testing.T) {
	page := chromePages(t)["capture"]
	if !strings.Contains(page, ".raw.measuring .rl { content-visibility: visible; }") {
		t.Errorf("page has no rule that renders every raw row while a jump measures")
	}
	if !strings.Contains(page, "pre.classList.add('measuring')") {
		t.Errorf("raw jump does not turn measuring on")
	}
}

func TestFold_SectionCollapseKeepsTheSectionInView(t *testing.T) {
	page := chromePages(t)["capture"]
	if !strings.Contains(page, "keepInView(section, ") {
		t.Errorf("section collapse does not scroll the section back into view")
	}
}

func TestFold_ClosingACardFromItsPinnedSummaryKeepsTheCardInView(t *testing.T) {
	page := chromePages(t)["capture"]
	if !strings.Contains(page, "keepInView(card, ") {
		t.Errorf("closing a card does not scroll the card back into view")
	}
}
