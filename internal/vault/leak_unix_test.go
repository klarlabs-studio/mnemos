//go:build unix

package vault

import (
	"os"
	"path/filepath"
	"runtime/debug"
	"testing"
)

// A walk that fails must close the folder it had reached.
func TestAFailedWalkClosesItsHandle(t *testing.T) {
	root, err := CheckRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer debug.SetGCPercent(debug.SetGCPercent(-1)) // a finaliser would hide it
	open := func() int {
		entries, err := os.ReadDir("/dev/fd")
		if err != nil {
			t.Skip("no /dev/fd here")
		}
		return len(entries)
	}
	before := open()
	for range 50 {
		if f, err := openFolder(filepath.Join(root, "missing"), nil); err == nil {
			_ = f.Close()
			t.Fatal("opened")
		}
	}
	if after := open(); after > before+5 {
		t.Errorf("%d handles before, %d after", before, after)
	}
}
