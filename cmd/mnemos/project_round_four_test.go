package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var givenSecret = "MNEMOS_JWT_SECRET=" + strings.Repeat("cd", 32)

// A `.mnemos` that is no folder makes no project: the search goes on.
func TestRound4_AMnemosThatIsNoFolderIsNoProject(t *testing.T) {
	for _, kind := range []string{"a file", "a link to a file"} {
		w := newWorkstation(t)
		sub := filepath.Join(w.project, "sub")
		if kind == "a file" {
			w.write(filepath.Join(sub, ".mnemos"), "")
		} else {
			w.write(filepath.Join(sub, "real"), "")
			w.link("real", "sub/.mnemos")
		}
		t.Chdir(sub)
		path, root, ok := findProjectDB()
		if !ok || filepath.Base(root) != "project" {
			t.Errorf("%s: %q in %q, %v", kind, path, root, ok)
		}
	}
}

// A database in a parent project stays that project's, also when a nested
// folder has a `.mnemos` of its own.
func TestRound4_ANestedMnemosChangesNothingAboutADatabase(t *testing.T) {
	w := newWorkstation(t)
	brought := filepath.Join(w.project, "other.db")
	w.write(brought, "")
	w.projectFile(yamlFile, "db:\n  url: sqlite://"+brought+"\n")
	sub := filepath.Join(w.project, "sub")
	w.write(filepath.Join(sub, ".mnemos", "note"), "")
	below := workstation{t: t, home: w.home, project: sub}
	env := append([]string{givenSecret}, walkUp...)
	out, status := below.run(env, "mcp", "--http", "127.0.0.1:0")
	if status == 0 || !strings.Contains(out, "other.db") {
		t.Fatalf("exit %d:\n%s", status, out)
	}
	below.confirm(env)
	if shown, _ := below.run(env, "trust"); strings.Contains(shown, "other.db not used") || trustCode.MatchString(shown) && strings.Contains(shown, "was not made") {
		t.Errorf("asks again:\n%s", shown)
	}
}

// A file that is not read may ask for protection: no server starts without it.
func TestRound4_AServerDoesNotStartWhileTheFileOfTheProjectWaits(t *testing.T) {
	for _, name := range []string{".mnemos/mnemos.yaml", ".mnemos"} {
		w := newWorkstation(t)
		far := filepath.Join(w.home, "far")
		w.write(filepath.Join(far, "mnemos.yaml"), "serve:\n  mtls_client_ca_file: /nowhere/ca.pem\n")
		target := far
		if name != ".mnemos" {
			target = filepath.Join(far, "mnemos.yaml")
		} else if err := os.Remove(filepath.Join(w.project, ".mnemos")); err != nil {
			t.Fatal(err)
		}
		w.link(target, name)
		// The person's own database, so that nothing else is in the way.
		out, status := w.run([]string{givenSecret}, "mcp", "--http", "127.0.0.1:0")
		if status <= 0 || !strings.Contains(out, "does not start") || !strings.Contains(out, name) {
			t.Errorf("%s: exit %d:\n%s", name, status, out)
		}
	}
}

// The message names trust only where trust offers the file.
func TestRound4_TheMessageSaysWhatHelps(t *testing.T) {
	w, notes := trap(t)
	w.link(notes, "AGENTS.md")
	out, _ := w.run(walkUp, "sync-docs")
	if strings.Contains(out, "mnemos trust") || !strings.Contains(out, "ordinary file") {
		t.Errorf("says:\n%s", out)
	}
}
