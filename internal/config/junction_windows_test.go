package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// junction makes a directory junction, which takes no privilege.
func junction(t *testing.T, target, name string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", name, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v: %s", err, out)
	}
}

func TestAJunctionThatLeadsOutIsOutside(t *testing.T) {
	project, outside := linkFarm(t)
	t.Setenv("USERPROFILE", filepath.Dir(project))
	junction(t, outside, filepath.Join(project, "out"))
	if err := os.Mkdir(filepath.Join(project, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	junction(t, filepath.Join(project, "sub"), filepath.Join(project, "in"))

	if !inside(filepath.Join(project, "in", "a.db"), project) {
		t.Error("a junction that stays in the project counts as outside")
	}
	for _, path := range []string{filepath.Join(project, "out", "a.db"), filepath.Join(project, "out")} {
		if inside(path, project) {
			t.Errorf("%s counts as inside", path)
		}
		if !waits("MNEMOS_AXI_EVIDENCE_LOG", path, project) {
			t.Errorf("the evidence log at %s does not wait", path)
		}
	}
	if CheckProjectFile(project, "out/notes") == nil {
		t.Error("a file behind the junction is used")
	}
	if err := WriteProjectFile(project, "out/new", []byte("x"), 0o600); err == nil {
		t.Error("written through the junction")
	}
	if _, err := os.Stat(filepath.Join(outside, "new")); err == nil {
		t.Error("a file landed outside")
	}
	if got := RealPath(filepath.Join(project, "out")); got != RealPath(outside) {
		t.Errorf("RealPath gives %s", got)
	}
}

// A `.mnemos` that is a junction out of the project waits like any link.
func TestAJunctionForTheMnemosFolderWaits(t *testing.T) {
	project, outside := linkFarm(t)
	t.Setenv("USERPROFILE", filepath.Dir(project))
	dot := filepath.Join(project, ".mnemos")
	if err := os.Remove(dot); err != nil {
		t.Fatal(err)
	}
	junction(t, outside, dot)
	if !HasProject(project) {
		t.Error("the project is not seen")
	}
	if CheckProjectBrain(project) == nil {
		t.Error("its database is used")
	}
}
