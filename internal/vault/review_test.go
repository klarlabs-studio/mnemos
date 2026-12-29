package vault

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestAnUpperCaseEndingIsStillANote(t *testing.T) {
	idx := NewTargets([]string{"Foo.MD", "sub/Bar.Markdown"})
	for target, want := range map[string]string{"Foo": "Foo.MD", "sub/Bar": "sub/Bar.Markdown", "Bar": "sub/Bar.Markdown"} {
		if r := idx.Resolve("x.md", Link{Target: target, Wiki: true}); r.Path != want {
			t.Errorf("%s -> %+v", target, r)
		}
	}
}

func TestAFenceEndsOnlyWithItsOwnKindAndLength(t *testing.T) {
	body := "````\n```\n[[in]]\n```\n[[still in]]\n````\n[[out]]\n~~~\n```\n[[in2]]\n~~~\n``` go\n[[in3]]\n``` not a closing line\n```\n[[out2]]\n"
	var got []string
	for _, l := range ParseNote([]byte(body)).Links {
		got = append(got, l.Target)
	}
	if !reflect.DeepEqual(got, []string{"out", "out2"}) {
		t.Errorf("links = %v", got)
	}
}

func TestFrontMatterWithCRLFAndByteOrderMark(t *testing.T) {
	for _, body := range []string{"---\r\nid: n-1\r\ntype: Person\r\n---\r\n[[x]]\r\n", "\ufeff---\nid: n-1\ntype: Person\n---\n[[x]]\n"} {
		n := ParseNote([]byte(body))
		if n.ID != "n-1" || n.Type != "Person" || len(n.Links) != 1 {
			t.Errorf("%q: %+v", body, n)
			continue
		}
		if l := n.Links[0]; body[l.Offset:l.Offset+len(l.Raw)] != l.Raw || l.Column != 1 {
			t.Errorf("%q: offset %d column %d", body, l.Offset, l.Column)
		}
	}
}

func TestTypedPathsAreReadLikeScannedOnes(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.md", "[[x]]")
	write(t, dir, "caf\u00e9.md", "x")
	s, v := newVault(t, dir)
	index(t, s, v)
	first := ids(t, s, v)
	for _, typed := range []string{"./a.md", "cafe\u0301.md", "sub/../a.md"} {
		if _, err := s.Links(v, typed, false); err != nil {
			t.Errorf("Links(%q): %v", typed, err)
		}
	}
	move(t, dir, "a.md", "d.md")
	move(t, dir, "caf\u00e9.md", "bar\u00e9.md")
	if _, err := s.Move(v, [][2]string{{"./a.md", "./d.md"}, {"cafe\u0301.md", "bare\u0301.md"}}); err != nil {
		t.Fatal(err)
	}
	index(t, s, v)
	now := ids(t, s, v)
	if now["d.md"] != first["a.md"] || now["bar\u00e9.md"] != first["caf\u00e9.md"] {
		t.Errorf("the moves did not keep the IDs: %v", now)
	}
	for _, bad := range []string{"", "..", "../x.md", "/etc/x.md"} {
		if _, err := s.Move(v, [][2]string{{"d.md", bad}}); err == nil {
			t.Errorf("moved to %q", bad)
		}
	}
}

// Linux allows both spellings of é side by side; the index cannot hold both.
func TestNamesThatDifferOnlyInNormalisationAreBothReported(t *testing.T) {
	files, skips := dropClashes([]File{{Path: "a.md"}, {Path: "b.md"}, {Path: "b.md"}})
	if !reflect.DeepEqual(paths(files), []string{"a.md"}) || reasons(skips) != "b.md=name_clash" {
		t.Errorf("%v %v", paths(files), skips)
	}
}

func TestAReaderDoesNotBreakAnIndexRun(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.md", "[[x]]")
	s, v := newVault(t, dir)
	index(t, s, v)
	db, err := s.db(v)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM sources`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	go func() { time.Sleep(300 * time.Millisecond); _ = tx.Rollback() }()
	write(t, dir, "b.md", "x")
	if _, err := s.Index(v, Options{}); err != nil {
		t.Errorf("index while a reader was reading: %v", err)
	}
}

func TestRemoveLeavesNothingBehind(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.md", "x")
	s, v := newVault(t, dir)
	index(t, s, v)
	if err := s.Remove(v); err != nil {
		t.Fatal(err)
	}
	// The lock file stays: removing one that another process may hold would
	// let two writers in.
	left, _ := filepath.Glob(filepath.Join(s.dir, v.ID+".[dr]*"))
	if len(left) != 0 {
		t.Errorf("left: %v", left)
	}
	if _, err := os.Stat(filepath.Join(dir, "a.md")); err != nil {
		t.Error(err)
	}
}

func targets(n Note) []string {
	var out []string
	for _, l := range n.Links {
		out = append(out, l.Target)
	}
	return out
}

func TestMoreOfMarkdown(t *testing.T) {
	for body, want := range map[string][]string{
		// Inline code at the start of a line opens no block.
		"```make test``` runs them\n[[after]]\n": {"after"},
		// The escaped bar of a table cell.
		"| [[Note\\|alias]] |\n": {"Note"},
		// A linked picture is two links.
		"[![thumb](img.png)](note.md)\n": {"note.md", "img.png"},
	} {
		if got := targets(ParseNote([]byte(body))); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %v, want %v", body, got, want)
		}
	}
}

// Linux allows names that are not UTF-8; JSON would change them.
func TestANameThatIsNotUTF8IsLeftOut(t *testing.T) {
	if got := skipByName("a\xff.md"); got != BadName {
		t.Errorf("reason = %q", got)
	}
}

func TestTwoNotesWithOnePathBesidesTheEndingAreAmbiguous(t *testing.T) {
	idx := NewTargets([]string{"sub/a.markdown", "sub/a.md", "b.md", "b.MD"})
	for target, want := range map[string]int{"sub/a": 2, "a": 2, "b": 2} {
		r := idx.Resolve("x.md", Link{Target: target, Wiki: true})
		if r.Status != Ambiguous || len(r.Candidates) != want {
			t.Errorf("%s -> %+v", target, r)
		}
	}
}

func TestAFormerIDDoesNotTakeTheFilesIdentity(t *testing.T) {
	for name, now := range map[string]string{"changed": "---\nid: B\n---\n", "removed": "no id\n"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, "z.md", "---\nid: A\n---\n")
			s, v := newVault(t, dir)
			index(t, s, v)
			first := ids(t, s, v)["z.md"]
			write(t, dir, "z.md", now)
			index(t, s, v)
			write(t, dir, "a.md", "---\nid: A\n---\n")
			index(t, s, v)
			got := ids(t, s, v)
			if got["z.md"] != first || got["a.md"] == first {
				t.Errorf("z kept %v, a took it %v", got["z.md"] == first, got["a.md"] == first)
			}
		})
	}
	// A file that moved with its id, while a new file took its old place, keeps it.
	dir := t.TempDir()
	write(t, dir, "z.md", "---\nid: A\n---\n")
	s, v := newVault(t, dir)
	index(t, s, v)
	first := ids(t, s, v)["z.md"]
	move(t, dir, "z.md", "moved.md")
	write(t, dir, "z.md", "new\n")
	index(t, s, v)
	if got := ids(t, s, v); got["moved.md"] != first || got["z.md"] == first {
		t.Errorf("moved: %v", got)
	}
}

func TestAPassingCopyDoesNotEraseAnID(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "z.md", "---\nid: A\n---\n")
	s, v := newVault(t, dir)
	index(t, s, v)
	first := ids(t, s, v)["z.md"]
	write(t, dir, "copy.md", "---\nid: A\n---\n")
	index(t, s, v)
	if err := os.Remove(filepath.Join(dir, "copy.md")); err != nil {
		t.Fatal(err)
	}
	move(t, dir, "z.md", "renamed.md")
	index(t, s, v)
	if ids(t, s, v)["renamed.md"] != first {
		t.Error("the id: no longer keeps the note's identity")
	}
}

func TestParenthesesInALinkAndADateAsID(t *testing.T) {
	got := targets(ParseNote([]byte("[m](Meeting%20(1).md) (see [n](a(b).md))\n")))
	if !reflect.DeepEqual(got, []string{"Meeting (1).md", "a(b).md"}) {
		t.Errorf("targets = %q", got)
	}
	n := ParseNote([]byte("---\nid: 2024-01-15\ntitle: 2024-01-15T10:00:00Z\ntype: null\n---\n"))
	if n.ID != "2024-01-15" || n.Title != "2024-01-15T10:00:00Z" || n.Type != "" {
		t.Errorf("%q %q %q", n.ID, n.Title, n.Type)
	}
}

func TestARemovedVaultIsNotWrittenAgain(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.md", "x")
	s, v := newVault(t, dir)
	index(t, s, v)
	if err := s.Remove(v); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Index(v, Options{}); err == nil {
		t.Error("indexed a removed vault")
	}
	if _, err := s.Move(v, [][2]string{{"a.md", "b.md"}}); err == nil {
		t.Error("recorded a move for a removed vault")
	}
	if left, _ := filepath.Glob(filepath.Join(s.dir, v.ID+"*.[dj]*")); len(left) != 0 {
		t.Errorf("left: %v", left)
	}
}

func TestLinkTitlesInEveryForm(t *testing.T) {
	got := targets(ParseNote([]byte("[a](a.md \"T\") [b](b.md 'T') [c](c.md (T))\n")))
	if !reflect.DeepEqual(got, []string{"a.md", "b.md", "c.md"}) {
		t.Errorf("targets = %q", got)
	}
}

// What the user records wins over an ID the new path was given meanwhile.
func TestAMoveRecordedAfterAnIDWasAdded(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "b.md", "x")
	s, v := newVault(t, dir)
	index(t, s, v)
	first := ids(t, s, v)["b.md"]
	move(t, dir, "b.md", "c.md")
	write(t, dir, "c.md", "---\nid: L\n---\n")
	index(t, s, v)
	if _, err := s.Move(v, [][2]string{{"b.md", "c.md"}}); err != nil {
		t.Fatal(err)
	}
	index(t, s, v)
	if ids(t, s, v)["c.md"] != first {
		t.Error("the recorded move was undone")
	}
}

func TestCheckAfterARunThatSavedNothing(t *testing.T) {
	dir := t.TempDir()
	s, v := newVault(t, dir)
	db, err := s.db(v)
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if _, err := s.Check(v); err != nil {
		t.Errorf("an index that was never finished is built: %v", err)
	}
}

func TestBracketsInALinkLabel(t *testing.T) {
	got := targets(ParseNote([]byte("[see [1]](a.md) [![i [2]](p.png)](b.md) [plain] (c.md)\n")))
	if !reflect.DeepEqual(got, []string{"a.md", "b.md", "p.png"}) {
		t.Errorf("targets = %q", got)
	}
}

func TestNoVaultSaysHowToAddOne(t *testing.T) {
	s := Open(filepath.Join(t.TempDir(), "vaults"))
	if _, err := s.Find(""); err == nil || !strings.Contains(err.Error(), "vault add") {
		t.Errorf("err = %v", err)
	}
}

func TestAHeaderThatCannotBeReadKeepsTheID(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "z.md", "---\nid: A\n---\n")
	s, v := newVault(t, dir)
	index(t, s, v)
	first := ids(t, s, v)["z.md"]
	write(t, dir, "z.md", "---\ntitle: Re: plan\nid: A\n---\n")
	r := index(t, s, v)
	if !reflect.DeepEqual(r.BadProperties, []string{"z.md"}) || ids(t, s, v)["z.md"] != first {
		t.Errorf("report %+v", r.BadProperties)
	}
	write(t, dir, "z.md", "---\nid: A\n---\n")
	move(t, dir, "z.md", "renamed.md")
	index(t, s, v)
	if ids(t, s, v)["renamed.md"] != first {
		t.Error("the id: no longer keeps the note's identity")
	}
}

// A run that could not read the note at all must not forget it either.
func TestANoteNotReadThisTimeKeepsItsID(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "z.md", "---\nid: A\n---\n")
	s, v := newVault(t, dir)
	index(t, s, v)
	first := ids(t, s, v)["z.md"]
	write(t, dir, "z.md", "---\ntitle: Re: plan\nid: A\n---\n")
	index(t, s, v)
	if _, err := s.Index(v, Options{beforeRead: func(string) { write(t, dir, "z.md", "changing while it is read") }}); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "z.md", "---\nid: A\n---\n")
	move(t, dir, "z.md", "renamed.md")
	index(t, s, v)
	if ids(t, s, v)["renamed.md"] != first {
		t.Error("the id: no longer keeps the note's identity")
	}
}

func TestCodeSpansAndIndentedFences(t *testing.T) {
	for body, want := range map[string][]string{
		"```ls``` see [[Bo]] and `x`\n":          {"Bo"},
		"`` a ` [[no]] `` [[yes]] ` [[no2]] `\n": {"yes"},
		"a ` alone, then [[yes]]\n":              {"yes"},
		"text\n\n    ```\n\n[[after]]\n":         {"after"}, // four spaces: no fenced block
		"   ```\n[[in]]\n   ```\n[[out]]\n":      {"out"},
	} {
		if got := targets(ParseNote([]byte(body))); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %v, want %v", body, got, want)
		}
	}
}

// One long line of links must not take quadratic time.
func TestALongLineOfLinksIsReadAtOnce(t *testing.T) {
	const n = 100_000
	body := []byte(strings.Repeat("é[[a]]`x`", n))
	start := time.Now()
	links := ParseNote(body).Links
	if len(links) != n || links[n-1].Column != 9*(n-1)+2 {
		t.Fatalf("%d links, last column %d", len(links), links[len(links)-1].Column)
	}
	if d := time.Since(start); d > parseLimit {
		t.Errorf("took %v", d)
	}
}

// On a file system that ignores case, two spellings are one folder.
func TestOneFolderIsOneVaultHoweverSpelled(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Notes")
	if err := os.Mkdir(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(filepath.Dir(dir), "notes")
	if _, err := os.Stat(other); err != nil {
		t.Skip("this file system tells the spellings apart")
	}
	s := Open(filepath.Join(t.TempDir(), "vaults"))
	if _, err := s.Add(dir, "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(other, "b"); err == nil {
		t.Error("one folder was added twice")
	}
}

// A lock file that is unlinked can be held twice.
func TestAFailedRemoveKeepsTheLockFile(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "a.md", "x")
	s, v := newVault(t, dir)
	index(t, s, v)
	s.failRegistry = errors.New("disk full")
	_ = s.Remove(v)
	if _, err := os.Stat(filepath.Join(s.dir, v.ID+".lock")); err != nil {
		t.Error(err)
	}
}
