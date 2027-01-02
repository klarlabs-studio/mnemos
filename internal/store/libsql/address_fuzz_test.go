package libsql

import (
	"net/url"
	"strings"
	"testing"

	"go.klarlabs.de/mnemos/internal/config"
)

// A project's address that is accepted leads where the store then opens.
func FuzzPlainAddressIsReadAlike(f *testing.F) {
	for _, seed := range []string{"libsql://db.example.com:443?authToken=a.b-c&namespace=x", "libsql://h/brain", "libsql:///tmp/a b/brain.db?namespace=team", "libsql://[::1]:8080"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		parts, err := config.ReadAddress(raw)
		if err != nil || !strings.HasPrefix(raw, "libsql://") {
			return
		}
		driverDSN, err := translateDSN(raw)
		if err != nil {
			return // the store opens nothing
		}
		read := map[string]string{}
		for _, p := range parts {
			read[p.Name] = p.Value
		}
		if file, local := read["file"]; local {
			opened, _, _ := strings.Cut(strings.TrimPrefix(driverDSN, "file:"), "?")
			if !strings.HasPrefix(driverDSN, "file:") || file != config.RealPath(opened) {
				t.Fatalf("%q: shown as %v, opened as %q", raw, parts, driverDSN)
			}
			return
		}
		u, err := url.Parse(driverDSN)
		if err != nil {
			return
		}
		port, _, _ := strings.Cut(read["port"], " ")
		if u.Hostname() != read["host"] || u.Port() != "" && u.Port() != port {
			t.Fatalf("%q: shown as %v, opened as %q", raw, parts, driverDSN)
		}
	})
}
