package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The program records its model calls, without their text, and doctor reads the
// record.
func TestModelCalls_RecordedAndReported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	run := func(extra []string, args ...string) string {
		cmd := exec.Command(bin, args...)
		cmd.Dir = home
		cmd.Env = append([]string{
			"HOME=" + home, "USERPROFILE=" + home, "PATH=" + os.Getenv("PATH"), "XDG_CONFIG_HOME=" + home + "/config", "XDG_STATE_HOME=" + home + "/state",
			"MNEMOS_DB_URL=sqlite://" + home + "/brain.db", "MNEMOS_LLM_PROVIDER=openai-compat", "MNEMOS_LLM_BASE_URL=" + srv.URL,
			"MNEMOS_LLM_MODEL=m1", "MNEMOS_EMBED_PROVIDER=none", runCommandEnv + "=1",
		}, extra...)
		out, _ := cmd.CombinedOutput()
		return string(out)
	}
	log := filepath.Join(home, "state", "mnemos", "model-calls.jsonl")
	out := run([]string{"MNEMOS_LOG_MODEL_CALLS=off"}, "process", "--llm", "--text", "The zebra keeps its sessions in a cache.")
	if _, err := os.Stat(log); err == nil {
		t.Fatalf("switched off, and written:\n%s", out)
	}
	out = run(nil, "process", "--llm", "--text", "The zebra keeps its logs on disk.")
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("no record: %v\n%s", err, out)
	}
	for _, want := range []string{`"caller":"extraction"`, `"outcome":"refused"`, `"model":"m1"`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("no %s in:\n%s", want, raw)
		}
	}
	if strings.Contains(string(raw), "zebra") {
		t.Errorf("the record holds the text:\n%s", raw)
	}
	if out = run(nil, "doctor"); !strings.Contains(out, "model calls") || !strings.Contains(out, "extraction") {
		t.Errorf("doctor says:\n%s", out)
	}
}
