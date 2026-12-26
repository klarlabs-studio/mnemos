package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// commandRunner runs this program's commands in a home and brain of their own,
// as an agent would.
func commandRunner(t *testing.T) func(args ...string) (stdout, stderr string, code int) {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	return func(args ...string) (string, string, int) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = home
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"), "HOME=" + home, "USERPROFILE=" + home, "CLAUDECODE=1",
			"MNEMOS_DB_URL=sqlite://" + filepath.Join(home, "brain.db"), "MNEMOS_LLM_PROVIDER=none",
			"MNEMOS_EMBED_PROVIDER=none", runCommandEnv + "=1",
		}
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) {
			t.Fatal(err)
		}
		return stdout.String(), stderr.String(), cmd.ProcessState.ExitCode()
	}
}

// A command that deletes and has nobody to ask fails. Reporting success would tell
// a script or an agent that something is gone while it is still there. The runner
// starts commands the usual way for programs, with /dev/null as input.
func TestDestructiveCommands_FailWithNobodyToAsk(t *testing.T) {
	run := commandRunner(t)
	for _, args := range [][]string{
		{"reset"}, {"reset", "--keep-events"}, {"delete-claim", "cl-1"}, {"delete-event", "ev-1"},
	} {
		if out, msg, code := run(args...); code != int(ExitUsage) || !strings.Contains(msg, "--yes") {
			t.Errorf("mnemos %v: exit %d, %q %q; want a usage error naming --yes", args, code, out, msg)
		}
	}
}
