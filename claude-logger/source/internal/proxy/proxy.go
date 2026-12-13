// Package proxy forwards Claude Code's traffic to an upstream Anthropic-
// compatible API, streaming the response back untouched, and captures a raw
// record of every real model-turn request to disk.
package proxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"request-logger-go/internal/capture"
)

// countTokensPath matches Anthropic's token-counting endpoint
// (`count_tokens`) and Claude Code on Vertex AI's equivalent
// (`countTokens`) — housekeeping calls that carry no model turn.
var countTokensPath = regexp.MustCompile(`(?i)count[_-]?tokens`)

// Options adjusts how the handler built by New forwards requests.
type Options struct {
	// Insecure skips verification of the upstream's TLS certificate.
	Insecure bool
	// PreserveHost forwards the caller's Host and Accept-Encoding headers
	// unchanged, over HTTP/1.1 and without adding X-Forwarded-For, as needed
	// by requests whose signature covers them (Amazon Bedrock's SigV4). The
	// connection is still made to the base URL's host.
	PreserveHost bool
}

// New returns an http.Handler that forwards every request to base
// byte-for-byte (method, path, and headers intact, hop-by-hop headers
// stripped) and streams the upstream response back to the caller as it
// arrives. Every real model-turn request also gets a raw capture
// (request.json, response.raw, plus response.decoded for a binary
// event-stream or gzipped response) written under logsDir; housekeeping calls
// (token-counting) are forwarded but never captured.
func New(base *url.URL, logsDir string, opts Options) http.Handler {
	rp := httputil.NewSingleHostReverseProxy(base)
	transport := newTransport(opts.Insecure)
	if opts.PreserveHost {
		// Left to itself the transport asks for gzip when the caller didn't,
		// and then hands back a body that differs from what upstream sent.
		transport.DisableCompression = true
		forceHTTP1(transport)
	}
	rp.Transport = transport
	rp.ErrorHandler = proxyErrorHandler
	guard := newBurstGuard()

	director := rp.Director
	rp.Director = func(req *http.Request) {
		director(req)
		if opts.PreserveHost {
			return
		}
		req.Host = base.Host
		// Ask upstream not to compress so the body reaching the caller
		// (and the capture written from it) is readable as-is.
		req.Header.Set("Accept-Encoding", "identity")
	}
	rp.ModifyResponse = captureResponse

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isWebSocketUpgrade(r) {
			http.Error(w, "websocket upgrades are not supported", http.StatusUpgradeRequired)
			return
		}

		if shouldCapture(r.Method, r.URL.Path) {
			r = withCaptureRequest(r, logsDir, guard)
		}

		if opts.PreserveHost {
			// ReverseProxy appends the caller's address to X-Forwarded-For;
			// with no address to read, it leaves the header as sent.
			r = r.WithContext(r.Context()) // a copy, safe to modify
			r.RemoteAddr = ""
		}

		rp.ServeHTTP(w, r)
	})
}

// newTransport returns a copy of http.DefaultTransport (keeping its proxy
// environment handling, HTTP/2 and timeouts), with upstream certificate
// verification disabled when insecure is set.
func newTransport(insecure bool) *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	if insecure {
		if t.TLSClientConfig == nil {
			t.TLSClientConfig = &tls.Config{}
		}
		t.TLSClientConfig.InsecureSkipVerify = true
	}
	return t
}

// forceHTTP1 stops t negotiating HTTP/2, which would carry the preserved Host
// as the :authority pseudo-header instead of a Host header.
func forceHTTP1(t *http.Transport) {
	t.Protocols = new(http.Protocols)
	t.Protocols.SetHTTP1(true)
	// The clone may already offer h2 in the TLS handshake.
	if t.TLSClientConfig != nil {
		t.TLSClientConfig.NextProtos = nil
	}
}

// proxyErrorHandler mirrors httputil.ReverseProxy's default (log the error,
// answer 502), adding a hint when the upstream's certificate was rejected.
func proxyErrorHandler(w http.ResponseWriter, r *http.Request, err error) {
	fmt.Fprintf(os.Stderr, "request-logger-go: proxy error: %v\n", err)
	if isCertificateError(err) {
		fmt.Fprintln(os.Stderr, "request-logger-go: upstream certificate not trusted; use --insecure to skip verification")
	}
	w.WriteHeader(http.StatusBadGateway)
}

// isCertificateError reports whether err is a TLS certificate verification
// failure (unknown authority, expired certificate, hostname mismatch...).
func isCertificateError(err error) bool {
	var verifyErr *tls.CertificateVerificationError
	return errors.As(err, &verifyErr)
}

// shouldCapture reports whether a request is a real model turn worth
// writing to disk, as opposed to a housekeeping call (anything that isn't a
// POST, or a token-counting call) that is forwarded but never captured.
func shouldCapture(method, path string) bool {
	if !strings.EqualFold(method, http.MethodPost) {
		return false
	}
	return !countTokensPath.MatchString(path)
}

type captureStateKey struct{}

// requestInfo identifies the incoming request a capture belongs to. It
// travels as one unit end-to-end (captureState -> buildFormatted) so a call
// site can't transpose method and path independently.
type requestInfo struct {
	headers http.Header
	method  string
	path    string
	// escapedPath is path as sent on the wire, where an encoded "/" is
	// still distinguishable from a segment separator.
	escapedPath string
	timestamp   time.Time
}

// captureState carries what captureResponse needs to finish a capture that
// was started before the request was forwarded, through the request's
// context (httputil.ReverseProxy gives ModifyResponse the request it
// carried upstream, not any extra state of our own).
type captureState struct {
	dir     string
	reqBody []byte
	request requestInfo
	guard   *burstGuard
}

// withCaptureRequest reads the request body fully (so it can be captured
// byte-for-byte) and replaces it with an equivalent, re-readable body so
// forwarding is unaffected.
func withCaptureRequest(r *http.Request, logsDir string, guard *burstGuard) *http.Request {
	body, err := io.ReadAll(r.Body)
	r.Body.Close()
	if err != nil {
		fmt.Fprintf(os.Stderr, "request-logger-go: failed to read request body for capture: %v\n", err)
		return r
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))

	now := time.Now()
	state := captureState{
		dir:     nextCaptureDir(logsDir, now),
		reqBody: body,
		request: requestInfo{
			headers:     r.Header.Clone(),
			method:      r.Method,
			path:        r.URL.Path,
			escapedPath: r.URL.EscapedPath(),
			timestamp:   now,
		},
		guard: guard,
	}
	ctx := context.WithValue(r.Context(), captureStateKey{}, state)
	return r.WithContext(ctx)
}

// captureResponse writes the raw request body and tees the raw response
// body to disk as it streams back to the caller, for requests that started
// a capture. It never fails the response: a write error is logged and the
// response continues untouched.
func captureResponse(resp *http.Response) error {
	state, ok := resp.Request.Context().Value(captureStateKey{}).(captureState)
	if !ok {
		return nil
	}

	if state.guard.shouldSuppress(state.request, resp.StatusCode) {
		return nil
	}

	if err := os.MkdirAll(state.dir, 0o755); err != nil {
		logCaptureError(state.dir, err)
		return nil
	}
	if err := os.WriteFile(filepath.Join(state.dir, capture.RequestFile), state.reqBody, 0o644); err != nil {
		logCaptureError(state.dir, err)
		return nil
	}

	f, err := os.Create(filepath.Join(state.dir, capture.RawResponseFile))
	if err != nil {
		logCaptureError(state.dir, err)
		return nil
	}

	var respBuf bytes.Buffer
	resp.Body = &teeReadCloser{
		r:    io.TeeReader(resp.Body, io.MultiWriter(f, &respBuf)),
		body: resp.Body,
		file: f,
		onClose: func() {
			body, wasGzipped := gunzip(resp.Header.Get("Content-Encoding"), respBuf.Bytes())
			writeReadableResponse(state.dir, body, wasGzipped)
			doc := buildFormatted(state.reqBody, body, state.request, resp.StatusCode)
			writeFormatted(state.dir, doc)
		},
	}
	return nil
}

// writeReadableResponse writes the readable sibling of a response.raw that
// can't be read as it is: the events of a binary event-stream as text, or
// else the decompressed form of a gzipped body. Other responses get no
// sibling. A failure here is logged but never fails the response.
func writeReadableResponse(dir string, body []byte, wasGzipped bool) {
	var readable []byte
	switch {
	case hasValidPrelude(body):
		readable = readableEventStream(body)
	case wasGzipped:
		readable = body
	}
	if len(readable) == 0 {
		return
	}
	if err := os.WriteFile(filepath.Join(dir, capture.ReadableResponseFile), readable, 0o644); err != nil {
		logCaptureError(dir, err)
	}
}

// gunzip returns a captured response body with its gzip encoding removed, and
// whether there was any to remove. A truncated stream yields whatever could
// be decompressed; a body that isn't gzip at all is returned unchanged.
func gunzip(encoding string, body []byte) ([]byte, bool) {
	if !strings.EqualFold(encoding, "gzip") {
		return body, false
	}
	zr, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return body, false
	}
	plain, err := io.ReadAll(zr)
	if err != nil && len(plain) == 0 {
		return body, false
	}
	return plain, true
}

// writeFormatted marshals and writes the structured formatted.json document
// for a capture. A failure here is logged but never fails the response.
func writeFormatted(dir string, doc *FormattedCapture) {
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		logCaptureError(dir, err)
		return
	}
	if err := os.WriteFile(filepath.Join(dir, capture.FormattedFile), data, 0o644); err != nil {
		logCaptureError(dir, err)
	}
}

func logCaptureError(dir string, err error) {
	fmt.Fprintf(os.Stderr, "request-logger-go: failed to write capture in %s: %v\n", dir, err)
}

// teeReadCloser streams the response body to the caller (via Read) while
// mirroring every byte read into the capture file, and closes both the
// upstream body and the file together. onClose runs once the response has
// been fully read and both are closed, so it can build formatted.json from
// the complete response.
type teeReadCloser struct {
	r       io.Reader
	body    io.Closer
	file    *os.File
	onClose func()
}

func (t *teeReadCloser) Read(p []byte) (int, error) { return t.r.Read(p) }

func (t *teeReadCloser) Close() error {
	bodyErr := t.body.Close()
	fileErr := t.file.Close()
	if t.onClose != nil {
		t.onClose()
	}
	if bodyErr != nil {
		return bodyErr
	}
	return fileErr
}

// captureSeq disambiguates captures started within the same nanosecond.
var captureSeq uint64

// nextCaptureDir returns a fresh, sortable, collision-free directory path
// for a single capture.
func nextCaptureDir(logsDir string, now time.Time) string {
	seq := atomic.AddUint64(&captureSeq, 1)
	stamp := strings.ReplaceAll(now.UTC().Format("20060102T150405.000000000"), ".", "-")
	return filepath.Join(logsDir, fmt.Sprintf("%s-%06d", stamp, seq))
}

func isWebSocketUpgrade(r *http.Request) bool {
	return headerContainsToken(r.Header, "Connection", "upgrade") &&
		headerContainsToken(r.Header, "Upgrade", "websocket")
}

func headerContainsToken(h http.Header, name, token string) bool {
	for _, v := range h.Values(name) {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}
