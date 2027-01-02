package userdir

import (
	"path/filepath"
	"testing"

	"go.klarlabs.de/mnemos/internal/testhome"
)

// There is a place only where the person has an absolute one; never the folder
// a run happens to be in.
func TestPath(t *testing.T) {
	abs := t.TempDir()
	for name, c := range map[string]struct{ state, home, want string }{
		"the state folder": {abs, "", filepath.Join(abs, "mnemos", "x")},
		"under home":       {"", abs, filepath.Join(abs, ".local", "state", "mnemos", "x")},
		"a relative state": {"state", abs, filepath.Join(abs, ".local", "state", "mnemos", "x")},
		"no home":          {"", "", ""},
		"a relative home":  {"", "home", ""},
		"both relative":    {"state", "home", ""},
	} {
		t.Setenv("XDG_STATE_HOME", c.state)
		testhome.Set(t, c.home)
		got, err := Path("XDG_STATE_HOME", []string{".local", "state"}, "mnemos", "x")
		if got != c.want || (err == nil) != (c.want != "") {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
}
