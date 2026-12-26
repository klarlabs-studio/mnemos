package sqlitetest_test

import (
	"database/sql"
	"path/filepath"
	"slices"
	"testing"

	"go.klarlabs.de/mnemos/internal/store"
	"go.klarlabs.de/mnemos/internal/store/sqlite/sqlitetest"
)

// A copied brain must not differ from one created the normal way: tests that
// use copies would otherwise prove something about a brain nobody has.
func TestTemplate_CopyEqualsAFreshBrain(t *testing.T) {
	fresh := filepath.Join(t.TempDir(), "fresh.db")
	openAndClose(t, fresh)

	useTemplate(t)
	copied := filepath.Join(t.TempDir(), "copied.db")
	openAndClose(t, copied)

	want, got := contents(t, fresh), contents(t, copied)
	if len(want) < 50 {
		t.Fatalf("read only %d lines from a fresh brain", len(want))
	}
	if !slices.Equal(got, want) {
		t.Errorf("copied brain differs from a fresh one:\n got %q\nwant %q", got, want)
	}
}

// A file that is already there is opened as it is.
func TestTemplate_LeavesAnExistingBrainAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db := rawOpen(t, path)
	if _, err := db.Exec(`CREATE TABLE mine (x TEXT); INSERT INTO mine VALUES ('keep')`); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	useTemplate(t)
	openAndClose(t, path)
	var x string
	if err := db.QueryRow(`SELECT x FROM mine`).Scan(&x); err != nil || x != "keep" {
		t.Errorf("existing brain: read %q, %v", x, err)
	}
}

func useTemplate(t *testing.T) {
	t.Helper()
	cleanup, err := sqlitetest.UseTemplate()
	if err != nil {
		t.Fatalf("template: %v", err)
	}
	t.Cleanup(cleanup)
}

func openAndClose(t *testing.T, path string) {
	t.Helper()
	conn, err := store.Open(t.Context(), "sqlite://"+path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("close %s: %v", path, err)
	}
}

func rawOpen(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// contents lists the schema generation, every schema object with its SQL, and
// the row count of every table.
func contents(t *testing.T, path string) []string {
	t.Helper()
	db := rawOpen(t, path)
	var version string
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatalf("user_version: %v", err)
	}
	out := []string{"version " + version}
	tables := query(t, db, `SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`)
	out = append(out, query(t, db, `SELECT type || ' ' || name || ' ' || coalesce(sql, '') FROM sqlite_master ORDER BY type, name`)...)
	for _, name := range tables {
		out = append(out, query(t, db, `SELECT '`+name+` rows ' || count(*) FROM "`+name+`"`)...)
	}
	return out
}

func query(t *testing.T, db *sql.DB, q string) []string {
	t.Helper()
	rows, err := db.Query(q)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
