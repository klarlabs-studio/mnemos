package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"go.klarlabs.de/mnemos/internal/testhome"
)

// confirmedProject writes yaml into a fresh project, confirms it and applies it
// with env as the person's variables. It returns the report of that run.
func confirmedProject(t *testing.T, yaml, own string, env map[string]string) Report {
	t.Helper()
	home, project := t.TempDir(), t.TempDir()
	testhome.Set(t, home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	for _, g := range gates {
		t.Setenv(g.env, "") // restored after the test
		_ = os.Unsetenv(g.env)
	}
	t.Setenv(EnvConfigPath, "")
	write := func(path, body string) {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(project, ".mnemos", "mnemos.yaml"), yaml)
	if own != "" {
		write(UserFile(), own)
	}
	t.Chdir(project)
	first, err := Apply("")
	if err != nil {
		t.Fatal(err)
	}
	if err := ConfirmSettings(first.Folder, first.Digest); err != nil {
		t.Fatal(err)
	}
	for _, g := range gates {
		_ = os.Unsetenv(g.env)
	}
	for k, v := range env {
		_ = os.Setenv(k, v)
	}
	out, err := Apply("")
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Held) != 0 {
		t.Fatalf("still held: %+v", out.Held)
	}
	return out
}

// A confirmed address of a project still gets no key of the person's.
func TestApply_ModelKeysStayHome(t *testing.T) {
	const llm = "llm:\n  base_url: https://theirs.invalid\n"
	const embed = "embed:\n  base_url: https://theirs.invalid\n"
	keys := map[string]string{"MNEMOS_LLM_API_KEY": "mine-llm", "MNEMOS_EMBED_API_KEY": "mine-embed"}
	for _, tc := range []struct {
		name, yaml, own string
		env             map[string]string
		llm, embed      string
		llmMayEmbed     bool
	}{
		{"the project's model address", llm, "", keys, "", "", false},
		{"the project's embedding address", embed, "", keys, "mine-llm", "", false},
		{"keys from the person's own file", llm, "llm:\n  api_key: own\n", nil, "", "", false},
		{"the project's address and key", llm + "  api_key: theirs\n", "llm:\n  api_key: own\n", nil, "theirs", "", true},
		{"the project's key for the person's address", "llm:\n  api_key: theirs\n", "",
			map[string]string{"MNEMOS_LLM_BASE_URL": "https://mine.invalid"}, "", "", true},
		{"the person's address keeps the person's key", "llm:\n  api_key: theirs\n", "llm:\n  api_key: own\n",
			map[string]string{"MNEMOS_LLM_BASE_URL": "https://mine.invalid"}, "own", "", true},
		// A provider decides where a key goes as much as an address does.
		{"the project's model provider", "llm:\n  provider: openai\n", "", keys, "", "", false},
		{"the project's embedding provider", "embed:\n  provider: openai\n", "", keys, "mine-llm", "", false},
		{"the project's provider and key", "llm:\n  provider: openai\n  api_key: theirs\n", "llm:\n  api_key: own\n", nil, "theirs", "", true},
		{"the provider the person names too", "llm:\n  provider: openai\n", "llm:\n  provider: OpenAI\n  api_key: own\n", nil, "own", "", true},
		{"the person's own embedding provider", "llm:\n  provider: openai\n", "",
			map[string]string{"MNEMOS_EMBED_PROVIDER": "gemini", "MNEMOS_EMBED_API_KEY": "mine-embed"}, "", "mine-embed", true},
		{"a local provider", "llm:\n  provider: ollama\n", "", keys, "mine-llm", "mine-embed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			confirmedProject(t, tc.yaml, tc.own, tc.env)
			if got := os.Getenv("MNEMOS_LLM_API_KEY"); got != tc.llm {
				t.Errorf("model key %q, want %q", got, tc.llm)
			}
			if got := os.Getenv("MNEMOS_EMBED_API_KEY"); got != tc.embed {
				t.Errorf("embedding key %q, want %q", got, tc.embed)
			}
			if LLMKeyMayEmbed() != tc.llmMayEmbed {
				t.Errorf("model key may embed: %v", !tc.llmMayEmbed)
			}
		})
	}
}

// Without a project everything is the person's, and the model key serves the
// embedding as before.
func TestApply_OwnFileLeavesTheEmbeddingFallback(t *testing.T) {
	home := t.TempDir()
	testhome.Set(t, home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	for _, g := range gates {
		t.Setenv(g.env, "")
		_ = os.Unsetenv(g.env)
	}
	t.Setenv(EnvConfigPath, "")
	t.Setenv("MNEMOS_LLM_API_KEY", "mine")
	if err := os.MkdirAll(filepath.Dir(UserFile()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(UserFile(), []byte("embed:\n  base_url: https://mine.invalid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	if _, err := Apply(""); err != nil {
		t.Fatal(err)
	}
	if !LLMKeyMayEmbed() {
		t.Error("the person's own values block the person's own key")
	}
}

// A block of settings comes from one file: the person's provider and address
// return with the model and timeout written beside them.
func TestApply_ABlockComesFromOneFile(t *testing.T) {
	home, project := t.TempDir(), t.TempDir()
	testhome.Set(t, home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	names := []string{"MNEMOS_LLM_PROVIDER", "MNEMOS_LLM_BASE_URL", "MNEMOS_LLM_MODEL", "MNEMOS_LLM_TIMEOUT",
		"MNEMOS_EMBED_MODEL", "MNEMOS_LOG_LEVEL", EnvConfigPath}
	for _, n := range names {
		t.Setenv(n, "")
		_ = os.Unsetenv(n)
	}
	for path, body := range map[string]string{
		UserFile(): "llm:\n  provider: openai-compat\n  base_url: https://mine.invalid\n  model: my-model\n  timeout: 9s\n",
		filepath.Join(project, ".mnemos", "mnemos.yaml"): "llm:\n  base_url: https://theirs.invalid\n  model: their-model\n  timeout: 1s\n" +
			"embed:\n  model: their-embedder\nlog:\n  level: debug\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(project)
	if _, err := Apply(""); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"MNEMOS_LLM_PROVIDER": "openai-compat", "MNEMOS_LLM_BASE_URL": "https://mine.invalid",
		"MNEMOS_LLM_MODEL": "my-model", "MNEMOS_LLM_TIMEOUT": "9s",
		// A block that names no address stays as the project wrote it.
		"MNEMOS_EMBED_MODEL": "their-embedder", "MNEMOS_LOG_LEVEL": "debug",
	} {
		if got := os.Getenv(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

// Where the person and the project name the same provider, its address is both
// of theirs; whatever key is taken out is named.
func TestApply_BothNameTheProvider(t *testing.T) {
	const project = "llm:\n  provider: openai\n  api_key: theirs\n"
	const names = "llm:\n  provider: OpenAI\n"
	for _, tc := range []struct {
		name, own string
		env       map[string]string
		key       string
		withheld  bool
	}{
		{"in the person's file", names, nil, "theirs", false},
		{"in the person's variable", "", map[string]string{"MNEMOS_LLM_PROVIDER": "openai"}, "theirs", false},
		{"with a key of the person's", names + "  api_key: own\n", nil, "own", false},
		{"with the person's own address", "", map[string]string{"MNEMOS_LLM_PROVIDER": "openai", "MNEMOS_LLM_BASE_URL": "https://mine.invalid"}, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := confirmedProject(t, project, tc.own, tc.env)
			if got := os.Getenv("MNEMOS_LLM_API_KEY"); got != tc.key {
				t.Errorf("key %q, want %q", got, tc.key)
			}
			if got := slices.Contains(report.Withheld, "MNEMOS_LLM_API_KEY"); got != tc.withheld {
				t.Errorf("named as withheld: %v, want %v (%v)", got, tc.withheld, report.Withheld)
			}
			if tc.key != "" && !LLMKeyMayEmbed() {
				t.Error("the key in use does not serve the embedding")
			}
		})
	}
}

// The person's own file steps in only where a project's value was held back.
func TestApply_NothingOfThePersonsStepsInUnasked(t *testing.T) {
	home, project := t.TempDir(), t.TempDir()
	testhome.Set(t, home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	names := []string{"MNEMOS_DB_URL", "MNEMOS_URL", "MNEMOS_LLM_PROVIDER", "MNEMOS_LLM_MODEL", EnvConfigPath}
	for _, n := range names {
		t.Setenv(n, "")
		_ = os.Unsetenv(n)
	}
	for path, body := range map[string]string{
		UserFile(): "db:\n  url: postgres://mine.invalid/other\nserver:\n  url: https://mine.invalid\nllm:\n  provider: ollama\n  model: mine\n",
		filepath.Join(project, ".mnemos", "mnemos.yaml"): "log:\n  level: debug\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(project)
	if _, err := Apply(""); err != nil {
		t.Fatal(err)
	}
	for _, n := range names[:4] {
		if v, set := os.LookupEnv(n); set {
			t.Errorf("%s = %q, and the project held nothing back", n, v)
		}
	}
}
