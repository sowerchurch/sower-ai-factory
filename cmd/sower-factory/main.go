package main

import (
	"fmt"
	"os"

	"github.com/sowerchurch/sower-ai-factory/internal/cli"
)

// Set by release builds through -ldflags.
var version = "dev"
var commit = "unknown"

func main() {
	if err := cli.Execute(os.Args[1:], os.Stdout, os.Stderr, cli.Options{Version: version, Commit: commit}); err != nil {
		fmt.Fprintln(os.Stderr, "sower-factory:", err)
		os.Exit(1)
	}
}
