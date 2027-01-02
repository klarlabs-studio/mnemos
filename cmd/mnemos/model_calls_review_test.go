package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Without a place of the person's there is no log, and nothing in the folder a
// run happens to be in is read for one.
func TestModelCallsWithoutAPlaceOfThePersons(t *testing.T) {
	for _, name := range []string{"HOME", "USERPROFILE", "XDG_STATE_HOME"} {
		t.Setenv(name, "")
	}
	t.Chdir(t.TempDir())
	now := time.Now()
	line := `{"time":"` + now.UTC().Format(time.RFC3339Nano) + `","id":"a","caller":"planted","outcome":"ok"}` + "\n"
	if err := os.WriteFile(".1", []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	check, ok := probeModelCalls(now)
	if !ok || check.Status != "skipped" || !strings.Contains(check.Detail, "no log") || strings.Contains(check.Detail, "planted") {
		t.Errorf("%v %+v", ok, check)
	}
}

// What the log says is written so that it cannot forge a line or steer the
// terminal.
func TestModelCallsPrintsTheLogEscaped(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	now := time.Now()
	line := `{"time":"` + now.UTC().Format(time.RFC3339Nano) + `","id":"a","caller":"x\u001b[2J\nall well","outcome":"ok"}` + "\n"
	path := filepath.Join(state, "mnemos", "model-calls.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	check, ok := probeModelCalls(now)
	if !ok || strings.ContainsAny(check.Detail, "\x1b\n") || !strings.Contains(check.Detail, `x\x1b[2J\nall well 1`) {
		t.Errorf("%v %q", ok, check.Detail)
	}
}
