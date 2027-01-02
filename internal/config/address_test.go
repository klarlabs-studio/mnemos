package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// A project's address is read by our own short grammar: nothing it names is
// opened to say what it is.
func TestReadingAProjectsAddressOpensNothing(t *testing.T) {
	pipe := filepath.Join(t.TempDir(), "pipe")
	if err := exec.Command("mkfifo", pipe).Run(); err != nil {
		t.Skip("no named pipes here")
	}
	done := make(chan error, 1)
	go func() {
		_, err := ReadAddress("postgres://h.invalid/db?sslmode=verify-full&sslrootcert=" + pipe)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("accepted an option that names a file")
		}
	case <-time.After(2 * time.Second):
		t.Error("opened a file the address names")
		// Let the reader go.
		if f, err := os.OpenFile(pipe, os.O_WRONLY, 0); err == nil {
			_ = f.Close()
		}
		if err := <-done; err != nil {
			t.Log(err)
		}
	}
}

func TestReadAddressGrammar(t *testing.T) {
	for _, plain := range []string{
		"https://api.example.com", "http://127.0.0.1:11434/v1", "https://[::1]:8443/a/b",
		"postgres://u:p%40ss@db.example.com:6432/brain?sslmode=require&namespace=team",
		"mysql://u:p@db.example.com/brain?tls=true",
		"libsql://brain.example.com?authToken=abc.def-g",
		"sqlite:///Users/me/Library/Application Support/brain.db",
		`sqlite:///C:\Users\me\brain.db?namespace=team`, "memory://", "mysql://[::1]/db",
	} {
		if _, err := ReadAddress(plain); err != nil {
			t.Errorf("refused %q: %v", plain, err)
		}
	}
	for _, other := range []string{
		"postgres://db.example.com,d\u044c.example.com/brain", "postgres://a.invalid,b.invalid/brain",
		"postgres://h/db?host=other.invalid", "postgres://h/db?passfile=/x", "postgres://h/db?servicefile=/x",
		"postgres://h/db?sslmode=disable", "mysql://h/db?allowAllFiles=true", "https://u:p" + atSign + "h.invalid",
		"https://h.invalid/?x=1", "https://h.invalid/#f", "https://h.invalid/a b", "https://\u0430pi.openai.com",
		"sqlite://relative/a.db", "sqlite:///a.db?_pragma=x", "sqlite:///a%2e.db", "ftp://h/x",
		"https://h.invalid:70000", "https://[000]:1", "sqlite:///a.db?namespace=a&namespace=b",
	} {
		if parts, err := ReadAddress(other); err == nil {
			t.Errorf("accepted %q: %v", other, parts)
		}
	}
}
