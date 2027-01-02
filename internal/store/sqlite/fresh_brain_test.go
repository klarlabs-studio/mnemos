package sqlite

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// emptyBrain is the file of one brain that open created, read once per run.
var emptyBrain = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "mnemos-empty-brain-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "empty.db")
	db, err := open(path)
	if err != nil {
		return nil, err
	}
	// Closing moves the write-ahead log into the file.
	if err := db.Close(); err != nil {
		return nil, err
	}
	if info, err := os.Stat(path + "-wal"); err == nil && info.Size() > 0 {
		return nil, fmt.Errorf("write-ahead log of %d bytes left after closing", info.Size())
	}
	return os.ReadFile(path) //nolint:gosec // path was created just above
})

// emptyBrainPath returns the path of a new, empty brain. Creating one takes
// most of a second under the race detector (#639), so all but the first are
// copies. A test about creating or upgrading a brain opens a path of its own.
func emptyBrainPath(t *testing.T) string {
	t.Helper()
	content, err := emptyBrain()
	if err != nil {
		t.Fatalf("prepare an empty brain: %v", err)
	}
	path := filepath.Join(t.TempDir(), "test.db")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// openTestDB opens a new, empty brain.
func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	return openAt(t, emptyBrainPath(t))
}

// openFreshDB creates a brain the way a user's first command does.
func openFreshDB(t *testing.T) *sql.DB {
	t.Helper()
	return openAt(t, filepath.Join(t.TempDir(), "fresh.db"))
}

func openAt(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := open(path)
	if err != nil {
		t.Fatalf("open() error = %v", err)
	}
	// An open file cannot be removed on Windows; a second close does nothing.
	t.Cleanup(func() { _ = db.Close() })
	return db
}
