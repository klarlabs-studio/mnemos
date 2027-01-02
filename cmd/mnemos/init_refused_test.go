package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// init writes no address into a project's file that would never be used.
func TestTrust_InitWritesNoRefusedAddress(t *testing.T) {
	w := newWorkstation(t)
	out, code := w.run(nil, "init", "--project", "--force", "--yes", "--no-skills", "--db", "postgres://u:s3cret"+atSign+"db.invalid/brain")
	if code == 0 || !strings.Contains(out, "MNEMOS_DB_URL") || strings.Contains(out, "s3cret") {
		t.Errorf("exit %d:\n%s", code, out)
	}
	for _, path := range []string{filepath.Join(".mnemos", "mnemos.yaml"), filepath.Join(".claude", "settings.json")} {
		if _, err := os.Stat(filepath.Join(w.project, path)); err == nil {
			t.Errorf("wrote %s", path)
		}
	}
}
