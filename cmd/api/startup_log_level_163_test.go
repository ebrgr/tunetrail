package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/internal/cfg"
)

// TestStartupLogFollowsConfiguredLevel runs the real command without a server. Its first message is logged
// before the output is configured, and must already follow the configured level (#163).
func TestStartupLogFollowsConfiguredLevel(t *testing.T) {
	if os.Getenv("TUNETRAIL_TEST_RESET_293") == "1" {
		return // TestResetPasswordCommand runs the command in the subprocess.
	}
	for level, want := range map[string][2]bool{"trace": {true, true}, "debug": {true, true}, "info": {false, true}, "": {false, true}, "warn": {false, false}} {
		child := exec.Command(os.Args[0], "-test.run=^TestResetPasswordCommand$", "--", "nobody")
		for _, value := range os.Environ() {
			if !strings.HasPrefix(value, "TUNETRAIL_") && !strings.HasPrefix(value, "KOITO_") {
				child.Env = append(child.Env, value)
			}
		}
		child.Env = append(child.Env, "TUNETRAIL_TEST_RESET_293=1", cfg.CONFIG_DIR_ENV+"="+t.TempDir(), cfg.LOG_LEVEL_ENV+"="+level)
		out, err := child.Output() // The folder has no database, so the command fails after the startup log.
		if err == nil {
			t.Fatalf("level %q: the command found a database", level)
		}
		first, second := strings.Contains(string(out), "Engine: Enabling console logging"), strings.Contains(string(out), "TuneTrail ")
		if first != want[0] || second != want[1] {
			t.Errorf("level %q: first message %t, version %t, want %v:\n%s", level, first, second, want, out)
		}
	}
}
