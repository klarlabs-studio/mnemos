package embedding

import (
	"errors"
	"testing"

	"go.klarlabs.de/mnemos/internal/llm"
)

func TestProviderNoneTurnsEmbeddingsOff(t *testing.T) {
	t.Setenv("MNEMOS_EMBED_API_KEY", "")
	t.Setenv("MNEMOS_LLM_API_KEY", "k")
	for name, tc := range map[string]struct {
		llm, embed string
		off        bool
	}{
		"both by one setting":     {"none", "", true},
		"embeddings only":         {"openai", "none", true},
		"embeddings stay on":      {"none", "ollama", false},
		"nothing is switched off": {"openai", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("MNEMOS_LLM_PROVIDER", tc.llm)
			t.Setenv("MNEMOS_EMBED_PROVIDER", tc.embed)
			if _, err := ConfigFromEnv(); errors.Is(err, llm.ErrTurnedOff) != tc.off {
				t.Errorf("error = %v, turned off should be %v", err, tc.off)
			}
		})
	}
}
