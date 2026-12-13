package ui

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// writeCapture writes a minimal formatted.json under logsDir/dirName so the
// list page has something to read meta from.
func writeCapture(t *testing.T, logsDir, dirName, timestamp, model, endpoint string, status int) {
	t.Helper()
	dir := filepath.Join(logsDir, dirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("failed to create capture dir: %v", err)
	}
	body := `{
		"meta": {
			"timestamp": "` + timestamp + `",
			"model": "` + model + `",
			"endpoint": "` + endpoint + `",
			"statusCode": ` + strconv.Itoa(status) + `
		}
	}`
	if err := os.WriteFile(filepath.Join(dir, "formatted.json"), []byte(body), 0o644); err != nil {
		t.Fatalf("failed to write formatted.json: %v", err)
	}
}

func TestList_ReverseChronologicalOrder(t *testing.T) {
	logsDir := t.TempDir()
	archiveDir := filepath.Join(logsDir, "archive")

	writeCapture(t, logsDir, "20260101T090000-000001", "2026-01-01T09:00:00Z", "claude-oldest", "POST /v1/messages", 200)
	writeCapture(t, logsDir, "20260101T120000-000001", "2026-01-01T12:00:00Z", "claude-middle", "POST /v1/messages", 200)
	writeCapture(t, logsDir, "20260101T150000-000001", "2026-01-01T15:00:00Z", "claude-newest", "POST /v1/messages", 500)

	srv := httptest.NewServer(New(logsDir, archiveDir))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatalf("GET / failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	got := string(body)

	idxNewest := strings.Index(got, "claude-newest")
	idxMiddle := strings.Index(got, "claude-middle")
	idxOldest := strings.Index(got, "claude-oldest")

	if idxNewest == -1 || idxMiddle == -1 || idxOldest == -1 {
		t.Fatalf("list page missing an expected capture, got:\n%s", got)
	}
	if !(idxNewest < idxMiddle && idxMiddle < idxOldest) {
		t.Errorf("captures not in reverse-chronological order: newest=%d middle=%d oldest=%d", idxNewest, idxMiddle, idxOldest)
	}
}

func TestList_ExcludesArchiveDir(t *testing.T) {
	logsDir := t.TempDir()
	archiveDir := filepath.Join(logsDir, "archive")

	writeCapture(t, logsDir, "20260101T090000-000001", "2026-01-01T09:00:00Z", "claude-active", "POST /v1/messages", 200)
	writeCapture(t, archiveDir, "20250101T090000-000001", "2025-01-01T09:00:00Z", "claude-archived", "POST /v1/messages", 200)

	srv := httptest.NewServer(New(logsDir, archiveDir))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatalf("GET / failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	got := string(body)

	if !strings.Contains(got, "claude-active") {
		t.Errorf("list page missing active capture, got:\n%s", got)
	}
	if strings.Contains(got, "claude-archived") {
		t.Errorf("list page shows archived capture, want it excluded, got:\n%s", got)
	}
}

func TestList_EmptyLogsDir(t *testing.T) {
	logsDir := t.TempDir()
	archiveDir := filepath.Join(logsDir, "archive")

	srv := httptest.NewServer(New(logsDir, archiveDir))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatalf("GET / failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
}

func TestList_IgnoresDirWithoutFormattedJSON(t *testing.T) {
	logsDir := t.TempDir()
	archiveDir := filepath.Join(logsDir, "archive")

	// A capture directory whose formatted.json hasn't been written yet
	// (still in flight) should be skipped, not crash the list page.
	if err := os.MkdirAll(filepath.Join(logsDir, "20260101T090000-000001"), 0o755); err != nil {
		t.Fatalf("failed to create in-flight capture dir: %v", err)
	}
	writeCapture(t, logsDir, "20260101T120000-000001", "2026-01-01T12:00:00Z", "claude-done", "POST /v1/messages", 200)

	srv := httptest.NewServer(New(logsDir, archiveDir))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatalf("GET / failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "claude-done") {
		t.Errorf("list page missing completed capture, got:\n%s", body)
	}
}
