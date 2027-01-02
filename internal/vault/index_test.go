package vault

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// fixture writes a made-up vault of 100 notes and two attachments: two people
// with one name, two files with equal content, links of every kind.
func fixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, "people/acme/Jo Doe.md", "---\ntype: Person\n---\nWorks on [[Project 1]].\n")
	write(t, dir, "people/globex/Jo Doe.md", "---\ntype: Person\n---\nKnows [[Project 2]].\n")
	write(t, dir, "copies/one.md", "same text\n")
	write(t, dir, "copies/two.md", "same text\n")
	write(t, dir, "files/chart.png", "png")
	write(t, dir, "files/plan.pdf", "pdf")
	write(t, dir, "meetings/m1.md", "# Kickoff\nWith [[Jo Doe]] and [[Nobody Yet]]. ![[chart.png]] [plan](../files/plan.pdf)\n`[[in code]]`\n")
	for i := 1; i <= 95; i++ {
		write(t, dir, fmt.Sprintf("projects/Project %d.md", i), fmt.Sprintf("See [[Project %d]] and [next](Project%%20%d.md#notes).\n", i%95+1, i%95+1))
	}
	return dir
}

func newVault(t *testing.T, dir string) (*Store, Vault) {
	t.Helper()
	s := Open(filepath.Join(t.TempDir(), "vaults"))
	v, err := s.Add(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	return s, v
}

func index(t *testing.T, s *Store, v Vault) Report {
	t.Helper()
	r, err := s.Index(v, Options{})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func ids(t *testing.T, s *Store, v Vault) map[string]string {
	t.Helper()
	list, err := s.Sources(v)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	seen := map[string]string{}
	for _, src := range list {
		if other, ok := seen[src.ID]; ok {
			t.Fatalf("%s and %s share an ID", other, src.Path)
		}
		seen[src.ID], out[src.Path] = src.Path, src.ID
	}
	return out
}

func links(t *testing.T, s *Store, v Vault, path string, back bool) []string {
	t.Helper()
	list, err := s.Links(v, path, back)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range list {
		out = append(out, fmt.Sprintf("%s:%d %s %s %s", l.Source, l.Line, l.Target, l.Status, l.Path))
	}
	return out
}

func move(t *testing.T, dir, from, to string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, to)), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, from), filepath.Join(dir, to)); err != nil {
		t.Fatal(err)
	}
}

func contents(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		out[p] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestIndexTheFixture(t *testing.T) {
	dir := fixture(t)
	before := contents(t, dir)
	s, v := newVault(t, dir)
	r := index(t, s, v)
	if len(r.Added) != 102 || len(r.Removed)+len(r.Changed) != 0 {
		t.Errorf("first run: %d added, %d changed, %d removed", len(r.Added), len(r.Changed), len(r.Removed))
	}
	first := ids(t, s, v)
	if first["people/acme/Jo Doe.md"] == first["people/globex/Jo Doe.md"] || first["copies/one.md"] == first["copies/two.md"] {
		t.Error("two files share an identity")
	}
	want := []string{
		"meetings/m1.md:2 Jo Doe ambiguous ",
		"meetings/m1.md:2 Nobody Yet unresolved ",
		"meetings/m1.md:2 chart.png explicit files/chart.png",
		"meetings/m1.md:2 ../files/plan.pdf explicit files/plan.pdf",
	}
	if got := links(t, s, v, "meetings/m1.md", false); !reflect.DeepEqual(got, want) {
		t.Errorf("links:\n%s", strings.Join(got, "\n"))
	}
	want = []string{
		"projects/Project 1.md:1 Project 2 explicit projects/Project 2.md",
		"projects/Project 1.md:1 Project 2.md explicit projects/Project 2.md",
		"people/globex/Jo Doe.md:4 Project 2 explicit projects/Project 2.md",
	}
	got := links(t, s, v, "projects/Project 2.md", true)
	sort.Strings(want)
	sorted := append([]string(nil), got...)
	sort.Strings(sorted)
	if !reflect.DeepEqual(sorted, want) || !reflect.DeepEqual(got, links(t, s, v, "projects/Project 2.md", true)) {
		t.Errorf("backlinks:\n%s", strings.Join(got, "\n"))
	}
	if r := index(t, s, v); len(r.Added)+len(r.Changed)+len(r.Removed) != 0 || r.Unchanged != 102 {
		t.Errorf("second run changed something: %+v", r)
	}
	if !reflect.DeepEqual(contents(t, dir), before) {
		t.Error("the source files changed")
	}
}

func TestIndexEditAddDelete(t *testing.T) {
	dir := fixture(t)
	s, v := newVault(t, dir)
	index(t, s, v)
	before := ids(t, s, v)
	write(t, dir, "copies/one.md", "edited\n")
	write(t, dir, "Nobody Yet.md", "now here\n")
	if err := os.Remove(filepath.Join(dir, "projects", "Project 2.md")); err != nil {
		t.Fatal(err)
	}
	r := index(t, s, v)
	if !reflect.DeepEqual(r.Changed, []string{"copies/one.md"}) || !reflect.DeepEqual(r.Added, []string{"Nobody Yet.md"}) || !reflect.DeepEqual(r.Removed, []string{"projects/Project 2.md"}) {
		t.Errorf("report: %+v", r)
	}
	if ids(t, s, v)["copies/one.md"] != before["copies/one.md"] {
		t.Error("an edit changed the ID")
	}
	got := strings.Join(links(t, s, v, "meetings/m1.md", false), "\n")
	if !strings.Contains(got, "Nobody Yet explicit Nobody Yet.md") {
		t.Errorf("the link did not resolve once its target appeared:\n%s", got)
	}
	for _, l := range links(t, s, v, "projects/Project 1.md", false) {
		if !strings.Contains(l, "unresolved") {
			t.Errorf("a link to a deleted note is still resolved: %s", l)
		}
	}
	// The file comes back, as after switching branches: the same source.
	write(t, dir, "projects/Project 2.md", "back\n")
	index(t, s, v)
	if ids(t, s, v)["projects/Project 2.md"] != before["projects/Project 2.md"] {
		t.Error("a file back at its path is another source")
	}
}

func TestRenameAndRebuild(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.md", "text a")
	write(t, dir, "b.md", "text b")
	write(t, dir, "tagged.md", "---\nid: t-1\n---\n")
	write(t, dir, "later.md", "no id yet")
	s, v := newVault(t, dir)
	index(t, s, v)
	first := ids(t, s, v)

	// Without an id or a recorded move, a rename is a new source.
	move(t, dir, "b.md", "c.md")
	index(t, s, v)
	if got := ids(t, s, v)["c.md"]; got == first["b.md"] {
		t.Error("equal content or a similar name gave an identity")
	}
	// Recorded afterwards, it keeps the old one.
	if _, err := s.Move(v, [][2]string{{"b.md", "c.md"}}); err != nil {
		t.Fatal(err)
	}
	// An explicit id moves with its file; an id gained in place keeps the ID.
	move(t, dir, "tagged.md", "sub/tagged.md")
	write(t, dir, "later.md", "---\nid: l-1\n---\nnow with id")
	// a.md moves, and a new a.md appears.
	move(t, dir, "a.md", "moved/a.md")
	write(t, dir, "a.md", "another a")
	if _, err := s.Move(v, [][2]string{{"a.md", "moved/a.md"}}); err != nil {
		t.Fatal(err)
	}
	index(t, s, v)
	now := ids(t, s, v)
	for path, old := range map[string]string{"c.md": "b.md", "sub/tagged.md": "tagged.md", "later.md": "later.md", "moved/a.md": "a.md"} {
		if now[path] != first[old] {
			t.Errorf("%s does not keep the ID of %s", path, old)
		}
	}
	if now["a.md"] == first["a.md"] {
		t.Error("the new a.md has the moved file's ID")
	}
	move(t, dir, "later.md", "sub/later.md")
	index(t, s, v)
	now = ids(t, s, v)
	if now["sub/later.md"] != first["later.md"] {
		t.Error("an id gained in place does not travel")
	}

	// The index is rebuilt from the files and the record.
	if err := os.Remove(s.indexPath(v)); err != nil {
		t.Fatal(err)
	}
	index(t, s, v)
	if got := ids(t, s, v); !reflect.DeepEqual(got, now) {
		t.Errorf("after a rebuild:\n%v\n%v", got, now)
	}
}

func TestSwapAndChainOfMoves(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "x.md", "x")
	write(t, dir, "y.md", "y")
	s, v := newVault(t, dir)
	index(t, s, v)
	first := ids(t, s, v)
	move(t, dir, "x.md", "tmp")
	move(t, dir, "y.md", "x.md")
	move(t, dir, "tmp", "y.md")
	if _, err := s.Move(v, [][2]string{{"x.md", "y.md"}, {"y.md", "x.md"}}); err != nil {
		t.Fatal(err)
	}
	index(t, s, v)
	now := ids(t, s, v)
	if now["x.md"] != first["y.md"] || now["y.md"] != first["x.md"] {
		t.Error("swap")
	}
	move(t, dir, "x.md", "one.md")
	if _, err := s.Move(v, [][2]string{{"x.md", "one.md"}}); err != nil {
		t.Fatal(err)
	}
	move(t, dir, "one.md", "two.md")
	if _, err := s.Move(v, [][2]string{{"one.md", "two.md"}}); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "x.md", "new x")
	write(t, dir, "one.md", "new one")
	index(t, s, v)
	now = ids(t, s, v)
	if now["two.md"] != first["y.md"] || now["x.md"] == first["y.md"] || now["x.md"] == first["x.md"] || now["one.md"] == first["y.md"] {
		t.Errorf("chain: %v", now)
	}
	if _, err := s.Move(v, [][2]string{{"never.md", "z.md"}}); err == nil {
		t.Error("a move of a path never indexed is accepted")
	}
}

func TestDuplicateIDsAndCaseClashes(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.md", "---\nid: same\n---\n")
	write(t, dir, "b.md", "---\nid: same\n---\n")
	s, v := newVault(t, dir)
	r := index(t, s, v)
	if !reflect.DeepEqual(r.DuplicateIDs, map[string][]string{"same": {"a.md", "b.md"}}) {
		t.Errorf("duplicates = %v", r.DuplicateIDs)
	}
	ids(t, s, v) // fails if shared
}

func TestTwoVaultsStayApart(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	write(t, a, "n.md", "[[only-b]]")
	write(t, b, "n.md", "x")
	write(t, b, "only-b.md", "x")
	s := Open(filepath.Join(t.TempDir(), "vaults"))
	va, err := s.Add(a, "a")
	if err != nil {
		t.Fatal(err)
	}
	vb, err := s.Add(b, "b")
	if err != nil {
		t.Fatal(err)
	}
	index(t, s, va)
	index(t, s, vb)
	if got := links(t, s, va, "n.md", false); len(got) != 1 || !strings.Contains(got[0], "unresolved") {
		t.Errorf("a link reached into the other vault: %v", got)
	}
	if ids(t, s, va)["n.md"] == ids(t, s, vb)["n.md"] {
		t.Error("two vaults share an ID")
	}
	if err := s.Remove(va); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.List(); len(list) != 1 || list[0].Name != "b" {
		t.Errorf("list = %v", list)
	}
	if _, err := os.Stat(filepath.Join(a, "n.md")); err != nil {
		t.Error("remove touched the files")
	}
}

func TestIndexFilesAreClosedToOthersAndHoldNoText(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "n.md", "UNIQUEBODYTEXT [[x]]")
	s, v := newVault(t, dir)
	index(t, s, v)
	if err := filepath.WalkDir(s.dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		want := os.FileMode(0o600)
		if d.IsDir() {
			want = 0o700
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != want { // Windows has no such modes
			t.Errorf("%s has mode %v", p, info.Mode().Perm())
		}
		if !d.IsDir() {
			if b, _ := os.ReadFile(p); strings.Contains(string(b), "UNIQUEBODYTEXT") {
				t.Errorf("%s holds note text", p)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSecondRunSaysOneIsRunning(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "n.md", "x")
	s, v := newVault(t, dir)
	var second error
	if _, err := s.Index(v, Options{beforeOpen: func(string) {
		_, second = s.Index(v, Options{})
	}}); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(second, ErrBusy) {
		t.Errorf("second run: %v", second)
	}
}

func TestAChangingFileKeepsItsLastState(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "n.md", "[[x]]")
	s, v := newVault(t, dir)
	index(t, s, v)
	before := ids(t, s, v)
	r, err := s.Index(v, Options{beforeRead: func(string) { write(t, dir, "n.md", "[[x]] and more text") }})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Removed) != 0 || len(r.Skipped) != 1 || !reflect.DeepEqual(ids(t, s, v), before) || len(links(t, s, v, "n.md", false)) != 1 {
		t.Errorf("report %+v", r)
	}
}

func TestReportIsJSON(t *testing.T) {
	if b, err := json.Marshal(Report{}); err != nil || !strings.Contains(string(b), `"unchanged":0`) {
		t.Errorf("%s %v", b, err)
	}
}

func TestARootReplacedByALinkIsNotFollowed(t *testing.T) {
	dir, other := t.TempDir(), t.TempDir()
	write(t, dir, "n.md", "x")
	write(t, other, "private.md", "x")
	s, v := newVault(t, dir)
	index(t, s, v)
	if err := os.Rename(dir, dir+".moved"); err != nil {
		t.Fatal(err)
	}
	symlink(t, other, dir)
	if _, err := s.Index(v, Options{}); err == nil {
		t.Error("indexed the folder the link points to")
	}
}
