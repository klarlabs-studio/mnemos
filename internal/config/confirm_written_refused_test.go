package config

import (
	"os"
	"path/filepath"
	"testing"
)

// Nothing is called confirmed that will never be used.
func TestConfirmWrittenRefusedAddress(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	project := t.TempDir()
	yaml := filepath.Join(project, ".mnemos", "mnemos.yaml")
	if err := os.MkdirAll(filepath.Dir(yaml), 0o700); err != nil {
		t.Fatal(err)
	}
	url := "postgres://u:p" + atSign + "h.invalid/db"
	if err := os.WriteFile(yaml, []byte("db:\n  url: "+url+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	confirmed, needed, err := ConfirmWritten(yaml, map[string]string{"db.url": url}, true)
	if err != nil || confirmed || !needed {
		t.Errorf("confirmed %v, needed %v: %v", confirmed, needed, err)
	}
}
