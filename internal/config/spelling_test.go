package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A link that leaves the project and comes back, here under another spelling of
// the folder, is outside, and what it leads through afterwards is still followed:
// a later link that moves is noticed.
func TestALinkBackUnderAnotherSpelling(t *testing.T) {
	parent := RealPath(t.TempDir())
	folder := filepath.Join(parent, "repo")
	if err := os.MkdirAll(filepath.Join(folder, "one"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(folder, "two"), 0o700); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(parent, "Repo")
	if _, err := os.Stat(other); err != nil {
		t.Skip("names differ by case on this volume")
	}
	link := func(target, name string) {
		_ = os.Remove(filepath.Join(folder, name))
		if err := os.Symlink(target, filepath.Join(folder, name)); err != nil {
			t.Skip("no symlinks here")
		}
	}
	link(filepath.Join("..", "Repo", "b"), "a")
	link("one", "b")
	leads, within := Leads(filepath.Join(folder, "a"), folder)
	if within || leads != filepath.Join(folder, "one") {
		t.Errorf("leads to %q, within %v", leads, within)
	}
	link("two", "b")
	if after := LeadsTo(filepath.Join(folder, "a"), folder); after == leads {
		t.Errorf("the link moved and it still leads to %q", after)
	}
	// The same folder spelled otherwise, written and not through a link, is inside.
	if !inside(filepath.Join(other, "one"), folder) {
		t.Error("another spelling of the folder counts as outside")
	}
}

// Leaving and coming back by the exact name counts as leaving too.
func TestALinkThatLeavesIsOutside(t *testing.T) {
	folder := filepath.Join(RealPath(t.TempDir()), "repo")
	if err := os.MkdirAll(filepath.Join(folder, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "repo", "x"), filepath.Join(folder, "a")); err != nil {
		t.Skip("no symlinks here")
	}
	if inside(filepath.Join(folder, "a"), folder) {
		t.Error("a link out and back counts as inside")
	}
}

// Only a name that spells the folder's own is looked at beside it, and where the
// volume tells them apart it is another folder.
func TestAnotherSpellingIsAskedOfTheVolume(t *testing.T) {
	standIn(t, "darwin", "/work/proj")
	var asked []string
	host.sameFile = func(a, b string) bool { asked = append(asked, a+" "+b); return false }
	for _, path := range []string{"/work/Proj/a", "/work/other/a", "/Work/proj/a"} {
		if inside(path, "/work/proj") {
			t.Errorf("%s counts as inside", path)
		}
	}
	// The names are asked of the volume with the host's separator.
	if got := filepath.ToSlash(strings.Join(asked, ", ")); got != "/work/Proj /work/proj, /Work /work" {
		t.Errorf("asked %q", got)
	}
}
