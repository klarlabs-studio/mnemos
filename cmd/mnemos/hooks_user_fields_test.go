package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/testhome"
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
	said(t, got, "command", "kept your timeout")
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
	backup, err := backupNew(path, []byte(`{"a":1}`))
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
	if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Errorf("%v %v", info.Mode(), err)
	}
	if left, _ := filepath.Glob(path + ".*tmp*"); len(left) != 0 {
		t.Errorf("left: %v", left)
	}
}

// A group shared with another program keeps its matcher, so an entry that
// needs today's moves to a group of its own, with what the user put on it.
func TestAnOldMatcherInASharedGroupMovesOursOut(t *testing.T) {
	shared := `{"matcher":"startup|resume","hooks":[{"type":"command","command":"/x"},{"type":"command","command":"/new/bin/mnemos hook brief","timeout":25,"if":"y"}]}`
	path := settingsFile(t, `{"hooks":{"SessionStart":[`+shared+`]}}`)
	got := apply(t, path, "brief")
	wantEntries(t, path, "SessionStart",
		`{"command":"/x","matcher":"startup|resume","type":"command"}`,
		`{"command":"/new/bin/mnemos hook brief","if":"y","matcher":"startup|resume|clear|compact","timeout":25,"type":"command"}`)
	said(t, got, "its own group")
}

// The last of a repeated matcher is the one that counts.
func TestTheMatcherThatCountsDecidesWhatIsADuplicate(t *testing.T) {
	path := settingsFile(t, `{"hooks":{"SessionStart":[{"matcher":"startup|resume","matcher":"startup","hooks":[{"type":"command","command":"/new/bin/mnemos hook brief","timeout":25}]},{"matcher":"startup|resume|clear|compact","hooks":[{"type":"command","command":"/new/bin/mnemos hook brief","timeout":25}]}]}}`)
	if got := apply(t, path, "brief"); got.Changed || len(entries(t, path, "SessionStart")) != 2 {
		t.Errorf("%v %v", got.Notes, entries(t, path, "SessionStart"))
	}
}

// Only a command hook runs a command.
func TestAnEntryThatCannotRunDoesNotCount(t *testing.T) {
	path := settingsFile(t, `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"prompt","command":"/new/bin/mnemos hook recall"}]}]}}`)
	apply(t, path, "recall")
	wantEntries(t, path, "UserPromptSubmit",
		`{"command":"/new/bin/mnemos hook recall","type":"prompt"}`,
		`{"command":"/new/bin/mnemos hook recall","timeout":15,"type":"command"}`)
}

func TestAnEventNameIsPrintedSafely(t *testing.T) {
	path := settingsFile(t, `{"hooks":{"Odd\n[ok] done":[{"hooks":[{"type":"command","command":"/new/bin/mnemos hook recall"}]}]}}`)
	if all := strings.Join(apply(t, path, "recall").Notes, "|"); strings.Contains(all, "\n") {
		t.Errorf("%q", all)
	}
}

func TestWhatInitSaysCarriesNothingRawFromTheFile(t *testing.T) {
	path := settingsFile(t, `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"/old/mnemos hook recall","timeout":{"token":"s3cret\n[ok] done"},"x\u001b[2J\ny":1}]}]}}`)
	got := apply(t, path, "recall")
	all := strings.Join(got.Notes, "|")
	if strings.ContainsAny(all, "\n\x1b") || strings.Contains(all, "s3cret") {
		t.Errorf("%q", all)
	}
	said(t, got, "kept your timeout", `x\x1b[2J\ny`)
}

// The last of a repeated key is the one that counts.
func TestInitUpdatesTheCommandThatCounts(t *testing.T) {
	path := settingsFile(t, `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"/old/mnemos hook recall","command":"/older/mnemos hook recall","timeout":15}]}]}}`)
	apply(t, path, "recall")
	wantEntries(t, path, "UserPromptSubmit", `{"command":"/new/bin/mnemos hook recall","timeout":15,"type":"command"}`)
}

// What is saved as the backup is what is replaced; a file somebody changed
// meanwhile is left as they wrote it.
func TestASettingsFileChangedMeanwhileIsNotReplaced(t *testing.T) {
	path := settingsFile(t, `{"a":1}`)
	if err := os.WriteFile(path, []byte(`{"a":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := backupAndWrite(path, []byte(`{"a":1}`), map[string]json.RawMessage{}); err == nil {
		t.Error("replaced")
	}
	if data, _ := os.ReadFile(path); string(data) != `{"a":2}` {
		t.Errorf("%s", data)
	}
}

// Keys are read as Claude Code reads them: exactly, the last one counting.
func TestKeysAreReadAsWritten(t *testing.T) {
	path := settingsFile(t, `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"/old/mnemos hook recall","Command":"/x","timeout":15}]}]}}`)
	apply(t, path, "recall")
	if again := apply(t, path, "recall"); again.Changed {
		t.Errorf("rewritten every run: %v", again.Notes)
	}
	path = settingsFile(t, `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"/new/bin/mnemos hook recall","timeout":15}],"hooks":[]}]}}`)
	apply(t, path, "recall")
	if got := entries(t, path, "UserPromptSubmit"); len(got) != 1 {
		t.Errorf("no runnable hook: %v", got)
	}
}

// Only init's own default, or no timeout, follows the capture budget. A number
// does not say who wrote it, so any other stays, with a warning while it is too
// short for the budget.
func TestACaptureTimeoutOfThePersonsOwnStays(t *testing.T) {
	need := captureHookTimeoutFor(360 * time.Second)
	spec := []hookSpec{{Event: "SessionEnd", Sub: "capture", Timeout: need}}
	for name, c := range map[string]struct {
		have  string // "" for none
		want  int
		warns bool
	}{
		"350 stays":                {"350", 350, true},
		"660 stays":                {"660", 660, false},
		"the default follows":      {"300", need, false},
		"missing follows":          {"", need, false},
		"sufficient stays":         {"1200", 1200, false},
		"a short one of one's own": {"30", 30, true},
	} {
		t.Run(name, func(t *testing.T) {
			field := ""
			if c.have != "" {
				field = `,"timeout":` + c.have
			}
			path := settingsFile(t, `{"hooks":{"SessionEnd":[{"hooks":[{"type":"command","command":"/b/mnemos hook capture"`+field+`}]}]}}`)
			run := func() hooksInstalled {
				got, err := installHooks(path, "/b/mnemos", "", spec, false)
				if err != nil {
					t.Fatal(err)
				}
				wantEntries(t, path, "SessionEnd", fmt.Sprintf(`{"command":"/b/mnemos hook capture","timeout":%d,"type":"command"}`, c.want))
				warned := strings.Join(got.Warnings, "|")
				if c.warns != (warned != "") {
					t.Errorf("warnings: %q", warned)
				}
				for _, part := range []string{c.have + "s", fmt.Sprintf("%ds", need), "cut off", `removing "timeout"`, "init again"} {
					if c.warns && !strings.Contains(warned, part) {
						t.Errorf("the warning lacks %q: %s", part, warned)
					}
				}
				return got
			}
			run()
			before, _ := os.ReadFile(path)
			if again := run(); again.Changed || again.Backup != "" {
				t.Errorf("a second run wrote: %+v", again)
			}
			if after, _ := os.ReadFile(path); string(after) != string(before) {
				t.Error("a second run changed the file")
			}
		})
	}
}

// A longer budget than what an earlier run computed: warned, not written.
func TestAnEarlierComputedTimeoutThatIsNowTooShortWarns(t *testing.T) {
	path := settingsFile(t, `{"hooks":{"SessionEnd":[{"hooks":[{"type":"command","command":"/b/mnemos hook capture","timeout":660}]}]}}`)
	before, _ := os.ReadFile(path)
	got, err := installHooks(path, "/b/mnemos", "", []hookSpec{{Event: "SessionEnd", Sub: "capture", Timeout: 960}}, false)
	if err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(path)
	if got.Changed || string(after) != string(before) || len(got.Warnings) != 1 {
		t.Errorf("%+v", got)
	}
}

func TestInitShowsTheWarning(t *testing.T) {
	testhome.Set(t, t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	path := settingsFile(t, `{"hooks":{"SessionEnd":[{"hooks":[{"type":"command","command":"/b/mnemos hook capture","timeout":60}]}]}}`)
	var r initResult
	r.hooks(initPlan{settingsPath: path, bin: "/b/mnemos", specs: []hookSpec{{Event: "SessionEnd", Sub: "capture", Timeout: 360}}})
	all := strings.Join(r.lines, "\n")
	if !strings.Contains(all, "! capture hook") || r.fail {
		t.Errorf("no warning shown:\n%s", all)
	}
}

// Entries are told apart by the values that count, not by every one written.
func TestEntriesThatDifferInTheValueThatCountsStay(t *testing.T) {
	entry := func(a, b string) string {
		return `{"hooks":[{"type":"command","command":"/new/bin/mnemos hook recall","timeout":15,"if":"` + a + `","if":"` + b + `"}]}`
	}
	path := settingsFile(t, `{"hooks":{"UserPromptSubmit":[`+entry("x", "y")+`,`+entry("y", "x")+`]}}`)
	if got := apply(t, path, "recall"); got.Changed || len(entries(t, path, "UserPromptSubmit")) != 2 {
		t.Errorf("%v", got.Notes)
	}
}

// A matcher that is no string is not the string it looks like.
func TestAMalformedMatcherStandsForNothingElse(t *testing.T) {
	path := settingsFile(t, `{"hooks":{"UserPromptSubmit":[{"matcher":123,"hooks":[{"type":"command","command":"/new/bin/mnemos hook recall","timeout":15}]},{"matcher":"123","hooks":[{"type":"command","command":"/new/bin/mnemos hook recall","timeout":15}]}]}}`)
	if got := apply(t, path, "recall"); got.Changed {
		t.Errorf("%v", got.Notes)
	}
}
