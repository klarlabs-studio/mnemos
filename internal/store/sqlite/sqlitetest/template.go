// Package sqlitetest makes new SQLite brains cheap in tests.
//
// Creating a brain runs the whole schema and every migration step, each
// statement with its own lock and commit. Under the race detector that takes
// most of a second, and most tests create at least one brain (#639).
package sqlitetest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"go.klarlabs.de/mnemos/internal/store"
	"go.klarlabs.de/mnemos/internal/store/sqlite"
)

// UseTemplate creates one empty brain the normal way and lets every brain this
// process creates afterwards start as a copy of it. Opening the copy still runs
// the schema and the migrations, which find nothing to do.
//
// Call it from TestMain, before any test runs, and call cleanup after the last
// one. A package that tests how a brain is created or upgraded must not use it.
func UseTemplate() (cleanup func(), err error) {
	template, err := ReadEmptyStore("sqlite")
	if err != nil {
		return nil, err
	}
	return sqlite.SeedNewBrainsForTest(func(path string) error { return seed(path, template) }), nil
}

// Main runs a package's tests with [UseTemplate] and returns the exit code, for
// a TestMain that has nothing else to do.
func Main(m interface{ Run() int }) int {
	cleanup, err := UseTemplate()
	if err != nil {
		fmt.Fprintf(os.Stderr, "testmain: prepare template brain: %v\n", err)
		return 1
	}
	defer cleanup()
	return m.Run()
}

// ReadEmptyStore opens a new local store through scheme and reads the closed,
// migrated database file. The store must use SQLite's file format.
func ReadEmptyStore(scheme string) ([]byte, error) {
	dir, err := os.MkdirTemp("", "mnemos-template-")
	if err != nil {
		return nil, fmt.Errorf("template folder: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "template.db")
	conn, err := store.Open(context.Background(), scheme+"://"+path)
	if err != nil {
		return nil, fmt.Errorf("create template: %w", err)
	}
	// Closing the last connection moves the write-ahead log into the file, so
	// the file alone is the whole brain.
	if err := conn.Close(); err != nil {
		return nil, fmt.Errorf("close template: %w", err)
	}
	if info, err := os.Stat(path + "-wal"); err == nil && info.Size() > 0 {
		return nil, errors.New("template still has a write-ahead log after closing")
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("check template write-ahead log: %w", err)
	}
	return os.ReadFile(path) //nolint:gosec // path is the template this package just created
}

// seed puts template at path unless something is already there. The link makes
// the file appear complete and at once, so two goroutines that create the same
// brain cannot see half of it or replace each other's.
func seed(path string, template []byte) error {
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".template-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(template); err != nil {
		return errors.Join(err, tmp.Close())
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Link(tmp.Name(), path); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}
