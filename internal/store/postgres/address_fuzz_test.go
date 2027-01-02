package postgres

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"go.klarlabs.de/mnemos/internal/config"
)

// A project's address that is accepted is one the driver reads with the same
// host, port and database.
func FuzzPlainAddressIsReadAlike(f *testing.F) {
	for _, env := range os.Environ() {
		if name, _, _ := strings.Cut(env, "="); strings.HasPrefix(name, "PG") {
			_ = os.Unsetenv(name)
		}
	}
	for _, seed := range []string{"postgres://u:p%40ss" + atSign + "db.example.com:6432/brain?sslmode=require", "postgresql://h/db?namespace=x&sslmode=verify-full", "postgres://@[::1]/d-1", "postgres://localhost"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		parts, err := config.ReadAddress(raw)
		if err != nil || !strings.HasPrefix(raw, "postgres") {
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
		cfg, err := pgconn.ParseConfig(parsed.LibpqDSN)
		if err != nil {
			return
		}
		port, _, _ := strings.Cut(read["port"], " ")
		if cfg.Host != read["host"] || port != itoa(cfg.Port) || cfg.Database != read["database"] {
			t.Fatalf("%q: shown as %v, opened as %q %d %q", raw, parts, cfg.Host, cfg.Port, cfg.Database)
		}
		for _, other := range cfg.Fallbacks {
			if other.Host != cfg.Host || other.Port != cfg.Port {
				t.Fatalf("%q: also %q %d", raw, other.Host, other.Port)
			}
		}
	})
}

func itoa(n uint16) string { return strconv.Itoa(int(n)) }
