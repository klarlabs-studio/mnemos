package config

import (
	"net/url"
	"testing"
)

// What the grammar holds, the parser an HTTP client uses reads the same way.
func FuzzReadWebAddress(f *testing.F) {
	for _, seed := range []string{"https://api.example.com/v1", "http://127.0.0.1:11434", "https://[::1]:8443/a", "https://a_b.invalid./x"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		p := match(webAddress, raw)
		if _, err := ReadAddress(raw); err != nil || p == nil {
			return
		}
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("%q: held here, not by net/url: %v", raw, err)
		}
		if u.Scheme != p["scheme"] || u.Port() != p["port"] || "["+u.Hostname()+"]" != p["host"] && u.Hostname() != p["host"] || u.User != nil || u.RawQuery != "" {
			t.Fatalf("%q: read as %v, by net/url as %q %q", raw, p, u.Host, u.Path)
		}
	})
}
