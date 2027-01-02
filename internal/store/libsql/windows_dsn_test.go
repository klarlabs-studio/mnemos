package libsql

import (
	"strings"
	"testing"
)

// A drive path names a local file with two slashes as with three.
func TestTranslateDSN_WindowsPaths(t *testing.T) {
	for raw, want := range map[string]string{
		`libsql://C:\x\brain.db`:                `file:/C:\x\brain.db`,
		`libsql://C:/x/brain.db?namespace=team`: `file:/C:/x/brain_team.db`,
		`libsql:///C:/x/brain.db`:               `file:/C:/x/brain.db`,
	} {
		got, err := translateDSNOn("windows", raw)
		if path, _, _ := strings.Cut(got, "?"); err != nil || path != want {
			t.Errorf("%s: %q, %v, want %q", raw, got, err, want)
		}
	}
	if got, err := translateDSNOn("linux", `libsql://db.example.com`); err != nil || got != `libsql://db.example.com` {
		t.Errorf("a remote address: %q, %v", got, err)
	}
}
