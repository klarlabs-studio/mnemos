package mnemos

import (
	"os"
	"strings"
	"testing"
)

// A program using the library takes no database from its working folder either.
func TestNewWithoutHomeTakesNoDatabaseFromTheFolder(t *testing.T) {
	for _, name := range []string{"HOME", "USERPROFILE", "XDG_DATA_HOME", "MNEMOS_DB_URL"} {
		t.Setenv(name, "")
		_ = os.Unsetenv(name)
	}
	t.Chdir(t.TempDir())
	mem, err := New()
	if err == nil {
		_ = mem.Close()
		t.Fatal("opened one")
	}
	if !strings.Contains(err.Error(), "no home folder") {
		t.Errorf("says %v", err)
	}
	if _, err := os.Stat("data"); err == nil {
		t.Error("made a folder for it")
	}
}
