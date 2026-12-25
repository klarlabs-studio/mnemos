package extract

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"go.klarlabs.de/mnemos/internal/llm"
)

// The warning has to name something the reader can act on (#634): a local
// Ollama has neither an API key nor account credit.
func TestFallbackMessageFitsTheProvider(t *testing.T) {
	cases := map[string]struct {
		err       error
		want, not string
	}{
		"ollama, model not pulled": {&llm.StatusError{Provider: "ollama API", Status: 404, Body: `{"error":{"message":"model 'llama3.2' not found"}}`}, "ollama pull", "credit"},
		"cloud, no credit":         {&llm.StatusError{Provider: "openai API", Status: 402}, "account credit", "ollama"},
		"cloud, wrong address":     {&llm.StatusError{Provider: "openai API", Status: 404}, "base URL", "ollama"},
		"no answer":                {errors.New("network timeout"), "failed", "credit"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := fallbackMessage(fmt.Errorf("complete: %w", tc.err))
			if !strings.Contains(got, tc.want) || strings.Contains(got, tc.not) {
				t.Errorf("message = %q, want %q in it and not %q", got, tc.want, tc.not)
			}
			if !strings.Contains(got, "rule-based extraction") {
				t.Errorf("message = %q does not say what was used instead", got)
			}
		})
	}
}
