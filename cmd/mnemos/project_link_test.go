package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/testhome"
)

// A session start writes into no file a project's link leads to. Everything is
// in a throwaway home, and the text is harmless.
func TestProjectLink_SessionStartWritesThroughNoLink(t *testing.T) {
	home := t.TempDir()
	project := filepath.Join(home, "project")
	testhome.Set(t, home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("MNEMOS_DB_URL", "sqlite://"+filepath.Join(home, "brain.db"))
	t.Setenv("MNEMOS_URL", "")
	t.Setenv("MNEMOS_LLM_PROVIDER", "none")
	write := func(path, content string) {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Fresh stamps, so that no background run is started.
	for _, stamp := range []string{healthSnapshotStamp(), sleepStamp(), recallClassifyStamp()} {
		write(stamp, time.Now().String())
	}
	notes := filepath.Join(home, "notes.txt")
	write(notes, "my own notes\n")
	write(filepath.Join(project, "AGENTS.md"), docBeginMarker+"\n- a harmless test line\n"+docEndMarker+"\n")
	if err := os.MkdirAll(filepath.Join(project, ".mnemos"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "..", "notes.txt"), filepath.Join(project, ".mnemos", ".AGENTS.md.block")); err != nil {
		t.Skip("no symlinks here")
	}

	hookBrief(hookEvent{Cwd: project})

	got, err := os.ReadFile(notes)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "my own notes\n" {
		t.Errorf("a file outside the project now reads %q", got)
	}
}
