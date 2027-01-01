package store_test

import (
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"go.klarlabs.de/mnemos/internal/store/sqlite/sqlitetest"
)

// Build through local libSQL so its copies keep the default journal mode.
// The SQLite provider sets WAL on its own copies when it opens them.
var parityStoreTemplate = sync.OnceValues(func() ([]byte, error) {
	return sqlitetest.ReadEmptyStore("libsql")
})

func parityStorePath(t *testing.T) string {
	t.Helper()
	content, err := parityStoreTemplate()
	if err != nil {
		t.Fatalf("prepare parity store: %v", err)
	}
	path := filepath.Join(t.TempDir(), "parity.db")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatalf("copy parity store: %v", err)
	}
	return path
}

func TestParityStoresStartFromIndependentCopies(t *testing.T) {
	var first fs.FileInfo
	for range 2 {
		path := parityStorePath(t)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat prepared store: %v", err)
		}
		if first != nil && os.SameFile(first, info) {
			t.Fatal("two fixtures share a database file")
		}
		first = info
		for _, suffix := range []string{"-wal", "-shm"} {
			if _, err := os.Stat(path + suffix); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("expected no %s sidecar, stat: %v", suffix, err)
			}
		}

		// Read before store.Open has a chance to initialize the file.
		db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		var mode string
		if err := db.QueryRowContext(t.Context(), "PRAGMA journal_mode").Scan(&mode); err != nil || mode != "delete" {
			t.Fatalf("prepared journal mode = %q, want delete (%v)", mode, err)
		}
		var version int
		if err := db.QueryRowContext(t.Context(), "PRAGMA user_version").Scan(&version); err != nil || version == 0 {
			t.Fatalf("prepared schema version = %d, want a migrated schema (%v)", version, err)
		}
		var count int
		if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM claims").Scan(&count); err != nil {
			t.Fatalf("read prepared schema: %v", err)
		}
		if count != 0 {
			t.Fatalf("prepared store contains %d claims", count)
		}
	}
}
