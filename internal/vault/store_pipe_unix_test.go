//go:build unix

package vault

import (
	"os"
	"syscall"
	"testing"
	"time"
)

// Opening a pipe waits for a writer: the store's files are looked at first.
func TestAPipeInPlaceOfAStoreFileDoesNotHang(t *testing.T) {
	for _, which := range []string{"index", "registry", "record"} {
		t.Run(which, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, "a.md", "x")
			s, v := newVault(t, dir)
			index(t, s, v)
			path := map[string]string{"index": s.indexPath(v), "registry": s.registryPath(), "record": s.recordPath(v)}[which]
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(path, 0o600); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { _, err := s.Index(v, Options{}); done <- err }()
			select {
			case err := <-done:
				if err == nil {
					t.Error("accepted")
				}
			case <-time.After(10 * time.Second):
				t.Error("waits for somebody to write into the pipe")
				if f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
					_ = f.Close()
				}
			}
		})
	}
}
