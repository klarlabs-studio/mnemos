//go:build unix

package config

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A new file gets what the umask allows, and a replaced one keeps its mode.
func TestAWrittenFileHasTheModeItsOwnerAsksFor(t *testing.T) {
	project, _ := linkFarm(t)
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })
	kept := filepath.Join(project, "kept")
	if err := os.WriteFile(kept, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(kept, 0o640); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]os.FileMode{"AGENTS.md": 0o600, "kept": 0o640} {
		if err := WriteProjectFile(project, name, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(filepath.Join(project, name))
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s: mode %o, want %o", name, got, want)
		}
	}
}
