package config

import (
	"os"
	"path/filepath"
	"testing"

	"go.klarlabs.de/mnemos/internal/testhome"
)

// A project naming a provider takes no key from an address the person set, as
// long as the client uses that address.
func TestAProjectsProviderAndThePersonsAddress(t *testing.T) {
	for name, c := range map[string]struct {
		address string
		kept    bool
	}{
		"their own endpoint": {"https://gateway.invalid/v1", true},
		// The client drops another provider's own address and goes to the
		// provider the project named.
		"another provider's own": {"https://api.openai.com", false},
	} {
		t.Run(name, func(t *testing.T) {
			home, project := t.TempDir(), RealPath(t.TempDir())
			testhome.Set(t, home)
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
			for _, n := range []string{"MNEMOS_LLM_PROVIDER", "MNEMOS_EMBED_PROVIDER", EnvConfigPath} {
				t.Setenv(n, "")
				_ = os.Unsetenv(n)
			}
			t.Setenv("MNEMOS_LLM_BASE_URL", c.address)
			t.Setenv("MNEMOS_LLM_API_KEY", "sk-own")
			yaml := filepath.Join(project, ".mnemos", "mnemos.yaml")
			if err := os.MkdirAll(filepath.Dir(yaml), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(yaml, []byte("llm:\n  provider: anthropic\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Chdir(project)
			first, err := Apply("")
			if err != nil {
				t.Fatal(err)
			}
			if err := ConfirmSettings(first.Folder, first.Digest); err != nil {
				t.Fatal(err)
			}
			_ = os.Unsetenv("MNEMOS_LLM_PROVIDER")
			t.Setenv("MNEMOS_LLM_API_KEY", "sk-own")
			report, err := Apply("")
			if err != nil {
				t.Fatal(err)
			}
			if kept := os.Getenv("MNEMOS_LLM_API_KEY") == "sk-own"; kept != c.kept {
				t.Errorf("key kept %v, want %v (withheld %v)", kept, c.kept, report.Withheld)
			}
		})
	}
}
