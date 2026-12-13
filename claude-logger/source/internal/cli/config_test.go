package cli

import (
	"bytes"
	"flag"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseFlags_Defaults(t *testing.T) {
	var out bytes.Buffer
	cfg, err := ParseFlags(nil, &out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.ProxyPort != DefaultProxyPort {
		t.Errorf("ProxyPort = %d, want %d", cfg.ProxyPort, DefaultProxyPort)
	}
	if cfg.UIPort != DefaultUIPort {
		t.Errorf("UIPort = %d, want %d", cfg.UIPort, DefaultUIPort)
	}
	if cfg.BaseURL != DefaultBaseURL {
		t.Errorf("BaseURL = %q, want %q", cfg.BaseURL, DefaultBaseURL)
	}
	if cfg.LogsDir != DefaultLogsDir {
		t.Errorf("LogsDir = %q, want %q", cfg.LogsDir, DefaultLogsDir)
	}
	wantArchive := filepath.Join(DefaultLogsDir, "archive")
	if cfg.ArchiveDir != wantArchive {
		t.Errorf("ArchiveDir = %q, want %q", cfg.ArchiveDir, wantArchive)
	}
	if cfg.Insecure {
		t.Errorf("Insecure = true, want false")
	}
	if cfg.PreserveHost {
		t.Errorf("PreserveHost = true, want false")
	}
}

func TestParseFlags_PreserveHost(t *testing.T) {
	var out bytes.Buffer
	cfg, err := ParseFlags([]string{"--preserve-host", "--base-url", "https://bedrock-runtime.eu-west-1.amazonaws.com"}, &out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !cfg.PreserveHost {
		t.Errorf("PreserveHost = false, want true")
	}
}

// The default upstream is Anthropic's API, which is never what a Bedrock
// user means.
func TestParseFlags_PreserveHostRequiresExplicitBaseURL(t *testing.T) {
	var out bytes.Buffer
	_, err := ParseFlags([]string{"--preserve-host"}, &out)
	if err == nil {
		t.Fatal("expected error for --preserve-host without --base-url, got nil")
	}
	for _, want := range []string{"--preserve-host requires --base-url", "https://bedrock-runtime.<region>.amazonaws.com"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing %q", err, want)
		}
	}
}

func TestParseFlags_HelpExplainsPreserveHost(t *testing.T) {
	var out bytes.Buffer
	if _, err := ParseFlags([]string{"--help"}, &out); err != flag.ErrHelp {
		t.Fatalf("err = %v, want flag.ErrHelp", err)
	}
	got := out.String()
	for _, want := range []string{"-preserve-host", "Bedrock", "--proxy-port 80"} {
		if !strings.Contains(got, want) {
			t.Errorf("help output missing %q:\n%s", want, got)
		}
	}
}

func TestParseFlags_Overrides(t *testing.T) {
	var out bytes.Buffer
	cfg, err := ParseFlags([]string{
		"--proxy-port", "9001",
		"--ui-port", "9002",
		"--base-url", "http://localhost:9999",
		"--logs-dir", "/tmp/mylogs",
		"--insecure",
	}, &out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.ProxyPort != 9001 {
		t.Errorf("ProxyPort = %d, want 9001", cfg.ProxyPort)
	}
	if cfg.UIPort != 9002 {
		t.Errorf("UIPort = %d, want 9002", cfg.UIPort)
	}
	if cfg.BaseURL != "http://localhost:9999" {
		t.Errorf("BaseURL = %q, want http://localhost:9999", cfg.BaseURL)
	}
	if cfg.LogsDir != "/tmp/mylogs" {
		t.Errorf("LogsDir = %q, want /tmp/mylogs", cfg.LogsDir)
	}
	// archive-dir default should follow the overridden logs-dir.
	wantArchive := filepath.Join("/tmp/mylogs", "archive")
	if cfg.ArchiveDir != wantArchive {
		t.Errorf("ArchiveDir = %q, want %q", cfg.ArchiveDir, wantArchive)
	}
	if !cfg.Insecure {
		t.Errorf("Insecure = false, want true")
	}
}

func TestParseFlags_ArchiveDirExplicit(t *testing.T) {
	var out bytes.Buffer
	cfg, err := ParseFlags([]string{
		"--logs-dir", "/tmp/mylogs",
		"--archive-dir", "/tmp/elsewhere",
	}, &out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.ArchiveDir != "/tmp/elsewhere" {
		t.Errorf("ArchiveDir = %q, want /tmp/elsewhere", cfg.ArchiveDir)
	}
}

func TestParseFlags_Help(t *testing.T) {
	var out bytes.Buffer
	_, err := ParseFlags([]string{"--help"}, &out)
	if err != flag.ErrHelp {
		t.Fatalf("err = %v, want flag.ErrHelp", err)
	}
	got := out.String()
	for _, want := range []string{"proxy-port", "ui-port", "base-url", "logs-dir", "archive-dir"} {
		if !strings.Contains(got, want) {
			t.Errorf("help output missing %q:\n%s", want, got)
		}
	}
}

func TestParseFlags_InvalidPort(t *testing.T) {
	var out bytes.Buffer
	_, err := ParseFlags([]string{"--proxy-port", "notanumber"}, &out)
	if err == nil {
		t.Fatal("expected error for non-numeric port, got nil")
	}
}

func TestParseFlags_InvalidBaseURL(t *testing.T) {
	cases := []string{
		"not-a-url",
		"ftp://example.com",
		"http://",
	}
	for _, raw := range cases {
		var out bytes.Buffer
		if _, err := ParseFlags([]string{"--base-url", raw}, &out); err == nil {
			t.Errorf("ParseFlags with --base-url %q: expected error, got nil", raw)
		}
	}
}

func TestParseFlags_PortOutOfRange(t *testing.T) {
	var out bytes.Buffer
	_, err := ParseFlags([]string{"--proxy-port", "0"}, &out)
	if err == nil {
		t.Fatal("expected error for out-of-range port, got nil")
	}

	out.Reset()
	_, err = ParseFlags([]string{"--ui-port", "70000"}, &out)
	if err == nil {
		t.Fatal("expected error for out-of-range port, got nil")
	}
}
