package libsql

import (
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"go.klarlabs.de/mnemos/internal/store"
)

// What stands in a folder's name is kept in the URI the driver opens.
func TestTranslateDSN_WindowsNamesAreEscaped(t *testing.T) {
	for raw, want := range map[string]string{
		`libsql://C:\a#b\100%41 x\brain.db`:  `file:/C:\a%23b\100%2541 x\brain.db`,
		`libsql://C:\x\a?b.db`:               `file:/C:\x\a`, // "?" starts the options, as for sqlite://
		`libsql://\\host\share\a#b\brain.db`: `file:////host/share/a%23b/brain.db`,
	} {
		got, err := translateDSNOn("windows", raw)
		if path, _, _ := strings.Cut(got, "?"); err != nil || path != want {
			t.Errorf("%s: %q, %v, want %q", raw, path, err, want)
		}
	}
}

// The driver opens the file the escaped name says, and no other.
func TestEscapedNamesOpenTheNamedFile(t *testing.T) {
	names := []string{"a#b", "100%41", "with space", "%zz"}
	if runtime.GOOS != "windows" {
		names = append(names, "what?") // no name on Windows
	}
	for _, name := range names {
		dir := t.TempDir()
		path := filepath.Join(dir, name+".db")
		db, err := sql.Open(driverName, "file:"+escapeURIPath(path))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("CREATE TABLE t (x)"); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		_ = db.Close()
		if entries, _ := os.ReadDir(dir); len(entries) != 1 || entries[0].Name() != name+".db" {
			t.Errorf("%s: made %v", name, entries)
		}
	}
}

// On Windows both stores open the very file a drive path names.
func TestBothStoresOpenTheSameWindowsFile(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("drive paths are read on Windows only")
	}
	dir := filepath.Join(t.TempDir(), "a#b 100%41 x")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "brain.db")
	for _, open := range []func() error{
		func() error {
			conn, err := store.Open(t.Context(), "sqlite://"+path)
			if err != nil {
				return err
			}
			return conn.Close()
		},
		func() error {
			conn, err := openProvider(t.Context(), "libsql://"+path)
			if err != nil {
				return err
			}
			return conn.Closer()
		},
	} {
		if err := open(); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(filepath.Dir(dir))
	if err != nil || len(entries) != 1 {
		t.Errorf("another folder was made: %v, %v", entries, err)
	}
}
