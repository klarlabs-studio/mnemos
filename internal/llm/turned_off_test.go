package llm

import (
	"errors"
	"testing"
)

func TestProviderNoneTurnsLanguageModelsOff(t *testing.T) {
	for _, v := range []string{"none", " None "} {
		t.Setenv("MNEMOS_LLM_PROVIDER", v)
		if _, err := ConfigFromEnv(); !errors.Is(err, ErrTurnedOff) {
			t.Errorf("%q: error = %v, want %v", v, err, ErrTurnedOff)
		}
	}
}
