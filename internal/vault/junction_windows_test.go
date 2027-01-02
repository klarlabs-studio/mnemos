package vault

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A junction takes no right to make, so on Windows it is what a vault is most
// likely to hold or be swapped for. Each test here is a link test of this
// package with a junction in the link's place.

func junction(t *testing.T, target, name string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", name, target).CombinedOutput(); err != nil { //nolint:gosec // G204: paths of the test
		t.Fatalf("mklink /J: %v: %s", err, out)
	}
}

func replaceWithJunction(t *testing.T, path, target string) {
	t.Helper()
	if err := os.Rename(path, path+".moved"); err != nil {
		t.Fatal(err)
	}
	junction(t, target, path)
}

func nothingPrivate(t *testing.T, got Scanned) {
	t.Helper()
	for _, f := range got.Files {
		if f.Revision == hashOf("PRIVATE") || strings.Contains(f.Path, "private") {
			t.Errorf("read outside the vault: %s", f.Path)
		}
	}
}

func TestScanDoesNotEnterAJunction(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	write(t, dir, "a.md", "a")
	write(t, outside, "private.md", "PRIVATE")
	junction(t, outside, filepath.Join(dir, "out"))
	junction(t, dir, filepath.Join(dir, "loop"))
	got, err := Scan(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	nothingPrivate(t, got)
	if want := "a.md"; strings.Join(paths(got.Files), " ") != want {
		t.Errorf("files = %v", paths(got.Files))
	}
	if len(got.Skipped) != 2 {
		t.Errorf("the junctions are not reported: %s", reasons(got.Skipped))
	}
}

func TestScanDoesNotFollowAJunctionSwappedIn(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	write(t, dir, "sub/a.md", "inside")
	write(t, outside, "private.md", "PRIVATE")
	done := false
	got, err := Scan(dir, Options{beforeOpen: func(rel string) {
		if !done && rel == "sub" {
			done = true
			replaceWithJunction(t, filepath.Join(dir, "sub"), outside)
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	nothingPrivate(t, got)
	if len(got.Skipped) == 0 {
		t.Error("the swapped path is not reported")
	}
}

func TestARootOrAParentSwappedForAJunctionIsNotFollowed(t *testing.T) {
	for name, swapParent := range map[string]bool{"the root": false, "a folder above it": true} {
		for when, opts := range map[string]func(swap func()) Options{
			"before it is opened": func(swap func()) Options { return Options{Resolved: true, beforeRoot: swap} },
			"while it is opened": func(swap func()) Options {
				done := false
				return Options{Resolved: true, beforePart: func(string) {
					if !done {
						done = true
						swap()
					}
				}}
			},
		} {
			t.Run(name+" "+when, func(t *testing.T) {
				outside, base := t.TempDir(), filepath.Join(t.TempDir(), "p")
				write(t, outside, "private.md", "PRIVATE")
				write(t, outside, "notes/private.md", "PRIVATE")
				write(t, base, "notes/a.md", "x")
				root, err := CheckRoot(filepath.Join(base, "notes"))
				if err != nil {
					t.Fatal(err)
				}
				at := root
				if swapParent {
					at = filepath.Dir(root)
				}
				got, err := Scan(root, opts(func() { replaceWithJunction(t, at, outside) }))
				if err == nil {
					nothingPrivate(t, got)
					t.Errorf("read %v", paths(got.Files))
				}
			})
		}
	}
}

func TestARootReplacedByAJunctionIsNotIndexed(t *testing.T) {
	dir, other := t.TempDir(), t.TempDir()
	write(t, dir, "n.md", "x")
	write(t, other, "private.md", "x")
	s, v := newVault(t, dir)
	index(t, s, v)
	replaceWithJunction(t, dir, other)
	if _, err := s.Index(v, Options{}); err == nil {
		t.Error("indexed the folder the junction leads to")
	}
}

func TestCheckRootRefusesAJunctionToHomeAndAbove(t *testing.T) {
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	for name, target := range map[string]string{"home": home, "above": filepath.Dir(home)} {
		link := filepath.Join(t.TempDir(), name)
		junction(t, target, link)
		if root, err := CheckRoot(link); err == nil {
			t.Errorf("a junction to %s is accepted as %s", name, root)
		}
	}
}

// A root that is a junction only while it is opened is not read either.
func TestARootAJunctionOnlyWhileItIsOpenedIsNotFollowed(t *testing.T) {
	outside, dir := t.TempDir(), filepath.Join(t.TempDir(), "notes")
	write(t, outside, "private.md", "PRIVATE")
	write(t, dir, "a.md", "x")
	root, err := CheckRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	restore := func() {
		_ = os.Remove(root)
		_ = os.Rename(root+".moved", root)
	}
	defer restore()
	got, err := Scan(root, Options{Resolved: true, beforeRoot: func() { replaceWithJunction(t, root, outside) }, afterRoot: restore})
	nothingPrivate(t, got)
	if err == nil {
		t.Errorf("read %v", paths(got.Files))
	}
}
