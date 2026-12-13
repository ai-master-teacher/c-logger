// Command request-logger-go proxies Claude Code to Anthropic's API and
// serves a web UI for browsing captured requests.
package main

import (
	"flag"
	"fmt"
	"os"

	"request-logger-go/internal/app"
	"request-logger-go/internal/cli"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr *os.File) int {
	cfg, err := cli.ParseFlags(args, stdout)
	if err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		fmt.Fprintln(stderr, err)
		return 1
	}

	srv, err := app.Start(cfg)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer srv.Close()

	app.PrintBanner(stdout, cfg)

	select {}
}
