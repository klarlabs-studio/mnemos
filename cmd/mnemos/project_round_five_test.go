package main

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// another puts a different file with the same bytes at path, as a checkout does.
func another(t *testing.T, path string) {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".new", content, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
}

// "Made here" is the file mnemos made, not whatever lies at its name later.
func TestRound5_AnotherFileAtTheNameIsNotTheOneMadeHere(t *testing.T) {
	for _, name := range []string{"mnemos.db", "jwt-secret"} {
		w := newWorkstation(t)
		if out, status := w.run(walkUp, "metrics"); status != 0 {
			t.Fatal(out)
		}
		created, _ := w.run(walkUp, "user", "create", "--name", "n", "--email", "n"+atSign+"host.invalid")
		id := regexp.MustCompile(`user_id=(\S+)`).FindStringSubmatch(created)
		if id == nil {
			t.Fatal(created)
		}
		if out, status := w.run(walkUp, "token", "issue", "--user", id[1]); status != 0 {
			t.Fatal(out)
		}
		if shown, _ := w.run(walkUp, "trust"); !strings.Contains(shown, "Nothing to confirm") {
			t.Fatalf("asks about its own files:\n%s", shown)
		}
		another(t, filepath.Join(w.project, ".mnemos", name))
		shown, _ := w.run(walkUp, "trust")
		if !strings.Contains(shown, name) {
			t.Errorf("%s: another file is taken for the one made here:\n%s", name, shown)
		}
		w.confirm(walkUp)
		if shown, _ := w.run(walkUp, "trust"); !strings.Contains(shown, "Nothing to confirm") {
			t.Errorf("%s: asks again after a yes:\n%s", name, shown)
		}
	}
}

// Without a `.mnemos` folder there is nothing to write beside a document, and
// nothing to say.
func TestRound5_NoFolderNoWriteAndNoMessage(t *testing.T) {
	folder := t.TempDir()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	was := os.Stderr
	os.Stderr = write
	writeDocBaseline(folder, "AGENTS.md", "a line")
	os.Stderr = was
	_ = write.Close()
	said, err := io.ReadAll(read)
	if err != nil || len(said) != 0 {
		t.Errorf("says %q, %v", said, err)
	}
	if entries, _ := os.ReadDir(folder); len(entries) != 0 {
		t.Errorf("made %v", entries)
	}
}

// A run that reached the project through a link still sees the project's links.
func TestRound5_InitThroughALinkedFolderRefusesALink(t *testing.T) {
	w, notes := trap(t)
	w.link(notes, ".claude/settings.json")
	alias := filepath.Join(w.home, "alias")
	if err := os.Symlink(w.project, alias); err != nil {
		t.Skip("no symlinks here")
	}
	through := workstation{t: t, home: w.home, project: alias}
	out, _ := through.run(append([]string{"PWD=" + alias}, walkUp...), "init", "--project", "--yes")
	unchanged(t, notes, out)
	if !strings.Contains(out, "leads out of the project") {
		t.Errorf("does not refuse:\n%s", out)
	}
}
