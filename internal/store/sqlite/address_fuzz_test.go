package sqlite

import (
	"strings"
	"testing"

	"go.klarlabs.de/mnemos/internal/config"
)

// A project's address that is accepted names the file the store opens.
func FuzzPlainAddressIsReadAlike(f *testing.F) {
	for _, seed := range []string{`sqlite://C:\x\brain.db?namespace=team`, "sqlite:///tmp/a b/brain.db", `sqlite:///C:\x\brain.db?namespace=team`, "sqlite3:///brain?namespace=mnemos", "sqlite:////a//b.db"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		parts, err := config.ReadAddress(raw)
		if err != nil || !strings.HasPrefix(raw, "sqlite") {
			return
		}
		parsed, err := parseDSN(raw)
		if err != nil {
			return // the store opens nothing
		}
		if len(parts) != 1 || parts[0].Value != parsed.Path {
			t.Fatalf("%q: shown as %v, opened as %q", raw, parts, parsed.Path)
		}
	})
}
