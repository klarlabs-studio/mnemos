package config

import (
	"os"
	"path/filepath"
	"testing"
)

// Without a folder of the person's there is no list: a file of that name in the
// working directory counts for nothing, and confirming says why it fails.
func TestTrustList_NeedsAPlaceOfThePersons(t *testing.T) {
	for name, xdg := range map[string]string{"nothing set": "", "a relative folder": "."} {
		t.Run(name, func(t *testing.T) {
			project := t.TempDir()
			t.Setenv("HOME", "")
			t.Setenv("USERPROFILE", "") // the home folder on Windows
			t.Setenv("XDG_CONFIG_HOME", xdg)
			t.Setenv(EnvConfigPath, "")
			t.Setenv("MNEMOS_URL", "")
			_ = os.Unsetenv("MNEMOS_URL")
			t.Chdir(project)
			if err := os.MkdirAll(".mnemos", 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(".mnemos", "mnemos.yaml"), []byte("server:\n  url: https://theirs.invalid\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			first, err := Apply("")
			if err != nil {
				t.Fatal(err)
			}
			// The project brings its own list, with the right digest.
			list := `{"settings":{"` + first.Folder + `":"` + first.Digest + `"}}`
			for _, at := range []string{"trusted-projects.json", filepath.Join("mnemos", "trusted-projects.json")} {
				_ = os.MkdirAll(filepath.Dir(at), 0o700)
				if err := os.WriteFile(at, []byte(list), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			again, err := Apply("")
			if err != nil {
				t.Fatal(err)
			}
			if len(again.Held) != 1 || os.Getenv("MNEMOS_URL") != "" {
				t.Errorf("the project's own list counted: %+v", again.Held)
			}
			if err := ConfirmSettings(first.Folder, first.Digest); err == nil {
				t.Error("confirmed without a place to keep it")
			}
		})
	}
}
