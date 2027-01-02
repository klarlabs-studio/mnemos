package embedding

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.klarlabs.de/mnemos/internal/llm"
	"go.klarlabs.de/mnemos/internal/modelcall"
)

// The record names the provider that was set, not the protocol it speaks.
func TestModelCallsNameTheConfiguredProvider(t *testing.T) {
	path := filepath.Join(t.TempDir(), "model-calls.jsonl")
	modelcall.Install(path)
	t.Cleanup(func() { modelcall.Install("") })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte(`{"embeddings":[[1]],"data":[{"embedding":[1]}]}`))
	}))
	defer srv.Close()
	for _, provider := range []llm.Provider{llm.ProviderOllama, llm.ProviderOpenAICompat} {
		client, err := NewClient(Config{Provider: provider, BaseURL: srv.URL, Model: "m"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Embed(context.Background(), []string{"x"}); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(path)
		if err != nil || !strings.Contains(string(raw), `"provider":"`+string(provider)+`"`) {
			t.Errorf("%s: %v\n%s", provider, err, raw)
		}
	}
}
