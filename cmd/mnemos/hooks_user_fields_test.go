package main

import (
	"encoding/json"
	"fmt"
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

// Raising the capture budget and running init again widens the hook's timeout,
// also over a value an earlier run computed.
func TestInitWidensACaptureTimeoutItsBudgetOutgrew(t *testing.T) {
	spec := []hookSpec{{Event: "SessionEnd", Sub: "capture", Timeout: 960}}
	for have, want := range map[int]int{300: 960, 660: 960, 1200: 1200, 30: 30} {
		path := settingsFile(t, fmt.Sprintf(`{"hooks":{"SessionEnd":[{"hooks":[{"type":"command","command":"/b/mnemos hook capture","timeout":%d}]}]}}`, have))
		if _, err := installHooks(path, "/b/mnemos", "", spec, false); err != nil {
			t.Fatal(err)
		}
		wantEntries(t, path, "SessionEnd", fmt.Sprintf(`{"command":"/b/mnemos hook capture","timeout":%d,"type":"command"}`, want))
	}
}

func TestInitKeepsEntriesThatFireOnDifferentOccasions(t *testing.T) {
	path := settingsFile(t, `{"hooks":{"SessionStart":[{"matcher":"startup","hooks":[{"type":"command","command":"/new/bin/mnemos hook brief","timeout":25}]},{"matcher":"resume","hooks":[{"type":"command","command":"/new/bin/mnemos hook brief","timeout":25}]},{"matcher":"resume","hooks":[{"type":"command","command":"/new/bin/mnemos hook brief","timeout":25}]}]}}`)
	apply(t, path, "brief")
	wantEntries(t, path, "SessionStart",
		`{"command":"/new/bin/mnemos hook brief","matcher":"startup","timeout":25,"type":"command"}`,
		`{"command":"/new/bin/mnemos hook brief","matcher":"resume","timeout":25,"type":"command"}`)
}

func TestInitUpdatesTheCommandBesideATimeoutItCannotRead(t *testing.T) {
	path := settingsFile(t, `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"/old/mnemos hook recall","timeout":"soon"}]}]}}`)
	got := apply(t, path, "recall")
	wantEntries(t, path, "UserPromptSubmit", `{"command":"/new/bin/mnemos hook recall","timeout":"soon","type":"command"}`)
	said(t, got, "command", `"soon"`)
}

// Nothing is said to have changed when nothing was written.
func TestInitReportsNoChangeItCouldNotSave(t *testing.T) {
	path := settingsFile(t, `{"model":"opus"}`)
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0o500); err != nil { //nolint:gosec // the point of the test
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // the test's own folder
	got, err := installHooks(path, "/b/mnemos", "", hookSpecsFor(map[string]bool{"recall": true}), false)
	if err == nil {
		t.Skip("this user can write it anyway")
	}
	if len(got.Notes) != 0 || got.Changed {
		t.Errorf("says %v", got.Notes)
	}
}

// A backup never writes over a file or through a link.
func TestABackupTakesAFreeName(t *testing.T) {
	path := settingsFile(t, `{"a":1}`)
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.Symlink(outside, path+".bak-mnemos"); err != nil {
		t.Skip("no symbolic links here")
	}
	if err := os.WriteFile(path+".bak-mnemos.2", []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	backup, err := backupNew(path)
	if err != nil || backup != path+".bak-mnemos.3" {
		t.Fatalf("%q %v", backup, err)
	}
	if _, err := os.Lstat(outside); !os.IsNotExist(err) {
		t.Error("written through the link")
	}
	if data, _ := os.ReadFile(path + ".bak-mnemos.2"); string(data) != "kept" {
		t.Error("written over a file")
	}
	info, err := os.Stat(backup)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("%v %v", info.Mode(), err)
	}
	if left, _ := filepath.Glob(path + ".*tmp*"); len(left) != 0 {
		t.Errorf("left: %v", left)
	}
}
