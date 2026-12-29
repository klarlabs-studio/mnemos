package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// #668: what the user added to one of our entries stays, a run that changes
// the settings leaves a backup, and one that changes nothing writes nothing.

func settingsFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "settings.json")
	if content != "" {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func apply(t *testing.T, path string, behaviors ...string) hooksInstalled {
	t.Helper()
	selected := map[string]bool{}
	for _, b := range behaviors {
		selected[b] = true
	}
	got, err := installHooks(path, "/new/bin/mnemos", "", hookSpecsFor(selected), false)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// entries lists an event's hook entries as compact JSON, in order.
func entries(t *testing.T, path, event string) []string {
	t.Helper()
	top, err := readSettings(path)
	if err != nil {
		t.Fatal(err)
	}
	hooks, err := readHooks(top["hooks"])
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, group := range hooks[event] {
		var g map[string]any
		mustUnmarshal(t, group, &g)
		matcher, _ := g["matcher"].(string)
		for _, h := range g["hooks"].([]any) {
			m := h.(map[string]any)
			m["matcher"] = matcher
			if matcher == "" {
				delete(m, "matcher")
			}
			b, err := encodeJSON(m)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, string(b))
		}
	}
	return out
}

func wantEntries(t *testing.T, path, event string, want ...string) {
	t.Helper()
	if got := entries(t, path, event); !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n got %s\nwant %s", event, strings.Join(got, "\n     "), strings.Join(want, "\n     "))
	}
}

func said(t *testing.T, got hooksInstalled, parts ...string) {
	t.Helper()
	all := strings.Join(got.Notes, "\n")
	for _, p := range parts {
		if !strings.Contains(all, p) {
			t.Errorf("does not say %q:\n%s", p, all)
		}
	}
}

func TestInitKeepsWhatTheUserAddedToOurEntry(t *testing.T) {
	path := settingsFile(t, `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"/old/mnemos hook recall","timeout":5,"if":"Bash(git *)","statusMessage":"recalling"}]}]}}`)
	got := apply(t, path, "recall")
	wantEntries(t, path, "UserPromptSubmit", `{"command":"/new/bin/mnemos hook recall","if":"Bash(git *)","statusMessage":"recalling","timeout":5,"type":"command"}`)
	said(t, got, "recall", "command", "5s", "if", "statusMessage")
}

// An earlier release's own values are ours to bring up to date.
func TestInitUpdatesItsOwnOldValues(t *testing.T) {
	path := settingsFile(t, `{"hooks":{"SessionStart":[{"matcher":"startup|resume","hooks":[{"type":"command","command":"/new/bin/mnemos hook brief"}]}]}}`)
	got := apply(t, path, "brief")
	wantEntries(t, path, "SessionStart", `{"command":"/new/bin/mnemos hook brief","matcher":"startup|resume|clear|compact","timeout":25,"type":"command"}`)
	said(t, got, "matcher", "timeout")
}

func TestInitKeepsAMatcherTheUserChose(t *testing.T) {
	before := `{"hooks":{"SessionStart":[{"matcher":"startup","hooks":[{"type":"command","command":"/new/bin/mnemos hook brief","timeout":25}]}]}}`
	path := settingsFile(t, before)
	got := apply(t, path, "brief")
	if data, _ := os.ReadFile(path); string(data) != before || got.Changed || got.Backup != "" {
		t.Errorf("changed: %+v", got)
	}
	said(t, got, "matcher", "startup")
}

func TestInitRemovesPlainDuplicatesAndKeepsDifferentOnes(t *testing.T) {
	path := settingsFile(t, `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"/new/bin/mnemos hook recall","timeout":15}]},{"hooks":[{"type":"command","command":"/old/mnemos hook recall","timeout":15}]},{"hooks":[{"type":"command","command":"/old/mnemos hook recall","timeout":15,"if":"x"}]}]}}`)
	apply(t, path, "recall")
	wantEntries(t, path, "UserPromptSubmit",
		`{"command":"/new/bin/mnemos hook recall","timeout":15,"type":"command"}`,
		`{"command":"/new/bin/mnemos hook recall","if":"x","timeout":15,"type":"command"}`)
}

func TestInitRemovesAHookThatIsNoLongerChosen(t *testing.T) {
	path := settingsFile(t, "")
	apply(t, path, "recall", "brief")
	got := apply(t, path, "recall")
	wantEntries(t, path, "SessionStart")
	said(t, got, "brief", "removed")
}

func TestEveryRunThatChangesLeavesABackupAndTheOthersNone(t *testing.T) {
	original := `{"model":"opus"}`
	path := settingsFile(t, original)
	first := apply(t, path, "recall")
	afterFirst, _ := os.ReadFile(path)

	info, _ := os.Stat(path)
	same := apply(t, path, "recall")
	now, _ := os.Stat(path)
	if same.Changed || same.Backup != "" || !now.ModTime().Equal(info.ModTime()) || !os.SameFile(info, now) {
		t.Errorf("a run without changes wrote: %+v", same)
	}

	second := apply(t, path, "recall", "brief")
	for backup, want := range map[string]string{first.Backup: original, second.Backup: string(afterFirst)} {
		if data, err := os.ReadFile(backup); err != nil || string(data) != want {
			t.Errorf("backup %q holds %q, want %q (%v)", backup, data, want, err)
		}
	}
	if first.Backup == second.Backup {
		t.Errorf("one backup for two runs: %s", first.Backup)
	}
	if all, _ := filepath.Glob(path + ".bak-mnemos*"); len(all) != 2 {
		t.Errorf("backups: %v", all)
	}
}

func mustUnmarshal(t *testing.T, data []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(data, v); err != nil {
		t.Fatal(err)
	}
}
