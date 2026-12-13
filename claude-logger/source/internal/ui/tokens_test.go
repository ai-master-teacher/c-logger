package ui

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// writeUsageCapture writes a capture whose response carries the given usage
// JSON; an empty usage writes a response without one.
func writeUsageCapture(t *testing.T, logsDir, dirName, usage string) {
	t.Helper()
	dir := filepath.Join(logsDir, dirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("failed to create capture dir: %v", err)
	}
	usageField := ""
	if usage != "" {
		usageField = `, "usage": ` + usage
	}
	formatted := `{
		"meta": {"timestamp": "2026-01-01T09:00:00Z", "model": "claude-tokens", "endpoint": "POST /v1/messages", "statusCode": 200},
		"headers": {"content-type": "application/json"},
		"params": {"max_tokens": 1024},
		"response": {"role": "assistant", "content": [{"type": "text", "text": "hi"}]` + usageField + `}
	}`
	if err := os.WriteFile(filepath.Join(dir, "formatted.json"), []byte(formatted), 0o644); err != nil {
		t.Fatalf("failed to write formatted.json: %v", err)
	}
}

const fullUsage = `{"input_tokens": 504, "cache_creation_input_tokens": 34, "cache_read_input_tokens": 26194,
	"cache_creation": {"ephemeral_5m_input_tokens": 0, "ephemeral_1h_input_tokens": 34},
	"output_tokens": 1011, "output_tokens_details": {"thinking_tokens": 15}}`

// tokensSection returns the inner HTML of the detail pane's Tokens card, or ""
// when there is none.
func tokensSection(page string) string {
	m := regexp.MustCompile(`(?s)<summary>Tokens(.*?)</details>`).FindStringSubmatch(page)
	if m == nil {
		return ""
	}
	return m[1]
}

// tokenRow reports whether the section has a row labelled label showing value.
func tokenRow(section, label, value string) bool {
	re := regexp.MustCompile(`(?s)<dt[^>]*>` + regexp.QuoteMeta(label) + `</dt>\s*<dd[^>]*>` + regexp.QuoteMeta(value) + `</dd>`)
	return re.MatchString(section)
}

func TestTokens_ListRowShowsCompactTotalBeforeStatus(t *testing.T) {
	logsDir := t.TempDir()
	writeUsageCapture(t, logsDir, "20260101T090000-000001", fullUsage)

	srv := httptest.NewServer(New(logsDir, filepath.Join(logsDir, "archive")))
	defer srv.Close()

	_, page := getBody(t, srv.URL+"/")
	row := rowHTML(t, page, "20260101T090000-000001")

	// 504 + 34 + 26194 + (1011 - 15 thinking) = 27728
	idxTokens := strings.Index(row, "27.7k tok")
	idxStatus := strings.Index(row, ">200<")
	if idxTokens == -1 {
		t.Fatalf("row missing compact total 27.7k tok:\n%s", row)
	}
	if !(strings.Index(row, "POST /v1/messages") < idxTokens && idxTokens < idxStatus) {
		t.Errorf("token total should sit between endpoint and status badge:\n%s", row)
	}
}

func TestTokens_DetailCardBetweenParamsAndHeaders(t *testing.T) {
	logsDir := t.TempDir()
	writeUsageCapture(t, logsDir, "20260101T090000-000001", fullUsage)

	srv := httptest.NewServer(New(logsDir, filepath.Join(logsDir, "archive")))
	defer srv.Close()

	_, page := getBody(t, srv.URL+"/captures/20260101T090000-000001")
	idxMetadata := strings.Index(page, "<h2>Metadata</h2>")
	idxParams := strings.Index(page, "<summary>Params</summary>")
	idxTokens := strings.Index(page, "<summary>Tokens")
	idxHeaders := strings.Index(page, "<summary>Headers</summary>")
	if idxTokens == -1 {
		t.Fatalf("detail pane has no Tokens section")
	}
	if !(idxMetadata != -1 && idxMetadata < idxParams && idxParams < idxTokens && idxTokens < idxHeaders) {
		t.Errorf("Tokens card should sit under Metadata, after Params and before Headers: metadata=%d params=%d tokens=%d headers=%d", idxMetadata, idxParams, idxTokens, idxHeaders)
	}

	section := tokensSection(page)
	for _, row := range [][2]string{
		{"Input", "504"},
		{"Cache read", "26,194"},
		{"Cache write", "34"},
		{"5 min", "0"},
		{"1 hour", "34"},
		{"Output", "1,011"},
		{"Output written", "996"},
		{"Thinking (this turn only)", "15"},
		{"Total context", "27,728"},
	} {
		if !tokenRow(section, row[0], row[1]) {
			t.Errorf("Tokens section missing row %s = %s:\n%s", row[0], row[1], section)
		}
	}
	order := []string{">Input<", ">Cache read<", ">Cache write<", ">5 min<", ">1 hour<", ">Output<", ">Output written<", ">Thinking (this turn only)<", ">Total context<"}
	last := -1
	for _, label := range order {
		i := strings.Index(section, label)
		if i <= last {
			t.Errorf("row %s out of order in:\n%s", label, section)
		}
		last = i
	}
}

func TestTokens_SubRowsOnlyWhenBreakdownPresent(t *testing.T) {
	logsDir := t.TempDir()
	writeUsageCapture(t, logsDir, "20260101T090000-000001",
		`{"input_tokens": 10, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0, "output_tokens": 5}`)

	srv := httptest.NewServer(New(logsDir, filepath.Join(logsDir, "archive")))
	defer srv.Close()

	_, page := getBody(t, srv.URL+"/captures/20260101T090000-000001")
	section := tokensSection(page)
	if !tokenRow(section, "Total context", "15") {
		t.Fatalf("Tokens section missing Total context = 15:\n%s", section)
	}
	for _, label := range []string{">5 min<", ">1 hour<", ">Output written<", ">Thinking"} {
		if strings.Contains(section, label) {
			t.Errorf("sub-row %s shown without its breakdown in usage:\n%s", label, section)
		}
	}
}

func TestTokens_NothingShownWithoutUsage(t *testing.T) {
	for name, usage := range map[string]string{"missing": "", "null": "null"} {
		t.Run(name, func(t *testing.T) {
			logsDir := t.TempDir()
			writeUsageCapture(t, logsDir, "20260101T090000-000001", usage)

			srv := httptest.NewServer(New(logsDir, filepath.Join(logsDir, "archive")))
			defer srv.Close()

			_, page := getBody(t, srv.URL+"/captures/20260101T090000-000001")
			if row := rowHTML(t, page, "20260101T090000-000001"); strings.Contains(row, "row-tokens") {
				t.Errorf("row shows a token total without usage:\n%s", row)
			}
			if strings.Contains(page, "<summary>Tokens") {
				t.Errorf("detail pane shows a Tokens section without usage")
			}
		})
	}
}

func TestCompactTokens(t *testing.T) {
	for _, tc := range []struct {
		n    int
		want string
	}{
		{0, "0"},
		{999, "999"},
		{1000, "1k"},
		{1049, "1k"},
		{26743, "26.7k"},
		{999_949, "999.9k"},
		{999_950, "1M"},
		{1_250_000, "1.3M"},
	} {
		if got := compactTokens(tc.n); got != tc.want {
			t.Errorf("compactTokens(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
}

func TestGroupThousands(t *testing.T) {
	for _, tc := range []struct {
		n    int
		want string
	}{
		{0, "0"},
		{999, "999"},
		{1000, "1,000"},
		{26743, "26,743"},
		{1234567, "1,234,567"},
	} {
		if got := groupThousands(tc.n); got != tc.want {
			t.Errorf("groupThousands(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
}

func TestTokens_RawButtonOpensTheRawResponseTab(t *testing.T) {
	logsDir := t.TempDir()
	writeUsageCapture(t, logsDir, "20260101T090000-000001", fullUsage)

	srv := httptest.NewServer(New(logsDir, filepath.Join(logsDir, "archive")))
	defer srv.Close()

	_, page := getBody(t, srv.URL+"/captures/20260101T090000-000001")
	btns := rawButtonRe.FindAllString(sectionHTML(t, page, "Tokens"), -1)
	if len(btns) != 1 {
		t.Fatalf("Tokens has %d raw buttons, want 1", len(btns))
	}
	if m := rawTabRe.FindStringSubmatch(btns[0]); m == nil || m[1] != "raw-response" {
		t.Errorf("Tokens button = %s, want data-raw-tab=raw-response", btns[0])
	}
	if rawLineRe.MatchString(btns[0]) {
		t.Errorf("Tokens button carries a request line: %s", btns[0])
	}
}
