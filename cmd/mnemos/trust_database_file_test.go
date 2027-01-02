package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// What is shown and confirmed is the file the store would open.
func TestTrust_ShowsTheFileTheStoreWouldOpen(t *testing.T) {
	w := newWorkstation(t)
	outside := filepath.Join(w.home, "elsewhere", "brain.db")
	if err := os.MkdirAll(filepath.Dir(outside), 0o700); err != nil {
		t.Fatal(err)
	}
	w.projectFile(yamlFile, "db:\n  url: \"sqlite://"+filepath.Join(w.project, "ns.db")+"?namespace=other\"\n")
	if err := os.Symlink(outside, filepath.Join(w.project, "ns_other.db")); err != nil {
		t.Skip("no symlinks here")
	}
	out, _ := w.run(nil, "trust")
	if !strings.Contains(out, "file:   ") || !strings.Contains(out, filepath.Join("elsewhere", "brain.db")) {
		t.Errorf("does not show where it leads:\n%s", out)
	}
	code := trustCode.FindStringSubmatch(out)
	if code == nil {
		t.Fatalf("no code:\n%s", out)
	}
	// The link moves: what was confirmed is not what would be opened.
	if err := os.Remove(filepath.Join(w.project, "ns_other.db")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(w.home, "third.db"), filepath.Join(w.project, "ns_other.db")); err != nil {
		t.Fatal(err)
	}
	if out, status := w.run(nil, "trust", code[1]); status == 0 {
		t.Errorf("confirmed a file that was not shown:\n%s", out)
	}
}
