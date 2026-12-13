package app

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"request-logger-go/internal/cli"
)

func TestStart_BothPortsListening(t *testing.T) {
	cfg := &cli.Config{
		ProxyPort:  0, // let the OS pick a free port
		UIPort:     0,
		BaseURL:    "https://api.anthropic.com",
		LogsDir:    t.TempDir(),
		ArchiveDir: t.TempDir(),
	}

	srv, err := Start(cfg)
	if err != nil {
		t.Fatalf("Start returned error: %v", err)
	}
	t.Cleanup(func() { srv.Close() })

	for name, addr := range map[string]net.Addr{
		"proxy": srv.ProxyAddr(),
		"ui":    srv.UIAddr(),
	} {
		conn, err := net.DialTimeout("tcp", addr.String(), time.Second)
		if err != nil {
			t.Fatalf("%s server not listening on %s: %v", name, addr, err)
		}
		conn.Close()
	}
}

func TestStart_ListensOnLoopbackOnly(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer upstream.Close()

	srv, err := Start(&cli.Config{
		BaseURL:    upstream.URL,
		LogsDir:    t.TempDir(),
		ArchiveDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Start returned error: %v", err)
	}
	t.Cleanup(func() { srv.Close() })

	for name, addr := range map[string]net.Addr{
		"proxy": srv.ProxyAddr(),
		"ui":    srv.UIAddr(),
	} {
		if ip := addr.(*net.TCPAddr).IP; !ip.IsLoopback() {
			t.Errorf("%s listens on %s, want a loopback address", name, addr)
		}
		resp, err := http.Get("http://" + addr.String() + "/")
		if err != nil {
			t.Fatalf("request to %s over loopback failed: %v", name, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s status = %d, want 200", name, resp.StatusCode)
		}
	}
}

// localhost resolves to ::1 first on many systems, so both loopback
// addresses must answer.
func TestStart_AnswersOnIPv6Loopback(t *testing.T) {
	skipWithoutIPv6(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer upstream.Close()

	srv, err := Start(&cli.Config{
		BaseURL:    upstream.URL,
		LogsDir:    t.TempDir(),
		ArchiveDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Start returned error: %v", err)
	}
	t.Cleanup(func() { srv.Close() })

	for name, addr := range map[string]net.Addr{
		"proxy": srv.ProxyAddr(),
		"ui":    srv.UIAddr(),
	} {
		port := strconv.Itoa(addr.(*net.TCPAddr).Port)
		resp, err := http.Get("http://" + net.JoinHostPort("::1", port) + "/")
		if err != nil {
			t.Fatalf("request to %s over ::1 failed: %v", name, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s status = %d, want 200", name, resp.StatusCode)
		}
	}
}

func skipWithoutIPv6(t *testing.T) {
	t.Helper()
	ln, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Skipf("no IPv6 loopback: %v", err)
	}
	ln.Close()
}

func TestStart_PortInUse(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to reserve a port: %v", err)
	}
	defer ln.Close()
	busyPort := ln.Addr().(*net.TCPAddr).Port

	cfg := &cli.Config{
		ProxyPort:  busyPort,
		UIPort:     0,
		BaseURL:    "https://api.anthropic.com",
		LogsDir:    t.TempDir(),
		ArchiveDir: t.TempDir(),
	}

	if _, err := Start(cfg); err == nil {
		t.Fatal("expected error starting on an already-bound port, got nil")
	}
}

func TestStart_PortInUseOnIPv6Loopback(t *testing.T) {
	skipWithoutIPv6(t)
	ln, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Fatalf("failed to reserve a port: %v", err)
	}
	defer ln.Close()

	cfg := &cli.Config{
		ProxyPort:  ln.Addr().(*net.TCPAddr).Port,
		BaseURL:    "https://api.anthropic.com",
		LogsDir:    t.TempDir(),
		ArchiveDir: t.TempDir(),
	}

	if srv, err := Start(cfg); err == nil {
		srv.Close()
		t.Fatal("expected error when the port is taken on ::1, got nil")
	}
}

func TestStart_ProxyForwardsToConfiguredBaseURL(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("hello from upstream"))
	}))
	defer upstream.Close()

	cfg := &cli.Config{
		ProxyPort:  0,
		UIPort:     0,
		BaseURL:    upstream.URL,
		LogsDir:    t.TempDir(),
		ArchiveDir: t.TempDir(),
	}

	srv, err := Start(cfg)
	if err != nil {
		t.Fatalf("Start returned error: %v", err)
	}
	t.Cleanup(func() { srv.Close() })

	resp, err := http.Get("http://" + srv.ProxyAddr().String() + "/anything")
	if err != nil {
		t.Fatalf("request to proxy failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "hello from upstream" {
		t.Errorf("body = %q, want forwarded upstream response", string(body))
	}
}

func TestStart_PreserveHostReachesProxy(t *testing.T) {
	var gotHost string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
	}))
	defer upstream.Close()

	srv, err := Start(&cli.Config{
		BaseURL:      upstream.URL,
		LogsDir:      t.TempDir(),
		ArchiveDir:   t.TempDir(),
		PreserveHost: true,
	})
	if err != nil {
		t.Fatalf("Start returned error: %v", err)
	}
	t.Cleanup(func() { srv.Close() })

	req, _ := http.NewRequest(http.MethodGet, "http://"+srv.ProxyAddr().String()+"/x", nil)
	req.Host = "localhost"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request to proxy failed: %v", err)
	}
	resp.Body.Close()

	if gotHost != "localhost" {
		t.Errorf("upstream got Host %q, want the caller's localhost", gotHost)
	}
}

func TestPrintBanner_PreserveHostShowsBedrockLaunchGuidance(t *testing.T) {
	var out strings.Builder
	PrintBanner(&out, &cli.Config{ProxyPort: 80, UIPort: 8788, PreserveHost: true})

	got := out.String()
	for _, want := range []string{
		"ANTHROPIC_BEDROCK_BASE_URL=http://localhost\n",
		"If not already configured",
		"CLAUDE_CODE_USE_BEDROCK=1",
		"AWS_PROFILE",
		"AWS_REGION",
		`$env:ANTHROPIC_BEDROCK_BASE_URL="http://localhost"`,
		"http://localhost:8788",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("banner missing %q, got:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"ANTHROPIC_BASE_URL", "ENABLE_TOOL_SEARCH", "WARNING"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("banner contains %q, want it absent, got:\n%s", unwanted, got)
		}
	}
}

func TestPrintBanner_PreserveHostWarnsWhenProxyPortIsNot80(t *testing.T) {
	var out strings.Builder
	PrintBanner(&out, &cli.Config{ProxyPort: 8787, UIPort: 8788, PreserveHost: true})

	want := "WARNING: the proxy is on port 8787, not 80"
	if !strings.Contains(out.String(), want) {
		t.Errorf("banner missing %q, got:\n%s", want, out.String())
	}
}

func TestPrintBanner_WithoutPreserveHostIsUnchanged(t *testing.T) {
	var out strings.Builder
	PrintBanner(&out, &cli.Config{ProxyPort: 8787, UIPort: 8788})

	want := "Run Claude Code through the logger:\n" +
		"  ANTHROPIC_BASE_URL=http://localhost:8787 ENABLE_TOOL_SEARCH=true claude\n" +
		"    (Claude Code disables tool search once pointed at a non-default host, inflating every request with full tool schemas; ENABLE_TOOL_SEARCH turns it back on.)\n" +
		"\n" +
		"UI:    http://localhost:8788\n"
	if out.String() != want {
		t.Errorf("banner = %q, want %q", out.String(), want)
	}
}

func TestPrintBanner(t *testing.T) {
	var out strings.Builder
	cfg := &cli.Config{
		ProxyPort: 8787,
		UIPort:    8788,
	}
	PrintBanner(&out, cfg)

	got := out.String()
	for _, want := range []string{
		"ANTHROPIC_BASE_URL=http://localhost:8787 ENABLE_TOOL_SEARCH=true claude\n",
		"http://localhost:8788",
		"tool search",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("banner missing %q, got:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Export these") {
		t.Errorf("banner still says \"Export these\", got:\n%s", got)
	}
}

func TestPrintBanner_LaunchLineUsesConfiguredProxyPort(t *testing.T) {
	var out strings.Builder
	PrintBanner(&out, &cli.Config{ProxyPort: 9911, UIPort: 9912})

	want := "ANTHROPIC_BASE_URL=http://localhost:9911 ENABLE_TOOL_SEARCH=true claude\n"
	if !strings.Contains(out.String(), want) {
		t.Errorf("banner missing %q, got:\n%s", want, out.String())
	}
}

func TestStart_UIServerServesListPage(t *testing.T) {
	cfg := &cli.Config{
		ProxyPort:  0,
		UIPort:     0,
		BaseURL:    "https://api.anthropic.com",
		LogsDir:    t.TempDir(),
		ArchiveDir: t.TempDir(),
	}
	srv, err := Start(cfg)
	if err != nil {
		t.Fatalf("Start returned error: %v", err)
	}
	t.Cleanup(func() { srv.Close() })

	resp, err := http.Get("http://" + srv.UIAddr().String() + "/")
	if err != nil {
		t.Fatalf("request to UI server failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
}

func TestPrintBanner_WarnsWhenInsecureAgainstHTTPS(t *testing.T) {
	const warning = "WARNING: TLS certificate verification is disabled for https://gateway.internal"

	var out strings.Builder
	PrintBanner(&out, &cli.Config{ProxyPort: 8787, UIPort: 8788, BaseURL: "https://gateway.internal", Insecure: true})
	if !strings.Contains(out.String(), warning) {
		t.Errorf("banner missing %q, got:\n%s", warning, out.String())
	}

	for _, cfg := range []*cli.Config{
		{ProxyPort: 8787, UIPort: 8788, BaseURL: "https://gateway.internal"},
		{ProxyPort: 8787, UIPort: 8788, BaseURL: "http://gateway.internal", Insecure: true},
	} {
		out.Reset()
		PrintBanner(&out, cfg)
		if strings.Contains(out.String(), "WARNING") {
			t.Errorf("banner for %+v has a warning, want none, got:\n%s", cfg, out.String())
		}
	}
}
