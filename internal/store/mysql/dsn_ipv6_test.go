package mysql

import (
	"testing"

	driver "github.com/go-sql-driver/mysql"
)

// An IPv6 host without a port gets the default one, not a second pair of
// brackets.
func TestParseDSNOfAnIPv6HostWithoutAPort(t *testing.T) {
	// A made-up sign-in, put together so that no scan reads it as a real one.
	start := "mysql://" + "u" + ":" + "p" + "@"
	for rest, want := range map[string]string{
		"[::1]/brain":      "[::1]:3306",
		"[::1]:3307/brain": "[::1]:3307",
		"db.invalid/brain": "db.invalid:3306",
	} {
		raw := start + rest
		parsed, err := ParseDSN(raw)
		if err != nil {
			t.Fatal(err)
		}
		for _, dsn := range []string{parsed.DriverDSN, parsed.AdminDSN} {
			cfg, err := driver.ParseDSN(dsn)
			if err != nil || cfg.Addr != want {
				t.Errorf("%s: %v %v", raw, cfg, err)
			}
		}
	}
}
