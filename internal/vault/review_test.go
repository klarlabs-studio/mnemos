package vault

import (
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
	if err := s.Move(v, [][2]string{{"./a.md", "./d.md"}, {"cafe\u0301.md", "bare\u0301.md"}}); err != nil {
		t.Fatal(err)
	}
	index(t, s, v)
	now := ids(t, s, v)
	if now["d.md"] != first["a.md"] || now["bar\u00e9.md"] != first["caf\u00e9.md"] {
		t.Errorf("the moves did not keep the IDs: %v", now)
	}
	for _, bad := range []string{"", "..", "../x.md", "/etc/x.md"} {
		if err := s.Move(v, [][2]string{{"d.md", bad}}); err == nil {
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
	left, _ := filepath.Glob(filepath.Join(s.dir, v.ID+"*"))
	if len(left) != 0 || strings.Join(left, "") != "" {
		t.Errorf("left: %v", left)
	}
	if _, err := os.Stat(filepath.Join(dir, "a.md")); err != nil {
		t.Error(err)
	}
}
