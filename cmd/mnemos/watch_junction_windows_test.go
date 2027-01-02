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

// A project opened through a junction watches its own files.
func TestWatchOfAProjectOpenedThroughAJunction(t *testing.T) {
	project, alias := t.TempDir(), filepath.Join(t.TempDir(), "alias")
	if err := os.WriteFile(filepath.Join(project, "notes"), []byte("ours\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", alias, project).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v: %s", err, out)
	}
	if _, err := resolveWatchPath(canonicalDir(alias), filepath.Join(alias, "notes")); err != nil {
		t.Errorf("refused: %v", err)
	}
}
