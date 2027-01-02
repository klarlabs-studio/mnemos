package main

import (
	"context"
	"os"
	"os/exec"

	"go.klarlabs.de/mnemos/internal/config"
)

// childCommand is the one way this program starts a process. The process gets
// the environment from before the config file was applied: a mnemos started so,
// directly or by another program, decides for itself what a project may set.
func childCommand(ctx context.Context, name string, args ...string) *exec.Cmd {
	// git runs in folders of projects: nothing their configuration names is run.
	if name == "git" {
		args = append([]string{"--no-pager", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=" + os.DevNull, "-c", "diff.external="}, args...)
	}
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // G204: the callers' arguments are fixed or validated
	cmd.Env = config.StartEnviron()
	return cmd
}
