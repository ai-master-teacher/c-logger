// Package ui serves the embedded web UI for browsing captures written by
// the proxy: a two-pane viewer with a reverse-chronological capture list on
// the left and the selected capture's detail on the right.
package ui

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"request-logger-go/internal/capture"
)

// logUIError reports an internal failure to stderr, matching the proxy
// package's convention of logging unexpected failures rather than leaking
// internal detail to the client.
func logUIError(context string, err error) {
	fmt.Fprintf(os.Stderr, "request-logger-go: %s: %v\n", context, err)
}

//go:embed templates/*.html.tmpl
var templateFS embed.FS

// iconICO is claude.ai's favicon, served at /claude-icon.ico so the page stays
// free of external assets. Not /favicon.ico: browsers remember that URL as
// missing for hosts that once 404'd it, and then never show the icon.
//
//go:embed assets/claude-icon.ico
var iconICO []byte

func iconHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/x-icon")
	if _, err := w.Write(iconICO); err != nil {
		logUIError("failed to write icon", err)
	}
}

// prettyJSON re-indents a raw JSON fragment for display. Fragments that
// fail to parse (shouldn't happen for anything sourced from formatted.json)
// are shown verbatim rather than dropped.
func prettyJSON(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var buf bytes.Buffer
	if err := json.Indent(&buf, raw, "", "  "); err != nil {
		return string(raw)
	}
	return buf.String()
}

var templates = template.Must(template.New("").Funcs(template.FuncMap{
	"displayJSON":    displayJSON,
	"toolViews":      toolViews,
	"textLines":      textLines,
	"compactTokens":  compactTokens,
	"groupThousands": groupThousands,
}).ParseFS(templateFS, "templates/*.html.tmpl"))

// captureMeta mirrors the subset of formatted.json's "meta" object the list
// page needs. Kept local (rather than importing the proxy package's type)
// so the UI only depends on the on-disk JSON shape, not proxy internals.
type captureMeta struct {
	Timestamp  string `json:"timestamp"`
	Model      string `json:"model"`
	Endpoint   string `json:"endpoint"`
	StatusCode int    `json:"statusCode"`
}

// captureSummary is one row in the capture list.
type captureSummary struct {
	ID     string
	Meta   captureMeta
	Tokens *tokenUsage
}

// LocalTime renders the capture timestamp in the machine's local zone. A
// timestamp that doesn't parse is shown as recorded.
func (c captureSummary) LocalTime() string {
	t, err := time.Parse(time.RFC3339, c.Meta.Timestamp)
	if err != nil {
		return c.Meta.Timestamp
	}
	return t.Local().Format("2006-01-02 15:04:05")
}

// BadgeClass is the CSS class colouring the row's status badge: green for
// 2xx, red for 4xx/5xx, neutral for everything else.
func (c captureSummary) BadgeClass() string {
	switch code := c.Meta.StatusCode; {
	case code >= 200 && code < 300:
		return "badge-ok"
	case code >= 400 && code < 600:
		return "badge-error"
	default:
		return "badge-neutral"
	}
}

// block mirrors the proxy package's content-block shape as it appears in
// formatted.json. Kept local for the same reason as captureMeta: the UI
// depends on the on-disk JSON shape, not proxy internals.
type block struct {
	Type string `json:"type"`

	Text string `json:"text,omitempty"`

	Thinking string `json:"thinking,omitempty"`

	ID    string          `json:"id,omitempty"`
	Name  string          `json:"name,omitempty"`
	Input json.RawMessage `json:"input,omitempty"`

	ToolUseID string  `json:"toolUseId,omitempty"`
	IsError   bool    `json:"isError,omitempty"`
	Content   []block `json:"content,omitempty"`

	MediaType string `json:"mediaType,omitempty"`
	ByteCount int    `json:"byteCount,omitempty"`

	Raw json.RawMessage `json:"raw,omitempty"`
}

// message is one turn in the request's conversation history.
type message struct {
	Role    string  `json:"role"`
	Content []block `json:"content"`
}

// response is the reassembled reply, a sibling of messages.
type response struct {
	Role       string          `json:"role,omitempty"`
	Content    []block         `json:"content,omitempty"`
	StopReason string          `json:"stopReason,omitempty"`
	Usage      json.RawMessage `json:"usage,omitempty"`
}

// rawFallback mirrors the proxy package's degraded-capture shape.
type rawFallback struct {
	Request  string `json:"request,omitempty"`
	Response string `json:"response,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// formattedCapture is the structured document written to formatted.json,
// as consumed by the detail pane.
type formattedCapture struct {
	Meta        captureMeta                `json:"meta"`
	Headers     map[string]string          `json:"headers,omitempty"`
	Params      map[string]json.RawMessage `json:"params,omitempty"`
	System      []block                    `json:"system,omitempty"`
	Tools       []json.RawMessage          `json:"tools,omitempty"`
	Messages    []message                  `json:"messages,omitempty"`
	Response    *response                  `json:"response,omitempty"`
	RawFallback *rawFallback               `json:"rawFallback,omitempty"`
}

// New returns an http.Handler serving the web UI. logsDir is scanned for
// captures on every page request; archiveDir (and anything under it)
// is excluded from the listing.
func New(logsDir, archiveDir string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", pageHandler(logsDir, archiveDir))
	mux.HandleFunc("GET /claude-icon.ico", iconHandler)
	mux.HandleFunc("GET /captures/{id}", pageHandler(logsDir, archiveDir))
	mux.HandleFunc("GET /captures/{id}/raw/request", rawFileHandler(logsDir, "application/json", prettyRequest, capture.RequestFile))
	// The readable form exists only where the raw response is binary or
	// gzipped, and is then the one worth showing.
	mux.HandleFunc("GET /captures/{id}/raw/response", rawFileHandler(logsDir, "text/plain; charset=utf-8", prettyResponse,
		capture.ReadableResponseFile, capture.RawResponseFile))
	mux.HandleFunc("POST /actions/clear", actionsClearHandler(logsDir, archiveDir))
	mux.HandleFunc("POST /actions/archive", actionsArchiveHandler(logsDir, archiveDir))
	return mux
}

// nonArchiveEntries lists the directory entries directly under logsDir,
// excluding archiveDir itself (which may live under logsDir).
func nonArchiveEntries(logsDir, archiveDir string) ([]os.DirEntry, error) {
	entries, err := os.ReadDir(logsDir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	absArchiveDir, err := filepath.Abs(archiveDir)
	if err != nil {
		return nil, err
	}

	var filtered []os.DirEntry
	for _, entry := range entries {
		absDir, err := filepath.Abs(filepath.Join(logsDir, entry.Name()))
		if err != nil {
			continue
		}
		if absDir == absArchiveDir {
			continue
		}
		filtered = append(filtered, entry)
	}
	return filtered, nil
}

// clearLogsDir deletes everything directly under logsDir except archiveDir.
func clearLogsDir(logsDir, archiveDir string) error {
	entries, err := nonArchiveEntries(logsDir, archiveDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := os.RemoveAll(filepath.Join(logsDir, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

// archiveLogsDir moves everything directly under logsDir (except archiveDir)
// into a fresh timestamped subdirectory under archiveDir.
func archiveLogsDir(logsDir, archiveDir string) error {
	entries, err := nonArchiveEntries(logsDir, archiveDir)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return nil
	}

	if err := os.MkdirAll(archiveDir, 0o755); err != nil {
		return err
	}
	dest, err := os.MkdirTemp(archiveDir, time.Now().UTC().Format("20060102T150405")+"-")
	if err != nil {
		return err
	}

	for _, entry := range entries {
		src := filepath.Join(logsDir, entry.Name())
		dst := filepath.Join(dest, entry.Name())
		if err := os.Rename(src, dst); err != nil {
			return err
		}
	}
	return nil
}

func actionsClearHandler(logsDir, archiveDir string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := clearLogsDir(logsDir, archiveDir); err != nil {
			logUIError("failed to clear logs dir", err)
			http.Error(w, "failed to clear logs directory", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func actionsArchiveHandler(logsDir, archiveDir string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := archiveLogsDir(logsDir, archiveDir); err != nil {
			logUIError("failed to archive logs dir", err)
			http.Error(w, "failed to archive logs directory", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// captureDir resolves a capture id from a URL path to its directory under
// logsDir, rejecting anything that could escape logsDir (e.g. "..",
// path separators) or that can never be a directory name (NUL bytes, names
// over the 255-byte filesystem limit), so those are a 404 rather than an
// I/O error.
func captureDir(logsDir, id string) (string, bool) {
	if id == "" || id != filepath.Base(id) || id == "." || id == ".." {
		return "", false
	}
	if len(id) > 255 || strings.ContainsRune(id, 0) {
		return "", false
	}
	return filepath.Join(logsDir, id), true
}

// readCaptureFile resolves id to its capture directory under logsDir and
// reads fileName from it, reporting whether the id was well-formed and
// whether the file existed so callers can turn either into a 404.
func readCaptureFile(logsDir, id, fileName string) (data []byte, dirOK, fileOK bool, err error) {
	dir, ok := captureDir(logsDir, id)
	if !ok {
		return nil, false, false, nil
	}
	data, err = os.ReadFile(filepath.Join(dir, fileName))
	if os.IsNotExist(err) {
		return nil, true, false, nil
	}
	if err != nil {
		return nil, true, true, err
	}
	return data, true, true, nil
}

// readPreferredCaptureFile is readCaptureFile for the first file of
// byPreference, most preferred first, that the capture has. fileName is the
// one that was read, or that failed to be.
func readPreferredCaptureFile(logsDir, id string, byPreference []string) (fileName string, data []byte, dirOK, fileOK bool, err error) {
	for _, fileName = range byPreference {
		data, dirOK, fileOK, err = readCaptureFile(logsDir, id, fileName)
		if fileOK {
			break
		}
	}
	return fileName, data, dirOK, fileOK, err
}

// rawFileHandler serves a capture's file for one of the detail pane's raw
// tabs, passed through pretty. byPreference names the files that can fill the
// tab, most preferred first. The file on disk is never modified.
func rawFileHandler(logsDir, contentType string, pretty func([]byte) []byte, byPreference ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		fileName, data, dirOK, fileOK, err := readPreferredCaptureFile(logsDir, r.PathValue("id"), byPreference)
		if !dirOK || !fileOK {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			logUIError("failed to read "+fileName, err)
			http.Error(w, "failed to read capture", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", contentType)
		if _, err := w.Write(pretty(data)); err != nil {
			logUIError("failed to write "+fileName+" response", err)
		}
	}
}

// selectedCapture is the capture shown in the right pane.
type selectedCapture struct {
	ID  string
	Doc formattedCapture
	Raw rawLines
}

// pageData is everything the page template needs. Selected is nil (and the
// right pane empty) on the root URL.
type pageData struct {
	Captures   []captureSummary
	SelectedID string
	Selected   *selectedCapture
}

// loadCapture reads and parses a capture's formatted.json. found is false for
// a malformed id or a capture without a formatted.json.
func loadCapture(logsDir, id string) (sel *selectedCapture, found bool, err error) {
	data, dirOK, fileOK, err := readCaptureFile(logsDir, id, capture.FormattedFile)
	if !dirOK || !fileOK {
		return nil, false, nil
	}
	if err != nil {
		return nil, true, fmt.Errorf("read formatted.json: %w", err)
	}
	var doc formattedCapture
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, true, fmt.Errorf("parse formatted.json: %w", err)
	}
	// A missing or unreadable request.json just means no raw buttons.
	request, _, _, _ := readCaptureFile(logsDir, id, capture.RequestFile)
	return &selectedCapture{ID: id, Doc: doc, Raw: locateRawLines(request)}, true, nil
}

// pageHandler renders the two-pane viewer. It serves both the root URL (list
// only) and /captures/{id} (list plus that capture); any other path, and any
// unknown or malformed id, is a 404.
func pageHandler(logsDir, archiveDir string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if id == "" && r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}

		var data pageData
		if id != "" {
			sel, found, err := loadCapture(logsDir, id)
			if !found {
				http.NotFound(w, r)
				return
			}
			if err != nil {
				logUIError("failed to load capture", err)
				http.Error(w, "failed to read capture", http.StatusInternalServerError)
				return
			}
			data.Selected = sel
			data.SelectedID = id
		}

		captures, err := listCaptures(logsDir, archiveDir)
		if err != nil {
			logUIError("failed to read logs directory", err)
			http.Error(w, "failed to read logs directory", http.StatusInternalServerError)
			return
		}
		data.Captures = captures

		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := templates.ExecuteTemplate(w, "page.html.tmpl", data); err != nil {
			// The template may have already written part of the body, so the
			// response is potentially committed; log rather than attempt a
			// second HTTP error response.
			logUIError("failed to render page", err)
		}
	}
}

// listCaptures reads every capture directory directly under logsDir
// (excluding archiveDir), in reverse-chronological order by meta.timestamp.
// A capture directory without a readable formatted.json (e.g. still being
// written) is skipped rather than failing the whole listing.
func listCaptures(logsDir, archiveDir string) ([]captureSummary, error) {
	entries, err := nonArchiveEntries(logsDir, archiveDir)
	if err != nil {
		return nil, err
	}

	var captures []captureSummary
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(logsDir, entry.Name())

		data, err := os.ReadFile(filepath.Join(dir, capture.FormattedFile))
		if err != nil {
			continue
		}
		var doc struct {
			Meta     captureMeta `json:"meta"`
			Response *response   `json:"response"`
		}
		if err := json.Unmarshal(data, &doc); err != nil {
			continue
		}
		captures = append(captures, captureSummary{ID: entry.Name(), Meta: doc.Meta, Tokens: doc.Response.tokens()})
	}

	sort.Slice(captures, func(i, j int) bool {
		return captures[i].Meta.Timestamp > captures[j].Meta.Timestamp
	})

	return captures, nil
}
