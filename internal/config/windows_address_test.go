package config

import "testing"

// The gate reads a drive path as the store opens it.
func TestLocalFile_WindowsDrivePaths(t *testing.T) {
	for raw, want := range map[string]string{
		`sqlite://C:\proj\.mnemos\mnemos.db`:       `C:\proj\.mnemos\mnemos.db`,
		`libsql://C:/proj/brain.db?namespace=team`: `C:/proj/brain_team.db`,
		`sqlite:///C:/proj/brain.db`:               `C:/proj/brain.db`,
	} {
		if got, ok := localFileOn("windows", raw); !ok || got != want {
			t.Errorf("%s: %q, %v, want %q", raw, got, ok, want)
		}
	}
	// Not plain: a share, an option unknown to us, what a URL reading would change.
	for _, raw := range []string{
		`sqlite://\\host\share\brain.db`, `sqlite://C:\x.db?mode=ro`, `sqlite://C:\a%41\x.db`, `sqlite://C:\a#\x.db`,
	} {
		if got, ok := localFileOn("windows", raw); ok {
			t.Errorf("%s is read as %q", raw, got)
		}
	}
	if got, ok := localFileOn("linux", `sqlite://C:\x.db`); ok {
		t.Errorf("elsewhere a drive path is read as %q", got)
	}
}
