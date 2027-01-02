package config

import (
	"os"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/filelock"
)

// The list is changed by one run at a time, however old the lock file is, and
// the file is never taken away.
func TestTrustListIsLockedByTheSystem(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if err := ConfirmSettings("/p", "d"); err != nil {
		t.Fatal(err)
	}
	lock := TrustPath() + ".lock"
	f, err := os.OpenFile(lock, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if err := filelock.TryLock(f); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(lock, old, old); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- ConfirmSettings("/q", "d") }()
	select {
	case err := <-done:
		t.Fatalf("wrote while another run held the list: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(lock); err != nil {
		t.Errorf("the lock file is gone: %v", err)
	}
}

// Every row of the table says what holding it back does, and the report follows.
func TestEveryGateSaysWhatHoldingItBackDoes(t *testing.T) {
	// Without these a server is more open than the file asked, or serves what
	// the file did not name.
	opening := map[string]bool{"db.url": true, "auth.jwt_secret": true, "auth.dir": true,
		"serve.tls_cert_file": true, "serve.tls_key_file": true, "serve.mtls_client_ca_file": true, "kernel.evidence_log": true}
	for _, g := range gates {
		if g.held != safe && g.held != opens {
			t.Errorf("%s does not say what holding it back does", g.yaml)
		}
		t.Setenv(g.env, "")
		report := Report{Held: []Held{{Key: g.yaml, Env: g.env, opens: g.held == opens}}}
		if got := len(report.Opened()) == 1; got != opening[g.yaml] {
			t.Errorf("%s: opens %v, want %v", g.yaml, got, opening[g.yaml])
		}
		t.Setenv(g.env, "supplied")
		if len(report.Opened()) != 0 {
			t.Errorf("%s: the person supplies it, and it still stops the server", g.yaml)
		}
		delete(opening, g.yaml)
	}
}
