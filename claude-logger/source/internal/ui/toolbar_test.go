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

func TestToolbar_PresentOnRootAndCapturePages(t *testing.T) {
	logsDir := t.TempDir()
	archiveDir := filepath.Join(logsDir, "archive")
	writeCapture(t, logsDir, "20260101T090000-000001", "2026-01-01T09:00:00Z", "claude-one", "POST /v1/messages", 200)

	srv := httptest.NewServer(New(logsDir, archiveDir))
	defer srv.Close()

	for _, path := range []string{"/", "/captures/20260101T090000-000001"} {
		_, got := getBody(t, srv.URL+path)
		for _, want := range []string{`id="btn-refresh"`, `id="btn-clear"`, `id="btn-archive"`, "/actions/clear", "/actions/archive"} {
			if !strings.Contains(got, want) {
				t.Errorf("GET %s missing toolbar element %q", path, want)
			}
		}
	}
}

func TestActionsClear_EmptiesLogsDirAndListReflectsIt(t *testing.T) {
	logsDir := t.TempDir()
	archiveDir := filepath.Join(logsDir, "archive")

	writeCapture(t, logsDir, "20260101T090000-000001", "2026-01-01T09:00:00Z", "claude-one", "POST /v1/messages", 200)
	writeCapture(t, logsDir, "20260101T120000-000001", "2026-01-01T12:00:00Z", "claude-two", "POST /v1/messages", 200)

	srv := httptest.NewServer(New(logsDir, archiveDir))
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/actions/clear", "", nil)
	if err != nil {
		t.Fatalf("POST /actions/clear failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", resp.StatusCode)
	}

	entries, err := os.ReadDir(logsDir)
	if err != nil {
		t.Fatalf("failed to read logs dir: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("logs dir not empty after clear: %v", entries)
	}

	listResp, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatalf("GET / failed: %v", err)
	}
	defer listResp.Body.Close()
	body, _ := io.ReadAll(listResp.Body)
	got := string(body)
	if strings.Contains(got, "claude-one") || strings.Contains(got, "claude-two") {
		t.Errorf("list page still shows cleared captures, got:\n%s", got)
	}
	if !strings.Contains(got, "No captures yet.") {
		t.Errorf("list page does not show empty state, got:\n%s", got)
	}

	// The cleared capture's own URL is gone, which is why the UI sends the
	// user back to the root URL after Clear.
	if status, _ := getBody(t, srv.URL+"/captures/20260101T090000-000001"); status != http.StatusNotFound {
		t.Errorf("cleared capture URL status = %d, want 404", status)
	}
}

func TestActionsClear_PreservesArchiveDir(t *testing.T) {
	logsDir := t.TempDir()
	archiveDir := filepath.Join(logsDir, "archive")

	writeCapture(t, logsDir, "20260101T090000-000001", "2026-01-01T09:00:00Z", "claude-active", "POST /v1/messages", 200)
	writeCapture(t, archiveDir, "old-batch", "2025-01-01T09:00:00Z", "claude-archived", "POST /v1/messages", 200)

	srv := httptest.NewServer(New(logsDir, archiveDir))
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/actions/clear", "", nil)
	if err != nil {
		t.Fatalf("POST /actions/clear failed: %v", err)
	}
	defer resp.Body.Close()

	if _, err := os.Stat(filepath.Join(archiveDir, "old-batch", "formatted.json")); err != nil {
		t.Errorf("archive dir contents were removed by clear: %v", err)
	}
}

func TestActionsArchive_MovesCapturesOutOfListIntoTimestampedDir(t *testing.T) {
	logsDir := t.TempDir()
	archiveDir := filepath.Join(logsDir, "archive")

	writeCapture(t, logsDir, "20260101T090000-000001", "2026-01-01T09:00:00Z", "claude-one", "POST /v1/messages", 200)
	writeCapture(t, logsDir, "20260101T120000-000001", "2026-01-01T12:00:00Z", "claude-two", "POST /v1/messages", 200)

	srv := httptest.NewServer(New(logsDir, archiveDir))
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/actions/archive", "", nil)
	if err != nil {
		t.Fatalf("POST /actions/archive failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", resp.StatusCode)
	}

	// The captures should no longer appear in the list.
	listResp, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatalf("GET / failed: %v", err)
	}
	defer listResp.Body.Close()
	body, _ := io.ReadAll(listResp.Body)
	got := string(body)
	if strings.Contains(got, "claude-one") || strings.Contains(got, "claude-two") {
		t.Errorf("list page still shows archived captures, got:\n%s", got)
	}

	// The captures should still exist on disk under a fresh subdirectory of
	// archiveDir.
	archiveEntries, err := os.ReadDir(archiveDir)
	if err != nil {
		t.Fatalf("failed to read archive dir: %v", err)
	}
	if len(archiveEntries) != 1 {
		t.Fatalf("expected exactly one timestamped subdirectory under archive dir, got %d: %v", len(archiveEntries), archiveEntries)
	}
	batchDir := filepath.Join(archiveDir, archiveEntries[0].Name())

	for _, dirName := range []string{"20260101T090000-000001", "20260101T120000-000001"} {
		if _, err := os.Stat(filepath.Join(batchDir, dirName, "formatted.json")); err != nil {
			t.Errorf("expected archived capture %s under %s: %v", dirName, batchDir, err)
		}
	}

	// The logs dir itself should have nothing left besides the archive dir.
	logsEntries, err := os.ReadDir(logsDir)
	if err != nil {
		t.Fatalf("failed to read logs dir: %v", err)
	}
	for _, entry := range logsEntries {
		if entry.Name() != "archive" {
			t.Errorf("unexpected leftover entry in logs dir after archive: %s", entry.Name())
		}
	}
}

// Scroll behaviour needs a browser; these pin the pieces of the page that keep
// the list from being reloaded.
func TestToolbar_RefreshAndRowClicksSwapPartsOfThePageInPlace(t *testing.T) {
	logsDir := t.TempDir()
	writeCapture(t, logsDir, "20260101T090000-000001", "2026-01-01T09:00:00Z", "claude-one", "POST /v1/messages", 200)
	srv := httptest.NewServer(New(logsDir, filepath.Join(logsDir, "archive")))
	defer srv.Close()

	_, got := getBody(t, srv.URL+"/")
	if strings.Contains(got, "location.reload()") && !strings.Contains(got, ".catch(function () { location.reload(); })") {
		t.Errorf("Refresh reloads the whole page")
	}
	for _, want := range []string{"swapList", "swapDetail", "history.pushState", "popstate"} {
		if !strings.Contains(got, want) {
			t.Errorf("page has no %q for in-place updates", want)
		}
	}

	_, got = getBody(t, srv.URL+"/captures/20260101T090000-000001")
	if n := strings.Count(got, "<script data-capture>"); n != 2 {
		t.Errorf("capture page has %d re-runnable capture scripts, want 2", n)
	}
}
