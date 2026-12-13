package ui

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// getBody GETs url and returns the status code and body.
func getBody(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s failed: %v", url, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("failed to read body of %s: %v", url, err)
	}
	return resp.StatusCode, string(body)
}

var anchorTag = regexp.MustCompile(`<a\b[^>]*>`)

// selectedRows returns the opening tags of every anchor marked as the
// current page, i.e. the highlighted rows in the list.
func selectedRows(page string) []string {
	var out []string
	for _, tag := range anchorTag.FindAllString(page, -1) {
		if strings.Contains(tag, `aria-current="page"`) {
			out = append(out, tag)
		}
	}
	return out
}

// rowHTML returns the inner HTML of the list row linking to capture id.
func rowHTML(t *testing.T, page, id string) string {
	t.Helper()
	re := regexp.MustCompile(`(?s)<a\b[^>]*href="/captures/` + regexp.QuoteMeta(id) + `"[^>]*>(.*?)</a>`)
	m := re.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no list row for capture %s in:\n%s", id, page)
	}
	return m[1]
}

func TestPage_CaptureURLShowsListAndSelectedDetail(t *testing.T) {
	logsDir := t.TempDir()
	archiveDir := filepath.Join(logsDir, "archive")
	writeCapture(t, logsDir, "20260101T150000-000001", "2026-01-01T15:00:00Z", "claude-other", "POST /v1/messages", 200)
	writeDetailFixture(t, logsDir, "20260101T090000-000001")

	srv := httptest.NewServer(New(logsDir, archiveDir))
	defer srv.Close()

	status, got := getBody(t, srv.URL+"/captures/20260101T090000-000001")
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}

	// Both rows are listed, and the selected capture's content is shown.
	for _, want := range []string{"claude-other", "claude-detail", "base prompt", "final reply", "Refresh", "Clear", "Archive"} {
		if !strings.Contains(got, want) {
			t.Errorf("capture page missing %q, got:\n%s", want, got)
		}
	}

	selected := selectedRows(got)
	if len(selected) != 1 {
		t.Fatalf("selected rows = %d, want exactly 1: %v", len(selected), selected)
	}
	if !strings.Contains(selected[0], `href="/captures/20260101T090000-000001"`) {
		t.Errorf("selected row = %s, want the row for the requested capture", selected[0])
	}
}

func TestPage_RootHasListAndEmptyRightPane(t *testing.T) {
	logsDir := t.TempDir()
	archiveDir := filepath.Join(logsDir, "archive")
	writeDetailFixture(t, logsDir, "20260101T090000-000001")

	srv := httptest.NewServer(New(logsDir, archiveDir))
	defer srv.Close()

	status, got := getBody(t, srv.URL+"/")
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if !strings.Contains(got, "claude-detail") {
		t.Errorf("root page missing list row, got:\n%s", got)
	}
	if rows := selectedRows(got); len(rows) != 0 {
		t.Errorf("root page has selected rows %v, want none", rows)
	}
	for _, notWant := range []string{"<article", "base prompt", "final reply"} {
		if strings.Contains(got, notWant) {
			t.Errorf("root page right pane not empty: found %q in:\n%s", notWant, got)
		}
	}
}

func TestPage_EmptyLogsDirHasToolbarAndEmptyPanes(t *testing.T) {
	logsDir := t.TempDir()
	archiveDir := filepath.Join(logsDir, "archive")

	srv := httptest.NewServer(New(logsDir, archiveDir))
	defer srv.Close()

	status, got := getBody(t, srv.URL+"/")
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	for _, want := range []string{"No captures yet.", "Refresh", "Clear", "Archive"} {
		if !strings.Contains(got, want) {
			t.Errorf("empty page missing %q, got:\n%s", want, got)
		}
	}
	if strings.Contains(got, "<article") {
		t.Errorf("empty page has a capture in the right pane, got:\n%s", got)
	}
}

func TestPage_NotFound(t *testing.T) {
	logsDir := t.TempDir()
	archiveDir := filepath.Join(logsDir, "archive")
	writeDetailFixture(t, logsDir, "20260101T090000-000001")
	// A capture directory whose formatted.json hasn't been written yet.
	if err := os.MkdirAll(filepath.Join(logsDir, "20260101T120000-000001"), 0o755); err != nil {
		t.Fatalf("failed to create in-flight capture dir: %v", err)
	}

	srv := httptest.NewServer(New(logsDir, archiveDir))
	defer srv.Close()

	for name, path := range map[string]string{
		"unknown id":          "/captures/does-not-exist",
		"malformed id":        "/captures/a%2Fb",
		"traversal id":        "/captures/..%2f..%2fetc",
		"nul byte id":         "/captures/%00",
		"nul byte suffix":     "/captures/20260101T090000-000001%00",
		"over-long id":        "/captures/" + strings.Repeat("a", 5000),
		"in-flight capture":   "/captures/20260101T120000-000001",
		"unknown top-level":   "/nope",
		"captures index":      "/captures/",
		"selected id, nested": "/captures/20260101T090000-000001/extra",
	} {
		t.Run(name, func(t *testing.T) {
			status, _ := getBody(t, srv.URL+path)
			if status != http.StatusNotFound {
				t.Errorf("GET status = %d, want 404", status)
			}
		})
	}
}

func TestPage_ListRowShowsLocalTimeModelEndpointAndStatus(t *testing.T) {
	logsDir := t.TempDir()
	archiveDir := filepath.Join(logsDir, "archive")
	const ts = "2026-01-01T09:30:15Z"
	writeCapture(t, logsDir, "20260101T093015-000001", ts, "claude-row", "POST /v1/messages", 200)

	srv := httptest.NewServer(New(logsDir, archiveDir))
	defer srv.Close()

	_, got := getBody(t, srv.URL+"/")
	row := rowHTML(t, got, "20260101T093015-000001")

	parsed, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		t.Fatalf("bad test timestamp: %v", err)
	}
	wantTime := parsed.Local().Format("2006-01-02 15:04:05")

	idxTime := strings.Index(row, wantTime)
	idxModel := strings.Index(row, "claude-row")
	idxEndpoint := strings.Index(row, "POST /v1/messages")
	idxStatus := strings.Index(row, "200")
	if idxTime == -1 || idxModel == -1 || idxEndpoint == -1 || idxStatus == -1 {
		t.Fatalf("row missing time %q, model, endpoint or status:\n%s", wantTime, row)
	}
	// Line 1 (time, model) comes before line 2 (endpoint, status).
	if !(idxTime < idxModel && idxModel < idxEndpoint && idxEndpoint < idxStatus) {
		t.Errorf("row content out of order: time=%d model=%d endpoint=%d status=%d\n%s", idxTime, idxModel, idxEndpoint, idxStatus, row)
	}
	if strings.Contains(row, ts) {
		t.Errorf("row shows the raw UTC timestamp %q, want local time:\n%s", ts, row)
	}
}

func TestPage_StatusBadgeClass(t *testing.T) {
	logsDir := t.TempDir()
	archiveDir := filepath.Join(logsDir, "archive")
	writeCapture(t, logsDir, "c200", "2026-01-01T09:00:00Z", "m", "POST /v1/messages", 200)
	writeCapture(t, logsDir, "c201", "2026-01-01T09:00:01Z", "m", "POST /v1/messages", 201)
	writeCapture(t, logsDir, "c404", "2026-01-01T09:00:02Z", "m", "POST /v1/messages", 404)
	writeCapture(t, logsDir, "c500", "2026-01-01T09:00:03Z", "m", "POST /v1/messages", 500)
	writeCapture(t, logsDir, "c302", "2026-01-01T09:00:04Z", "m", "POST /v1/messages", 302)
	writeCapture(t, logsDir, "c0", "2026-01-01T09:00:05Z", "m", "POST /v1/messages", 0)

	srv := httptest.NewServer(New(logsDir, archiveDir))
	defer srv.Close()

	_, got := getBody(t, srv.URL+"/")

	for id, want := range map[string]string{
		"c200": "badge-ok",
		"c201": "badge-ok",
		"c404": "badge-error",
		"c500": "badge-error",
		"c302": "badge-neutral",
		"c0":   "badge-neutral",
	} {
		row := rowHTML(t, got, id)
		for _, class := range []string{"badge-ok", "badge-error", "badge-neutral"} {
			has := strings.Contains(row, class)
			if class == want && !has {
				t.Errorf("row %s missing %s:\n%s", id, want, row)
			}
			if class != want && has {
				t.Errorf("row %s has %s, want only %s:\n%s", id, class, want, row)
			}
		}
	}
}

func TestPage_UsesOnlyEmbeddedAssets(t *testing.T) {
	logsDir := t.TempDir()
	archiveDir := filepath.Join(logsDir, "archive")
	writeDetailFixture(t, logsDir, "20260101T090000-000001")

	srv := httptest.NewServer(New(logsDir, archiveDir))
	defer srv.Close()

	_, got := getBody(t, srv.URL+"/captures/20260101T090000-000001")
	if !strings.Contains(got, "<style") {
		t.Errorf("page has no embedded stylesheet, got:\n%s", got)
	}
	for _, notWant := range []string{`<link rel="stylesheet"`, "<script src", "http://", "https://", "@import"} {
		if strings.Contains(got, notWant) {
			t.Errorf("page references an external asset (%q), got:\n%s", notWant, got)
		}
	}
}
