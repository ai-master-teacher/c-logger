// Package cli parses command-line flags into a Config for request-logger-go.
package cli

import (
	"flag"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
)

const (
	DefaultProxyPort = 8787
	DefaultUIPort    = 8788
	DefaultBaseURL   = "https://api.anthropic.com"
	DefaultLogsDir   = "./logs"
)

// Config holds the fully-resolved settings the tool runs with.
type Config struct {
	ProxyPort    int
	UIPort       int
	BaseURL      string
	LogsDir      string
	ArchiveDir   string
	Insecure     bool
	PreserveHost bool
}

// ParseFlags parses args (as in os.Args[1:]) into a Config, applying
// documented defaults. Usage/help text and flag-parsing errors are written
// to output. It returns flag.ErrHelp when -h/--help was requested.
func ParseFlags(args []string, output io.Writer) (*Config, error) {
	fs := flag.NewFlagSet("request-logger-go", flag.ContinueOnError)
	fs.SetOutput(output)

	cfg := &Config{}
	var archiveDir string

	fs.IntVar(&cfg.ProxyPort, "proxy-port", DefaultProxyPort, "port the proxy server listens on")
	fs.IntVar(&cfg.UIPort, "ui-port", DefaultUIPort, "port the web UI server listens on")
	fs.StringVar(&cfg.BaseURL, "base-url", DefaultBaseURL, "upstream base URL the proxy forwards requests to")
	fs.StringVar(&cfg.LogsDir, "logs-dir", DefaultLogsDir, "directory captures are written to")
	fs.StringVar(&archiveDir, "archive-dir", "", "directory archived captures are moved to (default: <logs-dir>/archive)")
	fs.BoolVar(&cfg.Insecure, "insecure", false, "skip TLS certificate verification when connecting to --base-url")
	fs.BoolVar(&cfg.PreserveHost, "preserve-host", false, "forward the caller's Host header unchanged, for Amazon Bedrock (needs --base-url, and --proxy-port 80 free of other software)")

	fs.Usage = func() {
		fmt.Fprintf(output, "Usage of request-logger-go:\n")
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		return nil, err
	}

	if archiveDir == "" {
		archiveDir = filepath.Join(cfg.LogsDir, "archive")
	}
	cfg.ArchiveDir = archiveDir

	if err := validatePort("proxy-port", cfg.ProxyPort); err != nil {
		return nil, err
	}
	if err := validatePort("ui-port", cfg.UIPort); err != nil {
		return nil, err
	}
	if err := validateBaseURL(cfg.BaseURL); err != nil {
		return nil, err
	}
	if cfg.PreserveHost && !isSet(fs, "base-url") {
		return nil, fmt.Errorf("--preserve-host requires --base-url, e.g. --base-url https://bedrock-runtime.<region>.amazonaws.com")
	}

	return cfg, nil
}

// isSet reports whether the flag was given on the command line, as opposed
// to being left at its default.
func isSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			set = true
		}
	})
	return set
}

func validateBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid --base-url %q: %w", raw, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("invalid --base-url %q: must be an absolute http(s) URL", raw)
	}
	if u.Host == "" {
		return fmt.Errorf("invalid --base-url %q: missing host", raw)
	}
	return nil
}

func validatePort(name string, port int) error {
	if port < 1 || port > 65535 {
		return fmt.Errorf("invalid --%s %d: must be between 1 and 65535", name, port)
	}
	return nil
}
