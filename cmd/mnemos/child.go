package main

import (
	"context"
	"os/exec"

	"go.klarlabs.de/mnemos/internal/config"
)

// childCommand is the one way this program starts a process. The process gets
// the environment from before the config file was applied: a mnemos started so,
// directly or by another program, decides for itself what a project may set.
func childCommand(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // G204: the callers' arguments are fixed or validated
	cmd.Env = config.StartEnviron()
	return cmd
}
