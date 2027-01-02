package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/govwrite"
	"go.klarlabs.de/mnemos/internal/testhome"
	"go.klarlabs.de/mnemos/internal/workflow"
)

// stderrOf runs f and returns what it wrote to os.Stderr.
func stderrOf(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stderr
	os.Stderr = w
	done := make(chan string)
	go func() { b, _ := io.ReadAll(r); done <- string(b) }()
	defer func() { os.Stderr = orig }()
	f()
	_ = w.Close()
	os.Stderr = orig
	return <-done
}

// isolateDefaultBrain points every default brain location at an empty
// directory, so the only brain a test can reach is the one its DSN names.
func isolateDefaultBrain(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	testhome.Set(t, dir)
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "xdg"))
	t.Chdir(dir) // no .mnemos above the working directory
	return dir
}

func runNoopJob(t *testing.T) string {
	t.Helper()
	return stderrOf(t, func() {
		err := runJobWithin(time.Minute, "metrics", nil, false,
			func(context.Context, *workflow.Job, *govwrite.Writer) error { return nil })
		if err != nil {
			t.Errorf("runJobWithin: %v", err)
		}
	})
}

// #627: the first-run hint looked at the default brain path, never at the
// configured one, so every command against a brain elsewhere (another SQLite
// path, Postgres, MySQL, a container's DSN) said "First run detected".
func TestFirstRunHint_FollowsTheConfiguredBrain(t *testing.T) {
	dir := isolateDefaultBrain(t)
	brain := filepath.Join(dir, "elsewhere", "brain.db")
	if err := os.MkdirAll(filepath.Dir(brain), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MNEMOS_DB_URL", "sqlite://"+brain)

	// The first command creates the brain, so the hint is right there.
	if out := runNoopJob(t); !strings.Contains(out, "First run detected") {
		t.Errorf("a brain that did not exist yet got no first-run hint; stderr:\n%s", out)
	}
	if _, err := os.Stat(brain); err != nil {
		t.Fatalf("the first command did not create the configured brain: %v", err)
	}
	// From then on the configured brain exists, wherever the default is.
	if out := runNoopJob(t); strings.Contains(out, "First run detected") {
		t.Errorf("an existing brain at a non-default path got the first-run hint; stderr:\n%s", out)
	}
}

// The decision itself, for DSNs a test cannot open here.
func TestFirstRunPending(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "brain.db")
	if err := os.WriteFile(existing, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	nsFile := filepath.Join(dir, "ns_t1.db") // sqlite://…/ns.db?namespace=t1 opens this file
	if err := os.WriteFile(nsFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cases := map[string]struct {
		dsn  string
		want bool
	}{
		"sqlite file that exists":           {"sqlite://" + existing, false},
		"sqlite3 scheme, file exists":       {"sqlite3://" + existing, false},
		"sqlite file not created yet":       {"sqlite://" + filepath.Join(dir, "new.db"), true},
		"namespace file that exists":        {"sqlite://" + filepath.Join(dir, "ns.db") + "?namespace=t1", false},
		"namespace file not created yet":    {"sqlite://" + filepath.Join(dir, "ns.db") + "?namespace=t2", true},
		"postgres (cannot tell before use)": {"postgres://u@127.0.0.1:1/x", false},
		"mysql":                             {"mysql://u@127.0.0.1:1/x", false},
		"memory":                            {"memory://t", false},
		"unparseable sqlite dsn":            {"sqlite://", false},
	}
	for name, c := range cases {
		if got := firstRunPending(c.dsn); got != c.want {
			t.Errorf("%s: firstRunPending(%q) = %v, want %v", name, c.dsn, got, c.want)
		}
	}
}
