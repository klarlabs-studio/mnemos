package vault

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The result of a scan must not hold the notes: a vault of any size is read.
func TestAScanDoesNotKeepTheNotes(t *testing.T) {
	dir := t.TempDir()
	for i := range heldNotes {
		write(t, dir, strconv.Itoa(i)+".md", "---\nid: n"+strconv.Itoa(i)+"\n---\n# T\n[[a|label]] [b](c.md#d)\n"+strings.Repeat(strings.Repeat("text ", 40)+"\n", 5_000))
	}
	live := func() uint64 {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	before := live()
	got, err := Scan(dir, Options{Parse: true})
	if err != nil {
		t.Fatal(err)
	}
	held := int64(live()-before) >> 20
	if len(got.Files) != heldNotes || len(got.Files[0].Parsed.Links) != 2 {
		t.Fatalf("%d files", len(got.Files))
	}
	if held > 8 {
		t.Errorf("the result holds %d MiB of %d MiB of notes", held, heldNotes)
	}
	runtime.KeepAlive(got)
}

func TestANoteThatGrowsAfterTheCheckIsStillBounded(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.md", "small")
	got, err := Scan(dir, Options{beforeOpen: func(rel string) {
		if rel == "a.md" {
			write(t, dir, "a.md", strings.Repeat("a", MaxNoteSize+1))
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Files) != 0 || reasons(got.Skipped) != "a.md=too_large" {
		t.Errorf("%v %v", paths(got.Files), got.Skipped)
	}
}

func TestOneNoteThatBreaksTheParserIsSkipped(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.md", "[[b]]")
	write(t, dir, "b.md", "---\nid: B\n---\n[[a]]")
	s, v := newVault(t, dir)
	index(t, s, v)
	first := ids(t, s, v)
	write(t, dir, "b.md", "boom")
	write(t, dir, "c.md", "boom")
	write(t, dir, "d.md", "fine")
	r, err := s.Index(v, Options{parse: func(body []byte) Note {
		if string(body) == "boom" {
			panic("parser bug")
		}
		return ParseNote(body)
	}})
	if err != nil {
		t.Fatal(err)
	}
	if reasons(r.Skipped) != "b.md=unparsable c.md=unparsable" || len(r.Removed) != 0 {
		t.Errorf("skipped %v removed %v", r.Skipped, r.Removed)
	}
	now := ids(t, s, v)
	if now["b.md"] != first["b.md"] || now["d.md"] == "" || now["c.md"] != "" {
		t.Errorf("ids %v", now)
	}
	if links, err := s.Links(v, "b.md", false); err != nil || len(links) != 1 {
		t.Errorf("b.md lost what was indexed before: %v %v", links, err)
	}
}

func read(t *testing.T, p string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Clean(p))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func sqlDo(t *testing.T, s *Store, v Vault, statements ...string) {
	t.Helper()
	db, err := s.db(v)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, q := range statements {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
}

func userVersion(t *testing.T, s *Store, v Vault) (n int) {
	t.Helper()
	db, err := s.db(v)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAnIndexOfAnotherVersionIsBuiltAgain(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.md", "[[b]]")
	write(t, dir, "b.md", "---\nid: B\n---\n")
	s, v := newVault(t, dir)
	index(t, s, v)
	first, rec := ids(t, s, v), read(t, s.recordPath(v))
	if userVersion(t, s, v) != indexVersion || !strings.Contains(rec, `"version": 1`) {
		t.Fatalf("versions not written: %d %s", userVersion(t, s, v), rec)
	}
	other := []string{`DROP TABLE links`, `DROP TABLE sources`, `CREATE TABLE sources (something TEXT)`, `PRAGMA user_version = 99`}
	for name, use := range map[string]func() error{
		"links": func() error {
			got, err := s.Links(v, "a.md", false)
			if err == nil && len(got) != 1 {
				t.Errorf("links: %v", got)
			}
			return err
		},
		"check": func() error { _, err := s.Check(v); return err },
		"index": func() error { _, err := s.Index(v, Options{}); return err },
	} {
		sqlDo(t, s, v, other...)
		if err := use(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if userVersion(t, s, v) != indexVersion || read(t, s.recordPath(v)) != rec || ids(t, s, v)["a.md"] != first["a.md"] {
			t.Errorf("%s: not rebuilt, or the record changed", name)
		}
	}
}

func TestARecordOfANewerVersionIsLeftAlone(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.md", "x")
	s, v := newVault(t, dir)
	index(t, s, v)
	newer := `{"version": 2, "paths": {}, "something_new": true}`
	if err := os.WriteFile(s.recordPath(v), []byte(newer), 0o600); err != nil {
		t.Fatal(err)
	}
	before := read(t, s.indexPath(v))
	write(t, dir, "b.md", "x")
	_, errIndex := s.Index(v, Options{})
	_, errMove := s.Move(v, [][2]string{{"a.md", "c.md"}})
	for _, err := range []error{errIndex, errMove} {
		if err == nil || !strings.Contains(err.Error(), "newer") {
			t.Errorf("err = %v", err)
		}
	}
	if read(t, s.recordPath(v)) != newer || read(t, s.indexPath(v)) != before {
		t.Error("something was written")
	}
	// One without a version was written before there was one.
	if err := os.WriteFile(s.recordPath(v), []byte(`{"paths": {}, "explicit": {}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	index(t, s, v)
}

// An index run follows a note by its id:; recording the move afterwards is not
// an error, and does not stop the other pairs.
func TestAMoveTheIDAlreadyFollowed(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.md", "---\nid: A\n---\n")
	write(t, dir, "b.md", "x")
	s, v := newVault(t, dir)
	index(t, s, v)
	first := ids(t, s, v)
	move(t, dir, "a.md", "a2.md")
	index(t, s, v)
	move(t, dir, "b.md", "b2.md")
	already, err := s.Move(v, [][2]string{{"a.md", "a2.md"}, {"b.md", "b2.md"}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(already, [][2]string{{"a.md", "a2.md"}}) {
		t.Errorf("already = %v", already)
	}
	index(t, s, v)
	now := ids(t, s, v)
	if now["a2.md"] != first["a.md"] || now["b2.md"] != first["b.md"] {
		t.Errorf("ids %v", now)
	}
	if _, err := s.Move(v, [][2]string{{"never.md", "b2.md"}}); err == nil {
		t.Error("moved a path that was never indexed")
	}
}

func TestARootSwappedForALinkBeforeItIsOpened(t *testing.T) {
	outside := t.TempDir()
	write(t, outside, "private.md", "x")
	dir := filepath.Join(t.TempDir(), "notes")
	write(t, dir, "a.md", "x")
	root, err := CheckRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	for name, swapBack := range map[string]bool{"left swapped": false, "swapped back": true} {
		t.Run(name, func(t *testing.T) {
			restore := func() {
				_ = os.Remove(root)
				_ = os.Rename(root+".moved", root)
			}
			// Before the scan: a test that skips inside it puts the folder back too.
			defer restore()
			got, err := Scan(root, Options{
				beforeRoot: func() {
					if err := os.Rename(root, root+".moved"); err != nil {
						t.Fatal(err)
					}
					symlink(t, outside, root)
				},
				afterRoot: func() {
					if swapBack {
						restore()
					}
				},
			})
			if err == nil {
				t.Errorf("read %v", paths(got.Files))
			}
		})
	}
}

// A reader that started before a remove must not leave an index behind.
func TestAReaderRacingRemoveLeavesNothing(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.md", "[[x]]")
	s, v := newVault(t, dir)
	index(t, s, v)
	s.opening = func() {
		s.opening = nil
		if err := s.Remove(v); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Check(v); err == nil {
		t.Error("checked a removed vault")
	}
	if left, _ := filepath.Glob(filepath.Join(s.dir, v.ID+".[dr]*")); len(left) != 0 {
		t.Errorf("left: %v", left)
	}
}

// Folder names may hold what a database address would read as its own syntax.
func TestAStoreInAFolderWithOddCharacters(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.md", "[[x]]")
	odd := "a ?b#c %41&d"
	if runtime.GOOS == "windows" {
		odd = "a b#c %41&d" // no "?" in a name there
	}
	s := Open(filepath.Join(t.TempDir(), odd, "vaults"))
	v, err := s.Add(dir, "v")
	if err != nil {
		t.Fatal(err)
	}
	index(t, s, v)
	if got, err := s.Links(v, "a.md", false); err != nil || len(got) != 1 {
		t.Errorf("%v %v", got, err)
	}
	if _, err := os.Stat(s.indexPath(v)); err != nil {
		t.Error(err)
	}
}

func TestADryReadBuildsNothing(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.md", "[[x]]")
	s, v := newVault(t, dir)
	index(t, s, v)
	sqlDo(t, s, v, `PRAGMA user_version = 99`)
	before, rec := read(t, s.indexPath(v)), read(t, s.recordPath(v))
	s.DryRun = true
	_, errLinks := s.Links(v, "a.md", false)
	_, errCheck := s.Check(v)
	for _, err := range []error{errLinks, errCheck} {
		if err == nil || !strings.Contains(err.Error(), "dry-run") {
			t.Errorf("err = %v", err)
		}
	}
	if read(t, s.indexPath(v)) != before || read(t, s.recordPath(v)) != rec {
		t.Error("a dry run wrote")
	}
}

func TestAParentSwappedForALinkIsNotFollowed(t *testing.T) {
	outside := t.TempDir()
	write(t, outside, "notes/private.md", "x")
	parent := filepath.Join(t.TempDir(), "p")
	write(t, parent, "notes/a.md", "x")
	root, err := CheckRoot(filepath.Join(parent, "notes"))
	if err != nil {
		t.Fatal(err)
	}
	parent = filepath.Dir(root)
	got, err := Scan(root, Options{Resolved: true, beforeRoot: func() {
		if err := os.Rename(parent, parent+".moved"); err != nil {
			t.Fatal(err)
		}
		symlink(t, outside, parent)
	}})
	if err == nil {
		t.Errorf("read %v", paths(got.Files))
	}
}

func TestCheckShowsOneRun(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.md", "[[gone]]")
	s, v := newVault(t, dir)
	index(t, s, v)
	index(t, s, v)
	done := make(chan error, 1)
	s.between = func() {
		write(t, dir, "a.md", "no links")
		write(t, dir, "new.md", "x")
		go func() { _, err := s.Index(v, Options{}); done <- err }()
		time.Sleep(500 * time.Millisecond)
	}
	got, err := s.Check(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Errorf("the run that waited: %v", err)
	}
	if len(got.Unresolved) != 1 || len(got.Report.Added) != 0 {
		t.Errorf("findings of one run with the report of another: %d unresolved, added %v", len(got.Unresolved), got.Report.Added)
	}
}

func TestARemoveThatCannotBeRecordedDeletesNothing(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.md", "x")
	s, v := newVault(t, dir)
	index(t, s, v)
	rec := read(t, s.recordPath(v))
	s.failRegistry = errors.New("disk full")
	if err := s.Remove(v); err == nil {
		t.Fatal("removed")
	}
	if read(t, s.recordPath(v)) != rec {
		t.Error("the record is gone")
	}
}

func TestOnlyAFollowedMoveNeedsNoRecording(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.md", "---\nid: A\n---\n")
	write(t, dir, "other.md", "---\nid: O\n---\n")
	s, v := newVault(t, dir)
	index(t, s, v)
	move(t, dir, "a.md", "a2.md")
	index(t, s, v)
	for _, pair := range [][2]string{{"typo.md", "a2.md"}, {"a.md", "other.md"}} {
		if _, err := s.Move(v, [][2]string{pair}); err == nil {
			t.Errorf("%v was accepted", pair)
		}
	}
	if already, err := s.Move(v, [][2]string{{"a.md", "a2.md"}}); err != nil || len(already) != 1 {
		t.Errorf("%v %v", already, err)
	}
}

func TestAnUnreadableHeaderKeepsItsIDFromAnotherNote(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "z.md", "---\nid: A\n---\n")
	s, v := newVault(t, dir)
	index(t, s, v)
	first := ids(t, s, v)["z.md"]
	write(t, dir, "z.md", "---\ntitle: Re: plan\nid: A\n---\n")
	write(t, dir, "a.md", "---\nid: A\n---\n")
	index(t, s, v)
	if got := ids(t, s, v); got["z.md"] != first || got["a.md"] == first {
		t.Fatalf("a took the ID: %v", got)
	}
	if err := os.Remove(filepath.Join(dir, "a.md")); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "z.md", "---\nid: A\n---\n")
	move(t, dir, "z.md", "renamed.md")
	index(t, s, v)
	if ids(t, s, v)["renamed.md"] != first {
		t.Error("the id: no longer leads to the note")
	}
}

func TestEscapedBracketsAreNotLinks(t *testing.T) {
	for body, want := range map[string][]string{
		`\[[no]] [[yes]]`:         {"yes"},
		`\\[[yes]]`:               {"yes"}, // an escaped backslash
		`\[no](a.md) [yes](b.md)`: {"b.md"},
		`\![yes](c.md)`:           {"c.md"},
	} {
		if got := targets(ParseNote([]byte(body))); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %v, want %v", body, got, want)
		}
	}
}

// An ancestor swapped between its check and its open is refused, so no timing
// of further swaps can make a later check agree with the wrong tree.
func TestAnAncestorSwappedWhileItIsOpened(t *testing.T) {
	outside := t.TempDir()
	write(t, outside, "notes/private.md", "x")
	base := filepath.Join(t.TempDir(), "p")
	write(t, base, "notes/a.md", "x")
	root, err := CheckRoot(filepath.Join(base, "notes"))
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Dir(root)
	restore := func() {
		_ = os.Remove(parent)
		_ = os.Rename(parent+".moved", parent)
	}
	defer restore()
	got, err := Scan(root, Options{Resolved: true, beforePart: func(part string) {
		if part == parent {
			if err := os.Rename(parent, parent+".moved"); err != nil {
				t.Fatal(err)
			}
			symlink(t, outside, parent)
		}
	}})
	if err == nil {
		t.Errorf("read %v", paths(got.Files))
	}
}

// Below a folder that cannot be listed a swap cannot be seen, so such a path
// is refused, when the vault is added.
func TestAnAncestorThatCannotBeListed(t *testing.T) {
	base := filepath.Join(t.TempDir(), "closed")
	write(t, base, "notes/a.md", "x")
	if err := os.Chmod(base, 0o100); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(base, 0o700) }) //nolint:gosec // the test's own folder
	if f, err := os.Open(base); err == nil {
		_ = f.Close()
		t.Skip("this user can list it anyway")
	}
	notes := filepath.Join(base, "notes")
	_, errScan := Scan(notes, Options{})
	_, errAdd := Open(filepath.Join(t.TempDir(), "vaults")).Add(notes, "n")
	for _, err := range []error{errScan, errAdd} {
		if err == nil || !strings.Contains(err.Error(), "cannot be listed") {
			t.Errorf("err = %v", err)
		}
	}
}

func TestLinksShowsOneRun(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.md", "[[b]]")
	write(t, dir, "b.md", "x")
	s, v := newVault(t, dir)
	index(t, s, v)
	done := make(chan error, 1)
	s.between = func() {
		if err := os.Remove(filepath.Join(dir, "a.md")); err != nil {
			t.Fatal(err)
		}
		go func() { _, err := s.Index(v, Options{}); done <- err }()
		time.Sleep(500 * time.Millisecond)
	}
	got, err := s.Links(v, "a.md", false)
	if err != nil || len(got) != 1 {
		t.Errorf("the note was found and then had no links: %v %v", got, err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(parseLimit):
		t.Error("no run was started")
	}
}

func TestNestedParenthesesInADestination(t *testing.T) {
	got := targets(ParseNote([]byte("[n](Plan(foo(bar)).md) [m](a(b(c(d)))).md)\n")))
	if len(got) == 0 || got[0] != "Plan(foo(bar)).md" {
		t.Errorf("targets = %q", got)
	}
}

func TestAFailedSaveKeepsTheRecord(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "z.md", "---\nid: A\n---\n")
	s, v := newVault(t, dir)
	index(t, s, v)
	rec := read(t, s.recordPath(v))
	write(t, dir, "z.md", "no id now")
	s.failSave = errors.New("disk full")
	if _, err := s.Index(v, Options{}); err == nil {
		t.Fatal("saved")
	}
	if got := read(t, s.recordPath(v)); got != rec {
		t.Errorf("the record ran ahead of the index:\n%s", got)
	}
}

// Hard-wrapped notes break a link's label over lines.
func TestALabelOverTwoLines(t *testing.T) {
	body := "é see [the long\nname](a.md) and [[b]]\n\n[not\n\na link](c.md)\n[x](d.md)\n"
	links := ParseNote([]byte(body)).Links
	var got []string
	for _, l := range links {
		got = append(got, fmt.Sprintf("%s@%d:%d", l.Target, l.Line, l.Column))
		if body[l.Offset:l.Offset+len(l.Raw)] != l.Raw {
			t.Errorf("offset of %s", l.Target)
		}
	}
	if want := []string{"a.md@1:7", "b@2:17", "d.md@7:1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
}

func TestIndexReturnsTheSourcesOfItsOwnRun(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.md", "x")
	s, v := newVault(t, dir)
	r := index(t, s, v)
	if len(r.Sources) != 1 || r.Sources[0].Path != "a.md" || r.Sources[0].ID == "" {
		t.Errorf("sources = %+v", r.Sources)
	}
}

func TestARemoveThatCannotDeleteCanBeRetried(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.md", "x")
	s, v := newVault(t, dir)
	index(t, s, v)
	// A folder that is not empty in the record's place cannot be removed.
	if err := os.Remove(s.recordPath(v)); err != nil {
		t.Fatal(err)
	}
	write(t, s.recordPath(v), "keep", "x")
	if err := s.Remove(v); err == nil {
		t.Fatal("removed")
	}
	if _, err := s.Find(v.Name); err != nil {
		t.Errorf("cannot be removed again: %v", err)
	}
}

func TestEscapesInADestination(t *testing.T) {
	got := targets(ParseNote([]byte(`[n](draft\).md) [m](a\(b.md) [k](c\d.md)` + "\n")))
	if want := []string{"draft).md", "a(b.md", `c\d.md`}; !reflect.DeepEqual(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}

func TestARefusedAddWritesNothing(t *testing.T) {
	dir := t.TempDir()
	s := Open(filepath.Join(dir, "data", "vaults"))
	if _, err := s.Add(dir, "x"); err == nil {
		t.Fatal("added a folder that holds the store")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("written into the folder: %v %v", entries, err)
	}
}

func TestAnAmbiguousLinkKeepsAFewCandidates(t *testing.T) {
	var files []string
	for i := range 100 {
		files = append(files, strconv.Itoa(i+100)+"/n.md")
	}
	r := NewTargets(files).Resolve("x.md", Link{Target: "n", Wiki: true})
	if r.Status != Ambiguous || len(r.Candidates) != maxCandidates || r.More != 100-maxCandidates {
		t.Errorf("%d candidates, %d more", len(r.Candidates), r.More)
	}
}

func TestALinkedStoreFolderKeepsItsPermissions(t *testing.T) {
	shared := t.TempDir()
	if err := os.Chmod(shared, 0o750); err != nil { //nolint:gosec // the point of the test
		t.Fatal(err)
	}
	linked := filepath.Join(t.TempDir(), "vaults")
	if err := os.Symlink(shared, linked); err != nil {
		t.Skip("no symbolic links here")
	}
	dir := t.TempDir()
	if _, err := Open(linked).Add(dir, "x"); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(shared); err != nil || info.Mode().Perm() != 0o750 {
		t.Errorf("%v %v", info.Mode(), err)
	}
}

// Two files cannot have become one, also when one pair needs no recording.
func TestTwoMovesToOnePathAreRefused(t *testing.T) {
	for name, pairs := range map[string][][2]string{
		"followed first":   {{"old.md", "a.md"}, {"c.md", "a.md"}},
		"followed last":    {{"c.md", "a.md"}, {"old.md", "a.md"}},
		"one source twice": {{"old.md", "a.md"}, {"old.md", "d.md"}},
	} {
		r := &record{Paths: map[string]string{"a.md": "src_a", "c.md": "src_c"}, Followed: map[string]string{"old.md": "src_a"}}
		if _, err := r.move(pairs); err == nil || r.Paths["a.md"] != "src_a" || r.Paths["c.md"] != "src_c" {
			t.Errorf("%s: %v %v", name, err, r.Paths)
		}
	}
}
