package mysql

import (
	"testing"

	driver "github.com/go-sql-driver/mysql"
)

// An IPv6 host without a port gets the default one, not a second pair of
// brackets.
func TestParseDSNOfAnIPv6HostWithoutAPort(t *testing.T) {
	for raw, want := range map[string]string{
		"mysql://u:p@[::1]/brain":      "[::1]:3306",
		"mysql://u:p@[::1]:3307/brain": "[::1]:3307",
		"mysql://u:p@db.invalid/brain": "db.invalid:3306",
	} {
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
