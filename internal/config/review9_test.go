package config

import "testing"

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
