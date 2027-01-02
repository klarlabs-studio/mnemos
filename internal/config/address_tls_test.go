package config

import (
	"strings"
	"testing"
)

// A database on this Mac may be spoken to without TLS; no other may.
func TestPlainTextOnlyToThisMac(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "[::1]", "localhost"} {
		for _, mode := range []string{"disable", "prefer"} {
			if _, err := ReadAddress("postgres://u@" + host + "/brain?sslmode=" + mode); err != nil {
				t.Errorf("%s %s: %v", host, mode, err)
			}
		}
	}
	for _, host := range []string{"db.invalid", "127.0.0.2", "localhost.invalid", "[::2]"} {
		for _, mode := range []string{"disable", "prefer", "allow"} {
			if _, err := ReadAddress("postgres://u@" + host + "/brain?sslmode=" + mode); err == nil {
				t.Errorf("%s %s: accepted", host, mode)
			}
		}
	}
}

// A database on another machine is spoken to with TLS or not at all.
func TestARemoteDatabaseNeedsTLS(t *testing.T) {
	for _, plain := range []string{
		"postgres://h.invalid/db", "postgres://h.invalid/db?namespace=x", "postgresql://u:p" + atSign + "h.invalid", "mysql://h.invalid/db", "mariadb://h.invalid",
	} {
		if _, err := ReadAddress(plain); err == nil {
			t.Errorf("accepted %q", plain)
		}
	}
	for address, tls := range map[string]string{
		"postgres://localhost/db":                     "only if the server offers it",
		"mysql://127.0.0.1/db":                        "off",
		"postgres://h.invalid/db?sslmode=require":     "required",
		"postgres://h.invalid/db?sslmode=verify-full": "certificate and name checked",
		"mysql://h.invalid/db?tls=true":               "certificate and name checked",
		"libsql://h.invalid":                          "on",
		"https://h.invalid":                           "on",
		"http://h.invalid":                            "off",
	} {
		parts, err := ReadAddress(address)
		if err != nil {
			t.Errorf("%s: %v", address, err)
			continue
		}
		found := ""
		for _, p := range parts {
			if p.Name == "TLS" {
				found = p.Value
			}
		}
		if !strings.Contains(found, tls) {
			t.Errorf("%s: TLS %q, want %q", address, found, tls)
		}
	}
}
