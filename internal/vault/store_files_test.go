package vault

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// An ID is part of the names of the files that are written and deleted.
func TestARegistryIDThatMnemosDidNotMakeIsRefused(t *testing.T) {
	for _, id := range []string{"../victim", "vlt_../../x", "", "vlt_0123456789abcde", "vlt_0123456789abcdeg", "vlt_0123456789ABCDEF"} {
		base := t.TempDir()
		s := Open(filepath.Join(base, "vaults"))
		write(t, base, "victim.db", "keep")
		write(t, base, "victim.record.json", "{}")
		reg, err := json.Marshal(registry{Vaults: []Vault{{ID: id, Name: "n", Root: base}}})
		if err != nil {
			t.Fatal(err)
		}
		write(t, base, "vaults/vaults.json", string(reg))
		if _, err := s.Find("n"); err == nil || !strings.Contains(err.Error(), "vault ID") {
			t.Errorf("%q: %v", id, err)
		}
		if err := s.Remove(Vault{ID: id, Name: "n", Root: base}); id != "" && err == nil {
			t.Errorf("%q: removed", id)
		}
		for _, kept := range []string{"victim.db", "victim.record.json"} {
			if _, err := os.Stat(filepath.Join(base, kept)); err != nil {
				t.Errorf("%q: %v", id, err)
			}
		}
	}
}

func replaceByLink(t *testing.T, path, target string) {
	t.Helper()
	if err := os.Rename(path, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Skip("no symbolic links here")
	}
}

func TestALinkedStoreFileIsNotFollowed(t *testing.T) {
	for _, which := range []string{"index", "registry", "record"} {
		t.Run(which, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, "a.md", "[[b]]")
			s, v := newVault(t, dir)
			index(t, s, v)
			path := map[string]string{"index": s.indexPath(v), "registry": s.registryPath(), "record": s.recordPath(v)}[which]
			outside := filepath.Join(t.TempDir(), "outside")
			replaceByLink(t, path, outside)
			before := read(t, outside)
			write(t, dir, "new.md", "x")
			if _, err := s.Index(v, Options{}); err == nil || !strings.Contains(err.Error(), "ordinary file") {
				t.Errorf("index: %v", err)
			}
			if which != "record" {
				if _, err := s.Check(v); err == nil && which == "index" {
					t.Error("checked through the link")
				}
			}
			if read(t, outside) != before {
				t.Error("written through the link")
			}
		})
	}
}

func TestALinkedLockFileCreatesNothingElsewhere(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.md", "x")
	s, v := newVault(t, dir)
	index(t, s, v)
	lock := filepath.Join(s.dir, v.ID+".lock")
	outside := filepath.Join(t.TempDir(), "made")
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, lock); err != nil {
		t.Skip("no symbolic links here")
	}
	if _, err := s.Index(v, Options{}); err == nil {
		t.Error("locked through the link")
	}
	if _, err := os.Lstat(outside); !os.IsNotExist(err) {
		t.Errorf("a file was made outside: %v", err)
	}
}

// A reference is a name or an ID; a name must not be able to stand for an ID.
func TestANameCannotStandForAnotherVaultsID(t *testing.T) {
	s := Open(filepath.Join(t.TempDir(), "vaults"))
	if _, err := s.Add(t.TempDir(), "vlt_0123456789abcdef"); err == nil {
		t.Error("a vault was named like an ID")
	}
	first, err := s.Add(t.TempDir(), "first")
	if err != nil {
		t.Fatal(err)
	}
	// Also in a registry written before the name was refused, the ID wins.
	second := Vault{ID: "vlt_0000000000000001", Name: "second", Root: t.TempDir()}
	named := Vault{ID: "vlt_0000000000000002", Name: second.ID, Root: t.TempDir()}
	if err := writeJSON(s.registryPath(), registry{Vaults: []Vault{first, named, second}}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Find(second.ID); err != nil || got.Name != "second" {
		t.Errorf("%v %v", got.Name, err)
	}
}
