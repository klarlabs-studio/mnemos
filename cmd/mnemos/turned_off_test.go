package main

import (
	"strings"
	"testing"
)

// Asked for by flag and turned off by a setting: say so, never go on without.
func TestFlagsForWhatIsTurnedOffAreRefused(t *testing.T) {
	t.Setenv("MNEMOS_LLM_API_KEY", "k")
	for name, tc := range map[string]struct {
		llm, embed string
		flags      Flags
		want       string // the setting the error names; empty means no error
	}{
		"--llm":                            {"none", "", Flags{LLM: true}, "MNEMOS_LLM_PROVIDER=none"},
		"--embed, by the one setting":      {"none", "", Flags{Embed: true}, "MNEMOS_LLM_PROVIDER=none"},
		"--embed, by its own setting":      {"openai", "none", Flags{Embed: true}, "MNEMOS_EMBED_PROVIDER=none"},
		"--llm with embeddings off":        {"openai", "none", Flags{LLM: true}, ""},
		"--embed with its own provider":    {"none", "ollama", Flags{Embed: true}, ""},
		"no flag":                          {"none", "", Flags{}, ""},
		"--llm with a provider that is on": {"openai", "", Flags{LLM: true, Embed: true}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("MNEMOS_LLM_PROVIDER", tc.llm)
			t.Setenv("MNEMOS_EMBED_PROVIDER", tc.embed)
			err := refuseTurnedOff(tc.flags)
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("refused: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("error = %v, want one that names %s", err, tc.want)
			}
		})
	}
}
