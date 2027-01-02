package config

import (
	"os"
	"path/filepath"
	"testing"

	"go.klarlabs.de/mnemos/internal/testhome"
)

// A file of the person's that cannot be read is said once.
func TestApply_ABrokenOwnFileIsReportedOnce(t *testing.T) {
	home, project := t.TempDir(), t.TempDir()
	testhome.Set(t, home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv(EnvConfigPath, "")
	_ = os.Unsetenv(EnvConfigPath)
	for path, body := range map[string]string{
		UserFile(): "no_such_key: 1\n",
		filepath.Join(project, ".mnemos", "mnemos.yaml"): "log:\n  level: info\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(project)
	report, err := Apply("")
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Problems) != 1 {
		t.Errorf("%d times: %q", len(report.Problems), report.Problems)
	}
}
