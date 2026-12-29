package vault

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// The result of a scan must not hold the notes: a vault of any size is read.
func TestAScanDoesNotKeepTheNotes(t *testing.T) {
	dir := t.TempDir()
	for i := range 30 {
		write(t, dir, strconv.Itoa(i)+".md", "---\nid: n"+strconv.Itoa(i)+"\n---\n# T\n[[a|label]] [b](c.md#d)\n"+strings.Repeat("text\n", 200_000))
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
	if len(got.Files) != 30 || len(got.Files[0].Parsed.Links) != 2 {
		t.Fatalf("%d files", len(got.Files))
	}
	if held > 8 {
		t.Errorf("the result holds %d MiB of 30 MiB of notes", held)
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
	errMove := s.Move(v, [][2]string{{"a.md", "c.md"}})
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
