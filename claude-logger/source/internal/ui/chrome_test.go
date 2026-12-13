package ui

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// chromePages returns the root page of an empty logs directory, the root page
// of a populated one, and a capture page.
func chromePages(t *testing.T) map[string]string {
	t.Helper()
	pages := map[string]string{}

	emptyDir := t.TempDir()
	empty := httptest.NewServer(New(emptyDir, filepath.Join(emptyDir, "archive")))
	defer empty.Close()
	_, pages["empty root"] = getBody(t, empty.URL+"/")

	logsDir := t.TempDir()
	writeDetailFixture(t, logsDir, "20260101T090000-000001")
	srv := httptest.NewServer(New(logsDir, filepath.Join(logsDir, "archive")))
	defer srv.Close()
	_, pages["root"] = getBody(t, srv.URL+"/")
	_, pages["capture"] = getBody(t, srv.URL+"/captures/20260101T090000-000001")
	return pages
}

var topbarRe = regexp.MustCompile(`(?s)<header class="topbar">(.*?)</header>`)

func TestChrome_TopBarWithThemeButtonOnEveryPage(t *testing.T) {
	for name, page := range chromePages(t) {
		m := topbarRe.FindStringSubmatch(page)
		if m == nil {
			t.Errorf("%s: no top bar", name)
			continue
		}
		if !strings.Contains(m[1], `id="btn-theme"`) {
			t.Errorf("%s: top bar has no theme button", name)
		}
	}
}

func TestChrome_TabsSitInTopBarOnlyWhenCaptureSelected(t *testing.T) {
	pages := chromePages(t)

	m := topbarRe.FindStringSubmatch(pages["capture"])
	if m == nil {
		t.Fatalf("capture page has no top bar")
	}
	for _, tab := range []string{"Formatted", "Raw request", "Raw response"} {
		if !strings.Contains(m[1], ">"+tab+"</button>") {
			t.Errorf("capture top bar missing %q tab", tab)
		}
	}
	// Tabs come before the theme button, i.e. on its left.
	if strings.Index(m[1], `id="tab-formatted"`) > strings.Index(m[1], `id="btn-theme"`) {
		t.Errorf("tabs should sit left of the theme button")
	}

	for _, name := range []string{"root", "empty root"} {
		m := topbarRe.FindStringSubmatch(pages[name])
		if m == nil {
			t.Fatalf("%s: no top bar", name)
		}
		if strings.Contains(m[1], `role="tab"`) {
			t.Errorf("%s: top bar has tabs with no capture selected", name)
		}
	}
}

func TestChrome_ThemeButtonShowsTheThemeItSwitchesTo(t *testing.T) {
	page := chromePages(t)["capture"]

	// Both labels are present; the stylesheet shows only the one opposite to
	// the current theme.
	for _, want := range []string{">Dark<", ">Light<"} {
		if !strings.Contains(page, want) {
			t.Errorf("theme button missing label %s", want)
		}
	}
}

func TestChrome_ThemeAndDividerWidthAreAppliedBeforeFirstPaint(t *testing.T) {
	for name, page := range chromePages(t) {
		body := strings.Index(page, "<body")
		if body < 0 {
			t.Fatalf("%s: no <body>", name)
		}
		head := page[:body]
		for _, want := range []string{"request-logger-go.theme", "request-logger-go.listWidth", "dataset.theme"} {
			if !strings.Contains(head, want) {
				t.Errorf("%s: <head> script does not reference %q", name, want)
			}
		}
	}
}

func TestChrome_DividerSitsBetweenPanes(t *testing.T) {
	for name, page := range chromePages(t) {
		list := strings.Index(page, `class="pane pane-list"`)
		divider := strings.Index(page, `id="divider"`)
		detail := strings.Index(page, `class="pane pane-detail"`)
		if list < 0 || divider < 0 || detail < 0 || !(list < divider && divider < detail) {
			t.Errorf("%s: divider not between the panes (list=%d divider=%d detail=%d)", name, list, divider, detail)
		}
	}
}

func TestChrome_TabTitleIsClaudeLoggerOnEveryPage(t *testing.T) {
	for name, page := range chromePages(t) {
		if !strings.Contains(page, "<title>Claude Logger</title>") {
			t.Errorf("%s: title is not \"Claude Logger\"", name)
		}
	}
}

var iconLinkRe = regexp.MustCompile(`<link rel="icon"[^>]*href="([^"]+)"`)

func TestChrome_PageHasAnEmbeddedIconThatIsServed(t *testing.T) {
	logsDir := t.TempDir()
	srv := httptest.NewServer(New(logsDir, filepath.Join(logsDir, "archive")))
	defer srv.Close()

	_, page := getBody(t, srv.URL+"/")
	m := iconLinkRe.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("page has no icon link")
	}
	resp, err := http.Get(srv.URL + m[1])
	if err != nil {
		t.Fatalf("GET %s: %v", m[1], err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/x-icon" || !strings.HasPrefix(string(body), "\x00\x00\x01\x00") {
		t.Errorf("icon %s: status %d, type %q, body %.40q", m[1], resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
}
