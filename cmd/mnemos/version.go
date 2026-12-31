package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"golang.org/x/term"

	"go.klarlabs.de/mnemos/internal/updatecheck"
)

// Version information, set via ldflags at build time.
// Example: go build -ldflags "-X main.version=0.1.0 -X main.commit=abc123"
var (
	version   = "dev"
	commit    = "unknown"
	buildDate = "unknown"
)

// versionReport is the JSON output of `mnemos version --json` / `mnemos --version --json`.
type versionReport struct {
	Version   string             `json:"version"`
	Commit    string             `json:"commit"`
	BuildDate string             `json:"build_date"`
	Update    updatecheck.Result `json:"update"`
}

// updateChecker runs the release check for `mnemos version` and `mnemos doctor`.
// Package var so tests can supply deterministic results without touching the network.
var updateChecker = defaultUpdateCheck

func defaultUpdateCheck(ctx context.Context) updatecheck.Result {
	return updatecheck.Check(ctx, updatecheck.Options{
		CurrentVersion: version,
		CachePath:      updateCheckCachePath(),
		IsTerminal:     isInteractiveTerminal,
	})
}

func isInteractiveTerminal() bool {
	return term.IsTerminal(int(os.Stdout.Fd())) && term.IsTerminal(int(os.Stderr.Fd())) //nolint:gosec // a file descriptor fits an int
}

// handleVersion implements `mnemos version [--json]` and `mnemos --version [--json]`.
func handleVersion(args []string, f Flags) {
	for _, a := range args {
		exitWithMnemosError(false, NewUserError("unknown version flag %q", a))
		return
	}
	runVersion(context.Background(), os.Stdout, os.Stderr, f.JSON, updateChecker)
}

func runVersion(ctx context.Context, stdout, stderr io.Writer, jsonOut bool, checkFn func(context.Context) updatecheck.Result) {
	upd := updatecheck.Result{Status: updatecheck.StatusNotChecked}
	if checkFn != nil {
		upd = checkFn(ctx)
	}
	if jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(versionReport{
			Version:   version,
			Commit:    commit,
			BuildDate: buildDate,
			Update:    upd,
		})
		return
	}
	_, _ = fmt.Fprintf(stdout, "mnemos %s (commit %s, built %s)\n", version, commit, buildDate)
	if notice := upd.Notice(); notice != "" {
		_, _ = fmt.Fprintln(stderr, notice)
	}
}
