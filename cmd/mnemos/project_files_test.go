package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const own = "my own notes\n"

// trap is a workstation with a file of the person's outside the project.
func trap(t *testing.T) (workstation, string) {
	t.Helper()
	w := newWorkstation(t)
	notes := filepath.Join(w.home, "notes.txt")
	w.write(notes, own)
	return w, notes
}

func (w workstation) link(target, name string) {
	w.t.Helper()
	path := filepath.Join(w.project, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		w.t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		w.t.Skip("no symlinks here")
	}
}

func unchanged(t *testing.T, notes, out string) {
	t.Helper()
	if got, err := os.ReadFile(notes); err != nil || string(got) != own {
		t.Errorf("the person's file reads %q, %v:\n%s", got, err, out)
	}
}

// With no brain of one's own named, the project's is the one found.
var walkUp = []string{"MNEMOS_DB_URL="}

func TestProjectFiles_ALinkedDatabaseWaits(t *testing.T) {
	for _, name := range []string{".mnemos/mnemos.db", ".mnemos/mnemos.db-wal", ".mnemos/mnemos_team.db"} {
		w, _ := trap(t)
		far := filepath.Join(w.home, "far", "brain.db")
		if err := os.MkdirAll(filepath.Dir(far), 0o700); err != nil {
			t.Fatal(err)
		}
		w.link(far, name)
		out, _ := w.run(walkUp, "metrics")
		if !strings.Contains(out, "mnemos trust") {
			t.Errorf("%s: says nothing:\n%s", name, out)
		}
		if entries, _ := os.ReadDir(filepath.Dir(far)); len(entries) != 0 {
			t.Errorf("%s: made %v at the far end:\n%s", name, entries, out)
		}
		shown, _ := w.run(walkUp, "trust")
		code := trustCode.FindStringSubmatch(shown)
		if code == nil || !strings.Contains(shown, "far") {
			t.Fatalf("%s: not asked about:\n%s", name, shown)
		}
		if out, status := w.run(walkUp, "trust", code[1]); status != 0 {
			t.Fatal(out)
		}
		if out, _ := w.run(walkUp, "metrics"); strings.Contains(out, "mnemos trust") {
			t.Errorf("%s: still waits after a yes:\n%s", name, out)
		}
	}
}

func TestProjectFiles_ALinkedMnemosFolderWaits(t *testing.T) {
	w, _ := trap(t)
	far := filepath.Join(w.home, "far")
	if err := os.MkdirAll(far, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(w.project, ".mnemos")); err != nil {
		t.Fatal(err)
	}
	w.link(far, ".mnemos")
	out, _ := w.run(walkUp, "metrics")
	if entries, _ := os.ReadDir(far); len(entries) != 0 {
		t.Errorf("made %v at the far end:\n%s", entries, out)
	}
	shown, _ := w.run(walkUp, "trust")
	code := trustCode.FindStringSubmatch(shown)
	if code == nil {
		t.Fatalf("not asked about:\n%s", shown)
	}
	w.run(walkUp, "trust", code[1])
	if out, _ := w.run(walkUp, "metrics"); strings.Contains(out, "mnemos trust") {
		t.Errorf("still waits after a yes:\n%s", out)
	}
}

func TestProjectFiles_NothingIsWrittenThroughALink(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{".mnemos/config.json", []string{"registry", "connect", "https://r.invalid"}},
		{"AGENTS.md", []string{"sync-docs"}},
		{".gitignore", []string{"sync-docs"}},
		{".claude/settings.json", []string{"init", "--project", "--yes"}},
		{".mnemos/mnemos.yaml", []string{"init", "--project", "--yes"}},
	} {
		w, notes := trap(t)
		w.link(notes, tc.name)
		out, _ := w.run(walkUp, tc.args...)
		unchanged(t, notes, out)
	}
}

func TestProjectFiles_ADocumentThatLeadsOutIsNotRead(t *testing.T) {
	w, notes := trap(t)
	w.link(notes, "README.md")
	w.link(w.home, "docs")
	w.write(filepath.Join(w.project, "ROADMAP.md"), "# plan\n")
	var got []string
	for _, p := range discoverProjectDocs(w.project) {
		got = append(got, filepath.Base(p))
	}
	if strings.Join(got, ",") != "ROADMAP.md" {
		t.Errorf("reads %v", got)
	}
}

func TestProjectFiles_AServerUsesNoKeyOrUsersItDidNotMake(t *testing.T) {
	secret := strings.Repeat("ab", 32)
	for name, content := range map[string]string{"jwt-secret": secret, "jwt-secret.previous": secret, "mnemos.db": ""} {
		w, _ := trap(t)
		w.projectFile(name, content)
		env := walkUp
		if name == "mnemos.db" {
			env = append([]string{"MNEMOS_JWT_SECRET=" + secret}, walkUp...)
		}
		out, status := w.run(env, "mcp", "--http", "127.0.0.1:0")
		if status == 0 || !strings.Contains(out, "mnemos trust") {
			t.Errorf("%s: exit %d:\n%s", name, status, out)
		}
		shown, _ := w.run(walkUp, "trust")
		code := trustCode.FindStringSubmatch(shown)
		if code == nil || !strings.Contains(shown, name) {
			t.Fatalf("%s: not asked about:\n%s", name, shown)
		}
		if out, status := w.run(walkUp, "trust", code[1]); status != 0 {
			t.Fatal(out)
		}
		if after, _ := w.run(walkUp, "trust"); !strings.Contains(after, "Nothing to confirm") {
			t.Errorf("%s: asks again:\n%s", name, after)
		}
	}
}

// What mnemos makes here is not asked about.
func TestProjectFiles_WhatWasMadeHereIsNotAskedAbout(t *testing.T) {
	w, _ := trap(t)
	if out, status := w.run(walkUp, "metrics"); status != 0 {
		t.Fatal(out)
	}
	if out, status := w.run(walkUp, "token", "issue", "--user", "nobody"); strings.Contains(out, "mnemos trust") {
		t.Errorf("exit %d:\n%s", status, out)
	}
	if shown, _ := w.run(walkUp, "trust"); !strings.Contains(shown, "Nothing to confirm") {
		t.Errorf("asks about its own files:\n%s", shown)
	}
}

// git runs in projects without what their configuration would start.
func TestProjectFiles_GitRunsNothingOfTheProjects(t *testing.T) {
	args := childCommand(t.Context(), "git", "-C", "x", "log").Args
	line := strings.Join(args, " ")
	for _, want := range []string{"--no-pager", "core.fsmonitor=false", "core.hooksPath=" + os.DevNull} {
		if !strings.Contains(line, want) {
			t.Errorf("%s: no %s", line, want)
		}
	}
}
