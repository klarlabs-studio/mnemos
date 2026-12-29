//go:build unix

package vault

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A file or folder replaced by a named pipe between the check and the open
// must not stop the run: opening a pipe waits for a writer.
func TestScanDoesNotWaitOnAPipeSwappedIn(t *testing.T) {
	for _, at := range []string{"sub/a.md", "sub"} {
		t.Run(at, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, "sub/a.md", "x")
			done := make(chan Scanned, 1)
			go func() {
				got, err := Scan(dir, Options{beforeOpen: func(rel string) {
					if rel == at {
						p := filepath.Join(dir, filepath.FromSlash(rel))
						_ = os.Rename(p, p+".moved")
						_ = syscall.Mkfifo(p, 0o600)
					}
				}})
				if err != nil {
					t.Error(err)
				}
				done <- got
			}()
			select {
			case got := <-done:
				if len(got.Skipped) == 0 {
					t.Error("the swapped path is not reported")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the scan waits for somebody to write into the pipe")
			}
		})
	}
}
