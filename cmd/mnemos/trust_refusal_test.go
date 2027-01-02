package main

import (
	"strings"
	"testing"
)

// A refusal names the variable to set instead.
func TestTrust_ARefusalNamesTheVariable(t *testing.T) {
	w := newWorkstation(t)
	w.projectFile(yamlFile, "db:\n  url: sqlite://relative/a.db\nllm:\n  base_url: https://m.invalid/v1?api-version=2\n")
	shown, _ := w.run(nil, "trust")
	said, _ := w.run([]string{"MNEMOS_DB_URL="}, "metrics")
	served, _ := w.run([]string{"MNEMOS_DB_URL="}, "serve", "--port", "0")
	for _, want := range []string{"MNEMOS_DB_URL", "MNEMOS_LLM_BASE_URL"} {
		if !strings.Contains(shown, want) {
			t.Errorf("trust does not name %s:\n%s", want, shown)
		}
		if !strings.Contains(said, want) {
			t.Errorf("the note does not name %s:\n%s", want, said)
		}
	}
	if !strings.Contains(served, "does not start") || !strings.Contains(served, "MNEMOS_DB_URL") {
		t.Errorf("serve:\n%s", served)
	}
	w = newWorkstation(t)
	w.projectFile(configJSON, jsonRegistry("https://r.invalid/?x=1", ""))
	pushed, _ := w.run(nil, "push")
	if !strings.Contains(pushed, "MNEMOS_REGISTRY_URL") {
		t.Errorf("push does not name the variable:\n%s", pushed)
	}
}
