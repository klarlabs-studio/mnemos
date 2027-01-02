package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"go.klarlabs.de/mnemos/internal/testhome"
)

// linkFarm is a project with a folder of the person's beside it.
func linkFarm(t *testing.T) (project, outside string) {
	t.Helper()
	home := RealPath(t.TempDir())
	testhome.Set(t, home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	project, outside = filepath.Join(home, "project"), filepath.Join(home, "mine")
	for _, dir := range []string{filepath.Join(project, ".mnemos"), outside} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "notes"), []byte("mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return project, outside
}

func symlink(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, name); err != nil {
		t.Skip("no symlinks here")
	}
}

func TestAProjectFileThatLeavesTheProjectWaits(t *testing.T) {
	project, outside := linkFarm(t)
	dot := filepath.Join(project, ".mnemos")
	symlink(t, filepath.Join(outside, "notes"), filepath.Join(dot, "out"))
	symlink(t, filepath.Join(outside, "absent"), filepath.Join(dot, "dangling"))
	symlink(t, "real", filepath.Join(dot, "in"))
	symlink(t, "loop", filepath.Join(dot, "loop"))
	if err := os.WriteFile(filepath.Join(dot, "real"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, ok := range map[string]bool{
		"real": true, "in": true, "absent": true,
		"out": false, "dangling": false, "loop": false,
	} {
		err := CheckProjectFile(project, ".mnemos/"+name)
		if (err == nil) != ok {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A yes is for the file it leads to, and only while it leads there.
	var waiting *Waiting
	if err := CheckProjectFile(project, ".mnemos/out"); !errors.As(err, &waiting) {
		t.Fatal(err)
	}
	if err := ConfirmFiles(project, []Waiting{*waiting}); err != nil {
		t.Fatal(err)
	}
	if err := CheckProjectFile(project, ".mnemos/out"); err != nil {
		t.Errorf("after a yes: %v", err)
	}
	_ = os.Remove(filepath.Join(dot, "out"))
	symlink(t, filepath.Join(outside, "other"), filepath.Join(dot, "out"))
	if CheckProjectFile(project, ".mnemos/out") == nil {
		t.Error("the yes followed the moved link")
	}
	// A project reached through a link of the person's goes on working.
	alias := filepath.Join(filepath.Dir(project), "alias")
	symlink(t, project, alias)
	if err := CheckProjectFile(alias, ".mnemos/real"); err != nil {
		t.Errorf("through a link to the project: %v", err)
	}
}

func TestWritingAProjectFileWritesThroughNoLink(t *testing.T) {
	project, outside := linkFarm(t)
	dot := filepath.Join(project, ".mnemos")
	notes := filepath.Join(outside, "notes")
	symlink(t, notes, filepath.Join(dot, "out"))
	symlink(t, filepath.Join(outside, "absent"), filepath.Join(dot, "dangling"))
	symlink(t, outside, filepath.Join(project, "folder"))
	for _, name := range []string{".mnemos/out", ".mnemos/dangling", "folder/notes", "folder/new"} {
		if err := WriteProjectFile(project, name, []byte("theirs\n"), 0o600); err == nil {
			t.Errorf("%s: written", name)
		}
	}
	if got, _ := os.ReadFile(notes); string(got) != "mine\n" {
		t.Errorf("notes read %q", got)
	}
	for _, absent := range []string{"absent", "new"} {
		if _, err := os.Lstat(filepath.Join(outside, absent)); err == nil {
			t.Errorf("%s was made outside", absent)
		}
	}
	// A link that stays in the project stays a link.
	symlink(t, "doc", filepath.Join(project, "alias"))
	if err := WriteProjectFile(project, "alias", []byte("text\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(project, "doc")); string(got) != "text\n" {
		t.Errorf("doc reads %q", got)
	}
	if info, err := os.Lstat(filepath.Join(project, "alias")); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link is gone: %v", err)
	}
}

// What was made here is remembered in the person's folder, by its content.
func TestMadeHere(t *testing.T) {
	project, _ := linkFarm(t)
	const secret = ".mnemos/jwt-secret"
	if err := os.WriteFile(filepath.Join(project, secret), []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	if MadeHere(project, secret, []byte("abc")) {
		t.Error("nothing was made yet")
	}
	if err := NoteMadeHere(project, secret, []byte("abc")); err != nil {
		t.Fatal(err)
	}
	if !MadeHere(project, secret, []byte("abc")) || MadeHere(project, secret, []byte("abd")) {
		t.Error("goes by the content")
	}
	if _, err := os.Stat(filepath.Join(project, ".mnemos", "trusted-projects.json")); err == nil {
		t.Error("the record is in the project")
	}
}
