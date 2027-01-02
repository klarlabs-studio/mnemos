package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A junction inside the watched folder leads no further than a link does.
func TestWatchRefusesWhatAJunctionLeadsTo(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "notes"), []byte("mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(root, "out"), outside).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v: %s", err, out)
	}
	if got, err := resolveWatchPath(canonicalDir(root), filepath.Join(root, "out", "notes")); err == nil {
		t.Errorf("watches %s", got)
	}
}
