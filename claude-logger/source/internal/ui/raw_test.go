package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// selectedTabRE matches the tab buttons that are marked selected.
var selectedTabRE = regexp.MustCompile(`(?s)<button[^>]*role="tab"[^>]*aria-selected="true"[^>]*>.*?</button>`)

const rawCaptureID = "20260101T090000-000001"

// writeRawFiles overwrites a fixture capture's request.json and response.raw
// with the given bytes, returning their on-disk paths.
func writeRawFiles(t *testing.T, logsDir, request, response string) (reqPath, respPath string) {
	t.Helper()
	writeDetailFixture(t, logsDir, rawCaptureID)
	reqPath = filepath.Join(logsDir, rawCaptureID, "request.json")
	respPath = filepath.Join(logsDir, rawCaptureID, "response.raw")
	if err := os.WriteFile(reqPath, []byte(request), 0o644); err != nil {
		t.Fatalf("write request.json: %v", err)
	}
	if err := os.WriteFile(respPath, []byte(response), 0o644); err != nil {
		t.Fatalf("write response.raw: %v", err)
	}
	return reqPath, respPath
}

func getRaw(t *testing.T, srv *httptest.Server, which string) string {
	t.Helper()
	status, body := getBody(t, srv.URL+"/captures/"+rawCaptureID+"/raw/"+which)
	if status != http.StatusOK {
		t.Fatalf("GET raw %s status = %d, want 200", which, status)
	}
	return body
}

func TestRawTabs_PageHasThreeTabsFormattedDefault(t *testing.T) {
	logsDir := t.TempDir()
	writeDetailFixture(t, logsDir, rawCaptureID)
	srv := httptest.NewServer(New(logsDir, filepath.Join(logsDir, "archive")))
	defer srv.Close()

	_, got := getBody(t, srv.URL+"/captures/"+rawCaptureID)

	for _, want := range []string{"Formatted", "Raw request", "Raw response", `/captures/` + rawCaptureID + `/raw/request`, `/captures/` + rawCaptureID + `/raw/response`} {
		if !strings.Contains(got, want) {
			t.Errorf("capture page missing %q", want)
		}
	}
	selected := selectedTabRE.FindAllString(got, -1)
	if len(selected) != 1 || !strings.Contains(selected[0], "Formatted") {
		t.Errorf("selected tabs = %v, want only Formatted", selected)
	}
	for _, gone := range []string{"View raw request JSON", "View raw response"} {
		if strings.Contains(got, gone) {
			t.Errorf("old raw toggle %q still on the page", gone)
		}
	}
}

func TestRawTabs_EmptyPaneHasNoTabs(t *testing.T) {
	logsDir := t.TempDir()
	writeDetailFixture(t, logsDir, rawCaptureID)
	srv := httptest.NewServer(New(logsDir, filepath.Join(logsDir, "archive")))
	defer srv.Close()

	_, got := getBody(t, srv.URL+"/")
	for _, notWant := range []string{"Raw request", "Raw response"} {
		if strings.Contains(got, notWant) {
			t.Errorf("root page shows %q tab with nothing selected", notWant)
		}
	}
}

func TestRawRequest_IsReindentedValidJSONWithEscapesUntouched(t *testing.T) {
	logsDir := t.TempDir()
	original := `{"model":"m","text":"a\nb \"q\" < tag>","list":[1,2],"empty":{}}`
	reqPath, _ := writeRawFiles(t, logsDir, original, "")
	srv := httptest.NewServer(New(logsDir, filepath.Join(logsDir, "archive")))
	defer srv.Close()

	got := getRaw(t, srv, "request")

	if !strings.Contains(got, "\n  \"model\": \"m\"") {
		t.Errorf("raw request not re-indented:\n%s", got)
	}
	if !strings.Contains(got, `"a\nb \"q\" < tag>"`) {
		t.Errorf("escapes inside strings were altered:\n%s", got)
	}
	if !json.Valid([]byte(got)) {
		t.Errorf("raw request is not valid JSON:\n%s", got)
	}
	var a, b any
	if err := json.Unmarshal([]byte(original), &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(got), &b); err != nil {
		t.Fatal(err)
	}
	if !jsonEqual(a, b) {
		t.Errorf("re-indented request differs in content from the recorded one:\n%s", got)
	}

	onDisk, _ := os.ReadFile(reqPath)
	if string(onDisk) != original {
		t.Errorf("request.json on disk changed: %q", onDisk)
	}
}

func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

func TestRawRequest_NonJSONReturnedAsRecorded(t *testing.T) {
	logsDir := t.TempDir()
	writeRawFiles(t, logsDir, "not json {at all", "")
	srv := httptest.NewServer(New(logsDir, filepath.Join(logsDir, "archive")))
	defer srv.Close()

	if got := getRaw(t, srv, "request"); got != "not json {at all" {
		t.Errorf("raw request = %q, want the recorded bytes", got)
	}
}

func TestRawResponse_KeepsEventLinesAndReindentsDataInPlace(t *testing.T) {
	logsDir := t.TempDir()
	recorded := "event: message_start\n" +
		`data: {"type":"message_start","message":{"id":"m1","usage":{"input_tokens":2}}}` + "\n\n" +
		"event: content_block_delta\n" +
		`data: {"type":"content_block_delta","delta":{"text":"a\nb <"}}` + "\n\n" +
		": keep-alive comment\n" +
		"data: [DONE]\n\n"
	_, respPath := writeRawFiles(t, logsDir, "{}", recorded)
	srv := httptest.NewServer(New(logsDir, filepath.Join(logsDir, "archive")))
	defer srv.Close()

	got := getRaw(t, srv, "response")

	for _, want := range []string{
		"event: message_start\n",
		"event: content_block_delta\n",
		": keep-alive comment\n",
		"data: [DONE]\n",
		"data: {\n  \"type\": \"message_start\",\n  \"message\": {\n    \"id\": \"m1\"",
		`"text": "a\nb <"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("raw response missing %q, got:\n%s", want, got)
		}
	}
	// Each event's data payload sits directly after its data: prefix,
	// and no data line is left as one compact line.
	if strings.Contains(got, `data: {"type"`) {
		t.Errorf("a JSON data line was left compact:\n%s", got)
	}

	onDisk, _ := os.ReadFile(respPath)
	if string(onDisk) != recorded {
		t.Errorf("response.raw on disk changed: %q", onDisk)
	}
}

func TestRawResponse_NonEventStreamJSONIsReindented(t *testing.T) {
	logsDir := t.TempDir()
	writeRawFiles(t, logsDir, "{}", `{"type":"error","error":{"type":"overloaded_error"}}`)
	srv := httptest.NewServer(New(logsDir, filepath.Join(logsDir, "archive")))
	defer srv.Close()

	want := "{\n  \"type\": \"error\",\n  \"error\": {\n    \"type\": \"overloaded_error\"\n  }\n}"
	if got := getRaw(t, srv, "response"); got != want {
		t.Errorf("raw response = %q, want %q", got, want)
	}
}

func TestRawResponse_NonEventStreamNonJSONUntouched(t *testing.T) {
	logsDir := t.TempDir()
	writeRawFiles(t, logsDir, "{}", "upstream connect error\n")
	srv := httptest.NewServer(New(logsDir, filepath.Join(logsDir, "archive")))
	defer srv.Close()

	if got := getRaw(t, srv, "response"); got != "upstream connect error\n" {
		t.Errorf("raw response = %q, want the recorded bytes", got)
	}
}

func TestRawResponse_PrefersDecodedSibling(t *testing.T) {
	logsDir := t.TempDir()
	_, respPath := writeRawFiles(t, logsDir, "{}", "\x00\x00\x00\x2abinary frames")
	decodedPath := filepath.Join(filepath.Dir(respPath), "response.decoded")
	decoded := "event: message_stop\n" + `data: {"type":"message_stop"}` + "\n\n"
	if err := os.WriteFile(decodedPath, []byte(decoded), 0o644); err != nil {
		t.Fatalf("write response.decoded: %v", err)
	}
	srv := httptest.NewServer(New(logsDir, filepath.Join(logsDir, "archive")))
	defer srv.Close()

	want := "event: message_stop\ndata: {\n  \"type\": \"message_stop\"\n}\n\n"
	if got := getRaw(t, srv, "response"); got != want {
		t.Errorf("raw response = %q, want %q", got, want)
	}
}

func TestRawEndpoints_UnknownCaptureNotFound(t *testing.T) {
	logsDir := t.TempDir()
	srv := httptest.NewServer(New(logsDir, filepath.Join(logsDir, "archive")))
	defer srv.Close()

	for _, which := range []string{"request", "response"} {
		if status, _ := getBody(t, srv.URL+"/captures/nope/raw/"+which); status != http.StatusNotFound {
			t.Errorf("raw %s status = %d, want 404", which, status)
		}
	}
}
