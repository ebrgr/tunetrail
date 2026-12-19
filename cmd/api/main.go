package main

import (
	"fmt"
	"os"

	"github.com/ebrgr/tunetrail/engine"
	"github.com/ebrgr/tunetrail/internal/version"
)

var Version = version.Current

func main() {
	// Pass every reset argument through validation before accessing installation data.
	if len(os.Args) > 1 && os.Args[1] == "reset-password" {
		if err := engine.ResetPassword(os.Getenv, os.Stdout, Version, os.Args[2:]...); err != nil {
			fmt.Fprintf(os.Stderr, "%s\n", err)
			os.Exit(1)
		}
		return
	}
	// The container healthcheck probes the running server and exits (ISSUE-320).
	if len(os.Args) == 2 && os.Args[1] == "healthcheck" {
		if err := engine.HealthCheck(os.Getenv); err != nil {
			fmt.Fprintf(os.Stderr, "%s\n", err)
			os.Exit(1)
		}
		return
	}
	if err := engine.Run(os.Getenv, os.Stdout, Version); err != nil {
		fmt.Fprintf(os.Stderr, "%s\n", err)
		os.Exit(1)
	}
}
