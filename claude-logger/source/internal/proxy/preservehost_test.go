package proxy

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newPreserveHostProxy(t *testing.T, upstream *httptest.Server, logsDir string, insecure bool) *httptest.Server {
	t.Helper()
	base, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatalf("failed to parse upstream URL: %v", err)
	}
	return httptest.NewServer(New(base, logsDir, Options{Insecure: insecure, PreserveHost: true}))
}

func preserving(t *testing.T, upstream *httptest.Server) *httptest.Server {
	t.Helper()
	return newPreserveHostProxy(t, upstream, t.TempDir(), false)
}

// forwardedRequest sends a request with the given Host and headers through a
// proxy built by newProxy and returns it as the fake upstream saw it.
func forwardedRequest(t *testing.T, newProxy func(*testing.T, *httptest.Server) *httptest.Server, host string, header http.Header) *http.Request {
	t.Helper()
	var got *http.Request
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Clone(r.Context())
	}))
	defer upstream.Close()
	proxySrv := newProxy(t, upstream)
	defer proxySrv.Close()

	req, err := http.NewRequest(http.MethodPost, proxySrv.URL+"/model/m/invoke", nil)
	if err != nil {
		t.Fatalf("failed to build request: %v", err)
	}
	req.Host = host
	for k, v := range header {
		req.Header[k] = v
	}
	// A client that adds no Accept-Encoding of its own, so the test controls it.
	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("request through proxy failed: %v", err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if got == nil {
		t.Fatal("upstream was never called")
	}
	return got
}

func TestProxy_PreserveHostForwardsCallersHost(t *testing.T) {
	got := forwardedRequest(t, preserving, "localhost", nil)
	if got.Host != "localhost" {
		t.Errorf("upstream got Host %q, want the caller's localhost", got.Host)
	}
}

func TestProxy_PreserveHostLeavesSignedHeadersUnmodified(t *testing.T) {
	sent := http.Header{
		"Accept-Encoding":      {"gzip, br"},
		"Authorization":        {"AWS4-HMAC-SHA256 Credential=AKID/20260101/eu-west-1/bedrock/aws4_request, SignedHeaders=host;x-amz-date, Signature=abc123"},
		"X-Amz-Date":           {"20260101T000000Z"},
		"X-Amz-Security-Token": {"session-token"},
		"X-Amz-Content-Sha256": {"deadbeef"},
	}
	got := forwardedRequest(t, preserving, "localhost", sent)
	for name := range sent {
		if got.Header.Get(name) != sent.Get(name) {
			t.Errorf("upstream got %s %q, want %q", name, got.Header.Get(name), sent.Get(name))
		}
	}
}

func TestProxy_PreserveHostAddsNoAcceptEncodingOfItsOwn(t *testing.T) {
	got := forwardedRequest(t, preserving, "localhost", nil)
	if v, ok := got.Header["Accept-Encoding"]; ok {
		t.Errorf("upstream got Accept-Encoding %q, want none (the caller sent none)", v)
	}
}

func TestProxy_GzipResponseReachesCallerAsReceivedAndIsDecodedForCapture(t *testing.T) {
	var compressed bytes.Buffer
	zw := gzip.NewWriter(&compressed)
	zw.Write([]byte(`{"role":"assistant","content":[{"type":"text","text":"hello"}],"stop_reason":"end_turn"}`))
	zw.Close()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		w.Write(compressed.Bytes())
	}))
	defer upstream.Close()

	logsDir := t.TempDir()
	proxySrv := newPreserveHostProxy(t, upstream, logsDir, false)
	defer proxySrv.Close()

	req, _ := http.NewRequest(http.MethodPost, proxySrv.URL+"/model/m/invoke", strings.NewReader(`{"messages":[]}`))
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request through proxy failed: %v", err)
	}
	received, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	proxySrv.Close() // waits for the capture to be written

	if !bytes.Equal(received, compressed.Bytes()) {
		t.Errorf("caller got %q, want the gzip bytes as upstream sent them", received)
	}
	if got := resp.Header.Get("Content-Encoding"); got != "gzip" {
		t.Errorf("caller got Content-Encoding %q, want gzip", got)
	}

	dirs := captureDirs(t, logsDir)
	if len(dirs) != 1 {
		t.Fatalf("got %d capture directories, want 1: %v", len(dirs), dirs)
	}
	raw, err := os.ReadFile(filepath.Join(dirs[0], "response.raw"))
	if err != nil {
		t.Fatalf("failed to read response.raw: %v", err)
	}
	if !bytes.Equal(raw, compressed.Bytes()) {
		t.Errorf("response.raw = %q, want the gzip bytes as received", raw)
	}
	readable, err := os.ReadFile(filepath.Join(dirs[0], "response.decoded"))
	if err != nil {
		t.Fatalf("failed to read response.decoded: %v", err)
	}
	if want := `{"role":"assistant","content":[{"type":"text","text":"hello"}],"stop_reason":"end_turn"}`; string(readable) != want {
		t.Errorf("response.decoded = %q, want the decompressed body %q", readable, want)
	}
	data, err := os.ReadFile(filepath.Join(dirs[0], "formatted.json"))
	if err != nil {
		t.Fatalf("failed to read formatted.json: %v", err)
	}
	var doc FormattedCapture
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("formatted.json did not parse: %v", err)
	}
	if doc.Response == nil || doc.Response.StopReason != "end_turn" ||
		len(doc.Response.Content) != 1 || doc.Response.Content[0].Text != "hello" {
		t.Errorf("formatted response = %+v (fallback %+v), want the decoded hello message", doc.Response, doc.RawFallback)
	}
}

func TestProxy_PreserveHostWorksWithInsecure(t *testing.T) {
	var gotHost string
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		w.Write([]byte("over tls"))
	}))
	defer upstream.Close()

	proxySrv := newPreserveHostProxy(t, upstream, t.TempDir(), true)
	defer proxySrv.Close()

	req, _ := http.NewRequest(http.MethodGet, proxySrv.URL+"/x", nil)
	req.Host = "localhost"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request through proxy failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	if string(body) != "over tls" {
		t.Errorf("caller got status %d body %q, want the upstream response", resp.StatusCode, body)
	}
	if gotHost != "localhost" {
		t.Errorf("upstream got Host %q, want the caller's localhost", gotHost)
	}
}

func TestProxy_RewritesHostToUpstreamByDefault(t *testing.T) {
	var upstreamHost string
	got := forwardedRequest(t, func(t *testing.T, upstream *httptest.Server) *httptest.Server {
		upstreamHost = upstream.Listener.Addr().String()
		return newTestProxy(t, upstream)
	}, "localhost", nil)
	if got.Host != upstreamHost {
		t.Errorf("upstream got Host %q, want its own host %q", got.Host, upstreamHost)
	}
}

func TestProxy_PreserveHostAddsNoForwardedFor(t *testing.T) {
	got := forwardedRequest(t, preserving, "localhost", nil)
	if v, ok := got.Header["X-Forwarded-For"]; ok {
		t.Errorf("upstream got X-Forwarded-For %q, want none", v)
	}
}

func TestProxy_PreserveHostLeavesCallersForwardedForAsSent(t *testing.T) {
	got := forwardedRequest(t, preserving, "localhost", http.Header{"X-Forwarded-For": {"10.0.0.1"}})
	if v := got.Header.Get("X-Forwarded-For"); v != "10.0.0.1" {
		t.Errorf("upstream got X-Forwarded-For %q, want the caller's 10.0.0.1 unchanged", v)
	}
}

// Over HTTP/2 the caller's Host would travel as :authority, which is not what
// the forwarder proven against Bedrock sent.
func TestProxy_PreserveHostSpeaksHTTP1ToAnHTTP2Upstream(t *testing.T) {
	var gotProto, gotHost string
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotProto, gotHost = r.Proto, r.Host
	}))
	upstream.EnableHTTP2 = true
	upstream.StartTLS()
	defer upstream.Close()

	proxySrv := newPreserveHostProxy(t, upstream, t.TempDir(), true)
	defer proxySrv.Close()

	req, _ := http.NewRequest(http.MethodGet, proxySrv.URL+"/x", nil)
	req.Host = "localhost"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request through proxy failed: %v", err)
	}
	resp.Body.Close()

	if gotProto != "HTTP/1.1" || gotHost != "localhost" {
		t.Errorf("upstream got %q with Host %q (status %d), want HTTP/1.1 with Host localhost", gotProto, gotHost, resp.StatusCode)
	}
}
