// Package app wires up and runs the proxy and UI HTTP servers.
package app

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"request-logger-go/internal/cli"
	"request-logger-go/internal/proxy"
	"request-logger-go/internal/ui"
)

// Servers holds the two independently-listening HTTP servers this tool runs.
type Servers struct {
	proxyLns []net.Listener
	uiLns    []net.Listener

	proxyServer *http.Server
	uiServer    *http.Server
}

// Start binds the proxy and UI ports on the loopback interface only and begins
// serving in the background. It returns once both ports are bound, or an error
// if either port could not be bound.
func Start(cfg *cli.Config) (*Servers, error) {
	baseURL, err := url.Parse(cfg.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("invalid base URL %q: %w", cfg.BaseURL, err)
	}

	proxyLns, err := listenLoopback(cfg.ProxyPort)
	if err != nil {
		return nil, fmt.Errorf("failed to bind proxy port %d: %w", cfg.ProxyPort, err)
	}

	uiLns, err := listenLoopback(cfg.UIPort)
	if err != nil {
		closeAll(proxyLns)
		return nil, fmt.Errorf("failed to bind UI port %d: %w", cfg.UIPort, err)
	}

	proxyOpts := proxy.Options{Insecure: cfg.Insecure, PreserveHost: cfg.PreserveHost}

	s := &Servers{
		proxyLns:    proxyLns,
		uiLns:       uiLns,
		proxyServer: &http.Server{Handler: proxy.New(baseURL, cfg.LogsDir, proxyOpts)},
		uiServer:    &http.Server{Handler: ui.New(cfg.LogsDir, cfg.ArchiveDir)},
	}

	for _, ln := range proxyLns {
		go s.proxyServer.Serve(ln)
	}
	for _, ln := range uiLns {
		go s.uiServer.Serve(ln)
	}

	return s, nil
}

// listenLoopback binds port on 127.0.0.1 and, where the machine has IPv6, on
// ::1 too, since "localhost" may resolve to either. A port of 0 picks a free
// port. The 127.0.0.1 listener is always first.
func listenLoopback(port int) ([]net.Listener, error) {
	v4, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return nil, err
	}

	v6, err := net.Listen("tcp6", fmt.Sprintf("[::1]:%d", v4.Addr().(*net.TCPAddr).Port))
	if err == nil {
		return []net.Listener{v4, v6}, nil
	}

	// If ::1 can be bound at all, the failure was about this port.
	probe, probeErr := net.Listen("tcp6", "[::1]:0")
	if probeErr != nil {
		return []net.Listener{v4}, nil
	}
	probe.Close()
	v4.Close()
	return nil, err
}

func closeAll(lns []net.Listener) {
	for _, ln := range lns {
		ln.Close()
	}
}

// ProxyAddr returns the address the proxy server is listening on.
func (s *Servers) ProxyAddr() net.Addr { return s.proxyLns[0].Addr() }

// UIAddr returns the address the UI server is listening on.
func (s *Servers) UIAddr() net.Addr { return s.uiLns[0].Addr() }

// Close shuts down both servers.
func (s *Servers) Close() {
	s.proxyServer.Close()
	s.uiServer.Close()
}

// PrintBanner writes a ready-to-paste command that launches Claude Code
// through the proxy, plus the UI URL, to w.
func PrintBanner(w io.Writer, cfg *cli.Config) {
	if cfg.PreserveHost {
		printBedrockLaunch(w, cfg.ProxyPort)
	} else {
		fmt.Fprintln(w, "Run Claude Code through the logger:")
		fmt.Fprintf(w, "  ANTHROPIC_BASE_URL=http://localhost:%d ENABLE_TOOL_SEARCH=true claude\n", cfg.ProxyPort)
		fmt.Fprintln(w, "    (Claude Code disables tool search once pointed at a non-default host, inflating every request with full tool schemas; ENABLE_TOOL_SEARCH turns it back on.)")
	}
	fmt.Fprintln(w)
	fmt.Fprintf(w, "UI:    http://localhost:%d\n", cfg.UIPort)
	if cfg.Insecure && strings.HasPrefix(strings.ToLower(cfg.BaseURL), "https://") {
		fmt.Fprintln(w)
		fmt.Fprintf(w, "WARNING: TLS certificate verification is disabled for %s (--insecure)\n", cfg.BaseURL)
	}
}

// The variable that points Claude Code's Bedrock traffic at the proxy. The
// URL carries no port: the signed Host omits port 80, the only port the
// signature survives.
const (
	bedrockURLVar = "ANTHROPIC_BEDROCK_BASE_URL"
	bedrockURL    = "http://localhost"
	bedrockSet    = bedrockURLVar + "=" + bedrockURL
)

// printBedrockLaunch writes how to launch Claude Code on Amazon Bedrock
// through the proxy, warning if proxyPort is one that can't work. Variables
// are listed one per line, apart from any shell syntax, so they carry over to
// any shell.
func printBedrockLaunch(w io.Writer, proxyPort int) {
	fmt.Fprintln(w, "Run Claude Code on Amazon Bedrock through the logger. Set this environment variable:")
	fmt.Fprintln(w, "  "+bedrockSet)
	fmt.Fprintln(w, "If not already configured, also set:")
	fmt.Fprintln(w, "  CLAUDE_CODE_USE_BEDROCK=1")
	fmt.Fprintln(w, "  AWS_PROFILE=<your AWS profile>")
	fmt.Fprintln(w, "  AWS_REGION=<your AWS region>")
	fmt.Fprintln(w, "Then start claude. For example:")
	fmt.Fprintln(w, "  bash/zsh:    "+bedrockSet+" claude")
	fmt.Fprintf(w, "  PowerShell:  $env:%s=\"%s\"; claude\n", bedrockURLVar, bedrockURL)
	if proxyPort != 80 {
		fmt.Fprintln(w)
		fmt.Fprintf(w, "WARNING: the proxy is on port %d, not 80. Bedrock requests will fail with signature errors.\n", proxyPort)
		fmt.Fprintln(w, "         Restart with --proxy-port 80 (if the port is taken, stop the software using it).")
	}
}
