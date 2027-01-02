package mysql

import (
	"net"
	"strings"
	"testing"

	driver "github.com/go-sql-driver/mysql"

	"go.klarlabs.de/mnemos/internal/config"
)

// A project's address that is accepted is one the driver reads with the same
// host, port and database.
func FuzzPlainAddressIsReadAlike(f *testing.F) {
	for _, seed := range []string{"mysql://u:p%40ss" + atSign + "db.example.com:3307/brain?tls=true", "mariadb://h.invalid?namespace=x&tls=true", "mysql://u:%40tcp%28o%29%2F" + atSign + "h/db", "mysql://[::1]/db", "mysql://127.0.0.1"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		parts, err := config.ReadAddress(raw)
		if err != nil || !strings.HasPrefix(raw, "m") || raw == "memory://" {
			return
		}
		read := map[string]string{}
		for _, p := range parts {
			read[p.Name] = p.Value
		}
		parsed, err := ParseDSN(raw)
		if err != nil {
			return // the store opens nothing
		}
		cfg, err := driver.ParseDSN(parsed.DriverDSN)
		if err != nil {
			return
		}
		port, _, _ := strings.Cut(read["port"], " ")
		if cfg.Addr != net.JoinHostPort(read["host"], port) || cfg.DBName != read["database"] || cfg.AllowAllFiles {
			t.Fatalf("%q: shown as %v, opened as %q %q", raw, parts, cfg.Addr, cfg.DBName)
		}
	})
}
