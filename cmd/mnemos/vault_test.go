package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"go.klarlabs.de/mnemos/internal/testhome"
)

func vaultOut(t *testing.T, f Flags, args ...string) (string, error) {
	t.Helper()
	var b bytes.Buffer
	err := runVault(args, f, &b)
	return b.String(), err
}

func TestVaultCommands(t *testing.T) {
	home := t.TempDir()
	testhome.Set(t, home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	dir := filepath.Join(home, "notes")
	// Windows forbids control characters in file names; the link text still
	// has them there.
	evil := "evil\x1b[2J.md"
	if runtime.GOOS == "windows" {
		evil = "evil.md"
	}
	for name, body := range map[string]string{
		"a.md":       "[[b]] [[c]]\n",
		"b.md":       "x\n",
		evil:         "[[\x1b0;title\x07]]\n",
		".secret.md": "x\n",
	} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	human, machine := Flags{Human: true}, Flags{JSON: true}
	run := func(f Flags, want []string, args ...string) string {
		t.Helper()
		out, err := vaultOut(t, f, args...)
		if err != nil {
			t.Fatalf("vault %v: %v", args, err)
		}
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("vault %v lacks %q:\n%s", args, w, out)
			}
		}
		if f.Human && strings.ContainsAny(out, "\x1b\x07") {
			t.Errorf("vault %v writes control characters to the terminal: %q", args, out)
		}
		if f.JSON && !json.Valid([]byte(out)) {
			t.Errorf("vault %v: not JSON: %s", args, out)
		}
		return out
	}

	run(human, []string{"3 to index", ".secret.md", "hidden"}, "inspect", dir)
	if _, err := os.Stat(filepath.Join(home, "data", "mnemos", "vaults")); !os.IsNotExist(err) {
		t.Error("inspect wrote something")
	}
	run(human, []string{"notes"}, "add", dir)
	run(human, []string{"notes", dir}, "list")
	run(human, []string{"3 added"}, "index")
	run(human, []string{"b.md", "unresolved"}, "links", "a.md")
	run(human, []string{"a.md:1"}, "links", "b.md", "--backlinks")
	run(human, []string{"unresolved", `\x1b`}, "check")
	if out := run(machine, []string{`"status":"unresolved"`}, "check"); !strings.Contains(out, `\u001b`) {
		t.Errorf("JSON does not keep the characters whole: %s", out)
	}
	if err := os.Rename(filepath.Join(dir, "b.md"), filepath.Join(dir, "d.md")); err != nil {
		t.Fatal(err)
	}
	run(human, []string{"d.md"}, "move", "b.md", "d.md")
	run(machine, []string{`"path":"d.md"`}, "index", "--vault", "notes")
	for _, args := range [][]string{{}, {"nonsense"}, {"add"}, {"add", home}, {"links"}, {"move", "a.md"}, {"index", "--vault", "none"}, {"list", "--typo"}, {"remove", ""}, {"index", ""}, {"check", "--vault", ""}} {
		if _, err := vaultOut(t, human, args...); err == nil {
			t.Errorf("vault %v was accepted", args)
		}
	}
	run(human, []string{"removed"}, "remove", "notes")

}

// The other commands look for a local model before they run; vault never does.
func TestVaultUsesNoModel(t *testing.T) {
	if probesModel([]string{"vault", "index"}) || !probesModel([]string{"query", "x"}) {
		t.Error("probesModel")
	}
}

func TestVaultWikiLinksWithoutCase(t *testing.T) {
	home := t.TempDir()
	testhome.Set(t, home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	dir := filepath.Join(home, "notes")
	for name, body := range map[string]string{
		"start.md":             "[[WÖRT]] [[plants/WÖRT#Leaves|this plant]] [[MOSs]] [[missing]]\n",
		"plants/wo\u0308rt.md": "# Leaves\n",
		"plants/moss.md":       "Moss\n",
		"woods/Moss.md":        "Moss\n",
	} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(f Flags, args ...string) string {
		t.Helper()
		out, err := vaultOut(t, f, args...)
		if err != nil {
			t.Fatalf("vault %v: %v", args, err)
		}
		return out
	}
	human, machine := Flags{Human: true}, Flags{JSON: true}
	run(human, "add", dir)
	run(human, "index")
	if out := run(human, "links", "start.md"); strings.Count(out, "matched without case") != 2 {
		t.Errorf("outgoing links should mark both matches without case:\n%s", out)
	}
	if out := run(human, "links", "plants/wört.md", "--backlinks"); strings.Count(out, "matched without case") != 2 {
		t.Errorf("backlinks should mark both matches without case:\n%s", out)
	}
	if out := run(human, "check"); !strings.Contains(out, "1 unresolved, 1 ambiguous links") ||
		!strings.Contains(out, "plants/moss.md, woods/Moss.md") {
		t.Errorf("check should list only the missing and ambiguous links:\n%s", out)
	}
	out := run(machine, "links", "plants/wört.md", "--backlinks")
	var got struct {
		Links []struct {
			Status          string
			Path            string
			Anchor          string
			Label           string
			CaseInsensitive bool `json:"case_insensitive"`
		}
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Links) != 2 {
		t.Fatalf("want two backlinks, got %s", out)
	}
	for _, link := range got.Links {
		if link.Status != "explicit" || link.Path != "plants/wört.md" || !link.CaseInsensitive {
			t.Errorf("wrong backlink: %+v", link)
		}
	}
	if link := got.Links[1]; link.Anchor != "Leaves" || link.Label != "this plant" {
		t.Errorf("heading or alias was lost: %+v", link)
	}
}

func TestVaultDryRunWritesNothing(t *testing.T) {
	home := t.TempDir()
	testhome.Set(t, home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	dir := filepath.Join(home, "notes")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	dry := Flags{Human: true, DryRun: true}
	if _, err := vaultOut(t, dry, "add", dir); err == nil {
		t.Error("add --dry-run was accepted")
	}
	if _, err := vaultOut(t, Flags{Human: true}, "add", dir); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"index"}, {"move", "a.md", "b.md"}, {"remove", "notes"}} {
		if _, err := vaultOut(t, dry, args...); err == nil {
			t.Errorf("%v --dry-run was accepted", args)
		}
	}
	if out, err := vaultOut(t, dry, "list"); err != nil || !strings.Contains(out, "notes") {
		t.Errorf("list --dry-run: %v %s", err, out)
	}
}

type full struct{}

func (full) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestVaultOutputAndArguments(t *testing.T) {
	home := t.TempDir()
	testhome.Set(t, home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	dir := filepath.Join(home, "notes")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, "linked")
	if err := os.Symlink(dir, link); err != nil {
		t.Logf("no symbolic links here, that case is not run: %v", err)
	} else if out, err := vaultOut(t, Flags{Human: true}, "inspect", link); err != nil || !strings.Contains(out, real) {
		t.Errorf("inspect does not say which folder it read: %v %s", err, out)
	}
	for _, f := range []Flags{{Human: true}, {JSON: true}} {
		if err := runVault([]string{"inspect", dir}, f, full{}); err == nil {
			t.Error("a failed write was reported as success")
		}
	}
	if _, err := vaultOut(t, Flags{Human: true}, "add", dir); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"links", "a.md", "--vault", "other", "--vault", "notes"}, {"index", "notes", "--vault", "other"}, {"check", "notes", "--vault", "other"}, {"index", "--name", "missing"}, {"index", "--backlinks"}, {"list", "--vault", "x"}, {"add", dir, "--vault", "x"}, {"remove", "notes", "--name", "x"}} {
		if _, err := vaultOut(t, Flags{Human: true}, args...); err == nil || (!strings.Contains(err.Error(), "flag") && !strings.Contains(err.Error(), "not both") && !strings.Contains(err.Error(), "twice")) {
			t.Errorf("%v: %v", args, err)
		}
	}
	for _, args := range [][]string{{"links", "a.md", "--vault", "--backlinks"}, {"add", dir, "--name", "--vault"}} {
		if _, err := vaultOut(t, Flags{Human: true}, args...); err == nil || !strings.Contains(err.Error(), "flag") {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestVaultInclude(t *testing.T) {
	home := t.TempDir()
	testhome.Set(t, home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	dir := filepath.Join(home, "notes")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "passwords.md"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	human := Flags{Human: true}
	run := func(want string, args ...string) {
		t.Helper()
		out, err := vaultOut(t, human, args...)
		if err != nil || !strings.Contains(out, want) {
			t.Fatalf("vault %v: %v\n%s", args, err, out)
		}
	}
	registry := filepath.Join(home, "data", "mnemos", "vaults", "vaults.json")
	if err := os.MkdirAll(filepath.Dir(registry), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(registry, []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Looking at a folder needs no registry; that it cannot be read is said.
	run("cannot be read", "inspect", dir)
	if err := os.Remove(registry); err != nil {
		t.Fatal(err)
	}
	run("notes", "add", dir)
	run("passwords.md (secret_name)", "index")
	if _, err := vaultOut(t, Flags{DryRun: true}, "include", "passwords.md"); err == nil {
		t.Error("a dry run writes nothing")
	}
	run("passwords.md", "include", "passwords.md")
	run("let in by name: passwords.md", "list")
	run("1 to index", "inspect", dir)
	// Where capitals do not tell folders apart, it is the same folder.
	other := filepath.Join(home, "NOTES")
	if _, err := os.Stat(other); err == nil {
		run("1 to index", "inspect", other)
	}
	run("1 added", "index")
	// A vault whose folder is now a link lends its exceptions to nothing.
	moved := filepath.Join(home, "moved")
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, dir); err == nil {
		run("0 to index", "inspect", moved)
		if err := os.Remove(dir); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Rename(moved, dir); err != nil {
		t.Fatal(err)
	}
	// The same when a folder above the vault became a link.
	deep := filepath.Join(home, "above", "deep")
	if err := os.MkdirAll(deep, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deep, "passwords.md"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("deep", "add", deep)
	run("passwords.md", "include", "passwords.md", "--vault", "deep")
	elsewhere := filepath.Join(home, "elsewhere")
	if err := os.Rename(filepath.Join(home, "above"), elsewhere); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(home, "above")); err == nil {
		run("0 to index", "inspect", filepath.Join(elsewhere, "deep"))
	}
	run("removed", "remove", "deep")
	run("passwords.md", "include", "passwords.md", "--remove")
	run("1 removed", "index")
	if _, err := vaultOut(t, human, "index", "--remove"); err == nil {
		t.Error("--remove belongs to include")
	}
}
