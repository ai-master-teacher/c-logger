package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func newTestProxy(t *testing.T, upstream *httptest.Server) *httptest.Server {
	t.Helper()
	return newTestProxyWithLogsDir(t, upstream, t.TempDir())
}

func newTestProxyWithLogsDir(t *testing.T, upstream *httptest.Server, logsDir string) *httptest.Server {
	t.Helper()
	return newTestProxyWithOptions(t, upstream, logsDir, false)
}

func newTestProxyWithOptions(t *testing.T, upstream *httptest.Server, logsDir string, insecure bool) *httptest.Server {
	t.Helper()
	base, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatalf("failed to parse upstream URL: %v", err)
	}
	return httptest.NewServer(New(base, logsDir, Options{Insecure: insecure}))
}

// captureDirs returns the immediate subdirectories of logsDir, which is
// where each capture is written.
func captureDirs(t *testing.T, logsDir string) []string {
	t.Helper()
	entries, err := os.ReadDir(logsDir)
	if err != nil {
		t.Fatalf("failed to read logs dir: %v", err)
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, filepath.Join(logsDir, e.Name()))
		}
	}
	return dirs
}

func TestProxy_ForwardsMethodPathHeadersAndBody(t *testing.T) {
	var (
		gotMethod string
		gotPath   string
		gotBody   []byte
		gotHeader http.Header
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotHeader = r.Header.Clone()
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("X-Upstream", "yes")
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	proxySrv := newTestProxy(t, upstream)
	defer proxySrv.Close()

	req, err := http.NewRequest(http.MethodPost, proxySrv.URL+"/v1/messages?foo=bar", strings.NewReader(`{"hello":"world"}`))
	if err != nil {
		t.Fatalf("failed to build request: %v", err)
	}
	req.Header.Set("X-Api-Key", "secret")
	req.Header.Set("Content-Type", "application/json")
	// Hop-by-hop headers that must not reach upstream.
	req.Header.Set("Connection", "keep-alive")
	req.Header.Set("Keep-Alive", "timeout=5")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request through proxy failed: %v", err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)

	if gotMethod != http.MethodPost {
		t.Errorf("upstream got method %q, want POST", gotMethod)
	}
	if gotPath != "/v1/messages" {
		t.Errorf("upstream got path %q, want /v1/messages", gotPath)
	}
	if string(gotBody) != `{"hello":"world"}` {
		t.Errorf("upstream got body %q, want the original JSON body", string(gotBody))
	}
	if gotHeader.Get("X-Api-Key") != "secret" {
		t.Errorf("upstream did not receive X-Api-Key header intact")
	}
	if gotHeader.Get("Connection") != "" {
		t.Errorf("hop-by-hop header Connection was forwarded to upstream: %q", gotHeader.Get("Connection"))
	}
	if gotHeader.Get("Keep-Alive") != "" {
		t.Errorf("hop-by-hop header Keep-Alive was forwarded to upstream: %q", gotHeader.Get("Keep-Alive"))
	}

	if resp.StatusCode != http.StatusCreated {
		t.Errorf("caller got status %d, want 201", resp.StatusCode)
	}
	if resp.Header.Get("X-Upstream") != "yes" {
		t.Errorf("caller did not receive upstream's X-Upstream header")
	}
	if string(respBody) != `{"ok":true}` {
		t.Errorf("caller got body %q, want upstream's body", string(respBody))
	}
}

func TestProxy_ForcesIdentityAcceptEncoding(t *testing.T) {
	var gotAcceptEncoding string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAcceptEncoding = r.Header.Get("Accept-Encoding")
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	proxySrv := newTestProxy(t, upstream)
	defer proxySrv.Close()

	req, _ := http.NewRequest(http.MethodGet, proxySrv.URL+"/x", nil)
	req.Header.Set("Accept-Encoding", "gzip, br")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request through proxy failed: %v", err)
	}
	resp.Body.Close()

	if gotAcceptEncoding != "identity" {
		t.Errorf("upstream got Accept-Encoding %q, want identity", gotAcceptEncoding)
	}
}

func TestProxy_StreamsResponseAsItArrives(t *testing.T) {
	secondChunkDelay := 200 * time.Millisecond
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher := w.(http.Flusher)
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("first-chunk\n"))
		flusher.Flush()
		time.Sleep(secondChunkDelay)
		w.Write([]byte("second-chunk\n"))
	}))
	defer upstream.Close()

	proxySrv := newTestProxy(t, upstream)
	defer proxySrv.Close()

	resp, err := http.Get(proxySrv.URL + "/stream")
	if err != nil {
		t.Fatalf("request through proxy failed: %v", err)
	}
	defer resp.Body.Close()

	start := time.Now()
	buf := make([]byte, len("first-chunk\n"))
	n, err := io.ReadFull(resp.Body, buf)
	if err != nil {
		t.Fatalf("failed to read first chunk: %v", err)
	}
	firstChunkElapsed := time.Since(start)

	if string(buf[:n]) != "first-chunk\n" {
		t.Errorf("first chunk = %q, want %q", string(buf[:n]), "first-chunk\n")
	}
	if firstChunkElapsed >= secondChunkDelay {
		t.Errorf("first chunk arrived after %v, expected it before the upstream's %v delay (response was buffered, not streamed)", firstChunkElapsed, secondChunkDelay)
	}

	rest, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("failed to read rest of body: %v", err)
	}
	if string(rest) != "second-chunk\n" {
		t.Errorf("second chunk = %q, want %q", string(rest), "second-chunk\n")
	}
}

func TestProxy_RejectsWebSocketUpgrade(t *testing.T) {
	var upstreamCalled bool
	var mu sync.Mutex
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		upstreamCalled = true
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	proxySrv := newTestProxy(t, upstream)
	defer proxySrv.Close()

	req, _ := http.NewRequest(http.MethodGet, proxySrv.URL+"/ws", nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request through proxy failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusUpgradeRequired {
		t.Errorf("status = %d, want %d (426 Upgrade Required)", resp.StatusCode, http.StatusUpgradeRequired)
	}
	mu.Lock()
	defer mu.Unlock()
	if upstreamCalled {
		t.Errorf("websocket upgrade attempt was forwarded to upstream, want it rejected before forwarding")
	}
}

func TestProxy_CapturesRawRequestAndResponseForModelTurn(t *testing.T) {
	const reqBody = `{"model":"claude-x","messages":[{"role":"user","content":"hi"}]}`
	const respBody = "event: message_start\ndata: {\"type\":\"message_start\"}\n\ndata: {\"type\":\"done\"}\n\n"

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(respBody))
	}))
	defer upstream.Close()

	logsDir := t.TempDir()
	proxySrv := newTestProxyWithLogsDir(t, upstream, logsDir)
	defer proxySrv.Close()

	resp, err := http.Post(proxySrv.URL+"/v1/messages", "application/json", strings.NewReader(reqBody))
	if err != nil {
		t.Fatalf("request through proxy failed: %v", err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(got) != respBody {
		t.Fatalf("caller got body %q, want %q", got, respBody)
	}

	dirs := captureDirs(t, logsDir)
	if len(dirs) != 1 {
		t.Fatalf("got %d capture directories, want 1: %v", len(dirs), dirs)
	}

	gotReq, err := os.ReadFile(filepath.Join(dirs[0], "request.json"))
	if err != nil {
		t.Fatalf("failed to read request.json: %v", err)
	}
	if string(gotReq) != reqBody {
		t.Errorf("request.json = %q, want %q", gotReq, reqBody)
	}

	gotResp, err := os.ReadFile(filepath.Join(dirs[0], "response.raw"))
	if err != nil {
		t.Fatalf("failed to read response.raw: %v", err)
	}
	if string(gotResp) != respBody {
		t.Errorf("response.raw = %q, want %q", gotResp, respBody)
	}
}

func TestProxy_SkipsCaptureForTokenCountingRequest(t *testing.T) {
	var upstreamHit bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHit = true
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"input_tokens":3}`))
	}))
	defer upstream.Close()

	logsDir := t.TempDir()
	proxySrv := newTestProxyWithLogsDir(t, upstream, logsDir)
	defer proxySrv.Close()

	resp, err := http.Post(proxySrv.URL+"/v1/messages/count_tokens", "application/json", strings.NewReader(`{"model":"claude-x"}`))
	if err != nil {
		t.Fatalf("request through proxy failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	if !upstreamHit {
		t.Errorf("token-counting request was not forwarded to upstream")
	}
	if string(body) != `{"input_tokens":3}` {
		t.Errorf("caller got body %q, want the forwarded upstream response", body)
	}

	if dirs := captureDirs(t, logsDir); len(dirs) != 0 {
		t.Errorf("token-counting request produced capture directories, want none: %v", dirs)
	}
}

// TestProxy_RedactsSecretHeadersFromRawFiles guards against the raw capture
// files ever growing a header dump that isn't redacted: it asserts the raw
// files' contents are exactly the request/response bodies with nothing else
// appended — so a secret header value can never appear in them, redacted or
// not. (formatted.json does include a redacted headers section, checked by
// TestProxy_WritesFormattedJSONWithRedactedHeaders below.)
func TestProxy_RedactsSecretHeadersFromRawFiles(t *testing.T) {
	const secretKey = "sk-super-secret-test-value"
	const reqBody = `{"model":"claude-x"}`
	const respBody = `{"role":"assistant"}`

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(respBody))
	}))
	defer upstream.Close()

	logsDir := t.TempDir()
	proxySrv := newTestProxyWithLogsDir(t, upstream, logsDir)
	defer proxySrv.Close()

	req, _ := http.NewRequest(http.MethodPost, proxySrv.URL+"/v1/messages", strings.NewReader(reqBody))
	req.Header.Set("Authorization", "Bearer "+secretKey)
	req.Header.Set("X-Api-Key", secretKey)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request through proxy failed: %v", err)
	}
	io.ReadAll(resp.Body)
	resp.Body.Close()

	dirs := captureDirs(t, logsDir)
	if len(dirs) != 1 {
		t.Fatalf("got %d capture directories, want 1: %v", len(dirs), dirs)
	}

	gotReq, err := os.ReadFile(filepath.Join(dirs[0], "request.json"))
	if err != nil {
		t.Fatalf("failed to read request.json: %v", err)
	}
	if string(gotReq) != reqBody {
		t.Errorf("request.json = %q, want exactly the request body %q (no headers appended)", gotReq, reqBody)
	}

	gotResp, err := os.ReadFile(filepath.Join(dirs[0], "response.raw"))
	if err != nil {
		t.Fatalf("failed to read response.raw: %v", err)
	}
	if string(gotResp) != respBody {
		t.Errorf("response.raw = %q, want exactly the response body %q (no headers appended)", gotResp, respBody)
	}

	if strings.Contains(string(gotReq), secretKey) || strings.Contains(string(gotResp), secretKey) {
		t.Errorf("captured files contain the unredacted secret header value")
	}
}

// TestProxy_WritesFormattedJSONWithRedactedHeaders checks the structured
// document is written as part of the same capture, and that its headers
// section redacts secrets rather than omitting headers entirely.
func TestProxy_WritesFormattedJSONWithRedactedHeaders(t *testing.T) {
	const secretKey = "sk-super-secret-test-value"
	const reqBody = `{"model":"claude-x","messages":[{"role":"user","content":"hi"}]}`
	const respBody = `{"role":"assistant","content":[{"type":"text","text":"hello"}],"stop_reason":"end_turn"}`

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(respBody))
	}))
	defer upstream.Close()

	logsDir := t.TempDir()
	proxySrv := newTestProxyWithLogsDir(t, upstream, logsDir)
	defer proxySrv.Close()

	req, _ := http.NewRequest(http.MethodPost, proxySrv.URL+"/v1/messages", strings.NewReader(reqBody))
	req.Header.Set("Authorization", "Bearer "+secretKey)
	req.Header.Set("X-Api-Key", secretKey)
	// Sent in lower case to cover case-insensitive matching.
	req.Header["x-amz-security-token"] = []string{secretKey}
	req.Header.Set("X-Amz-Date", "20260101T000000Z")
	req.Header.Set("X-Amz-Content-Sha256", "abc123")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request through proxy failed: %v", err)
	}
	io.ReadAll(resp.Body)
	resp.Body.Close()

	dirs := captureDirs(t, logsDir)
	if len(dirs) != 1 {
		t.Fatalf("got %d capture directories, want 1: %v", len(dirs), dirs)
	}

	data, err := os.ReadFile(filepath.Join(dirs[0], "formatted.json"))
	if err != nil {
		t.Fatalf("failed to read formatted.json: %v", err)
	}
	if strings.Contains(string(data), secretKey) {
		t.Errorf("formatted.json contains the unredacted secret header value")
	}

	var doc FormattedCapture
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("formatted.json did not parse: %v", err)
	}
	if doc.Headers["Authorization"] != "[REDACTED]" {
		t.Errorf("Headers[Authorization] = %q, want [REDACTED]", doc.Headers["Authorization"])
	}
	if doc.Headers["X-Api-Key"] != "[REDACTED]" {
		t.Errorf("Headers[X-Api-Key] = %q, want [REDACTED]", doc.Headers["X-Api-Key"])
	}
	if doc.Headers["X-Amz-Security-Token"] != "[REDACTED]" {
		t.Errorf("Headers[X-Amz-Security-Token] = %q, want [REDACTED]", doc.Headers["X-Amz-Security-Token"])
	}
	if doc.Headers["X-Amz-Date"] != "20260101T000000Z" {
		t.Errorf("Headers[X-Amz-Date] = %q, want it left visible", doc.Headers["X-Amz-Date"])
	}
	if doc.Headers["X-Amz-Content-Sha256"] != "abc123" {
		t.Errorf("Headers[X-Amz-Content-Sha256] = %q, want it left visible", doc.Headers["X-Amz-Content-Sha256"])
	}
	if doc.Meta.Model != "claude-x" {
		t.Errorf("Meta.Model = %q, want claude-x", doc.Meta.Model)
	}
	if doc.Response == nil || doc.Response.StopReason != "end_turn" {
		t.Errorf("Response.StopReason not carried through: %+v", doc.Response)
	}
}

// captureStderr redirects os.Stderr for the duration of fn and returns
// everything written to it.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	orig := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("failed to create pipe: %v", err)
	}
	os.Stderr = w

	fn()

	w.Close()
	os.Stderr = orig

	var buf bytes.Buffer
	io.Copy(&buf, r)
	return buf.String()
}

// TestProxy_BurstGuardSuppressesCaptureAfterThreshold sends a burst of
// identical failing requests through the proxy against a fake upstream and
// asserts: exactly one warning is emitted, capture-writing is suppressed for
// the repeats beyond the threshold, and every request is still forwarded and
// its response streamed back correctly.
func TestProxy_BurstGuardSuppressesCaptureAfterThreshold(t *testing.T) {
	const burstSize = 25
	var upstreamHits int
	var mu sync.Mutex

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		upstreamHits++
		mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"error":"boom"}`))
	}))
	defer upstream.Close()

	logsDir := t.TempDir()
	proxySrv := newTestProxyWithLogsDir(t, upstream, logsDir)
	defer proxySrv.Close()

	stderr := captureStderr(t, func() {
		for i := 0; i < burstSize; i++ {
			resp, err := http.Post(proxySrv.URL+"/v1/messages", "application/json", strings.NewReader(`{"model":"claude-x"}`))
			if err != nil {
				t.Fatalf("request %d through proxy failed: %v", i, err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if string(body) != `{"error":"boom"}` {
				t.Fatalf("request %d: caller got body %q, want the forwarded upstream error body", i, body)
			}
			if resp.StatusCode != http.StatusInternalServerError {
				t.Fatalf("request %d: caller got status %d, want 500", i, resp.StatusCode)
			}
		}
	})

	mu.Lock()
	gotHits := upstreamHits
	mu.Unlock()
	if gotHits != burstSize {
		t.Errorf("upstream received %d requests, want all %d forwarded", gotHits, burstSize)
	}

	if dirs := captureDirs(t, logsDir); len(dirs) != burstThreshold {
		t.Errorf("got %d capture directories, want exactly %d (repeats beyond the threshold suppressed)", len(dirs), burstThreshold)
	}

	warnCount := strings.Count(stderr, "burst detected")
	if warnCount != 1 {
		t.Errorf("got %d burst-detected warnings in stderr, want exactly 1:\n%s", warnCount, stderr)
	}
}

// newSelfSignedUpstream starts an HTTPS upstream whose certificate no system
// trust store knows about, standing in for an internal gateway or a
// TLS-intercepting proxy.
func newSelfSignedUpstream(respBody string) *httptest.Server {
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(respBody))
	}))
}

func TestProxy_RejectsUntrustedUpstreamCertificateByDefault(t *testing.T) {
	upstream := newSelfSignedUpstream(`{"ok":true}`)
	defer upstream.Close()

	proxySrv := newTestProxyWithOptions(t, upstream, t.TempDir(), false)
	defer proxySrv.Close()

	var status int
	stderr := captureStderr(t, func() {
		resp, err := http.Post(proxySrv.URL+"/v1/messages", "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatalf("request through proxy failed: %v", err)
		}
		resp.Body.Close()
		status = resp.StatusCode
	})

	if status != http.StatusBadGateway {
		t.Errorf("status = %d, want %d", status, http.StatusBadGateway)
	}
	if !strings.Contains(stderr, "--insecure") {
		t.Errorf("stderr = %q, want a hint mentioning --insecure", stderr)
	}
}

func TestProxy_InsecureForwardsToUntrustedUpstreamCertificate(t *testing.T) {
	const respBody = `{"ok":true}`
	upstream := newSelfSignedUpstream(respBody)
	defer upstream.Close()

	logsDir := t.TempDir()
	proxySrv := newTestProxyWithOptions(t, upstream, logsDir, true)
	defer proxySrv.Close()

	resp, err := http.Post(proxySrv.URL+"/v1/messages", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("request through proxy failed: %v", err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if string(got) != respBody {
		t.Errorf("caller got body %q, want %q", got, respBody)
	}
	if dirs := captureDirs(t, logsDir); len(dirs) != 1 {
		t.Errorf("got %d capture directories, want 1: %v", len(dirs), dirs)
	}
}

func TestProxy_UnreachableUpstreamGets502WithoutInsecureHint(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	proxySrv := newTestProxy(t, upstream)
	defer proxySrv.Close()
	upstream.Close() // nothing listens there any more: connection refused

	var status int
	stderr := captureStderr(t, func() {
		resp, err := http.Post(proxySrv.URL+"/v1/messages", "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatalf("request through proxy failed: %v", err)
		}
		resp.Body.Close()
		status = resp.StatusCode
	})

	if status != http.StatusBadGateway {
		t.Errorf("status = %d, want %d", status, http.StatusBadGateway)
	}
	if !strings.Contains(stderr, "proxy error") {
		t.Errorf("stderr = %q, want the proxy error logged", stderr)
	}
	if strings.Contains(stderr, "--insecure") {
		t.Errorf("stderr = %q, want no --insecure hint for a non-certificate error", stderr)
	}
}
