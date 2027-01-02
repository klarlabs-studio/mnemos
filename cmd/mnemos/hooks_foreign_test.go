package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"go.klarlabs.de/mnemos/internal/testhome"
)

// Hooks of other programs, with fields and types mnemos does not know.
var foreignGroups = map[string][]string{
	"PreToolUse": {
		`{"matcher":"Bash","hooks":[{"type":"command","command":"/usr/local/bin/tool","args":["guard","--x"],"timeout":10}]}`,
		`{"matcher":"*","later":{"b":1,"a":2},"hooks":[{"type":"prompt","prompt":"is this safe? a < b && c","model":"m"}]}`,
	},
	"SessionStart": {
		`{"hooks":[{"type":"command","command":"othertool hook session-start","async":true,"statusMessage":"one"}]}`,
		`{"hooks":[{"type":"command","command":"/bin/mnemos hook brief && /usr/local/bin/mine","if":"Bash(git *)"}]}`,
	},
	"Stop": {
		`{"hooks":[{"type":"http","url":"http://127.0.0.1:1/h","headers":{"z":"1","a":"2"},"timeout":1.5}]}`,
	},
}

func seedSettings(t *testing.T, body string) string {
	t.Helper()
	testhome.Set(t, t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func compact(t *testing.T, raw []byte) string {
	t.Helper()
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		t.Fatalf("compact %s: %v", raw, err)
	}
	return b.String()
}

func eventGroups(t *testing.T, path string) map[string][]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Hooks map[string][]json.RawMessage `json:"hooks"`
	}
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for ev, groups := range s.Hooks {
		for _, g := range groups {
			out[ev] = append(out[ev], compact(t, g))
		}
	}
	return out
}

func TestInstallHooksKeepsForeignEntriesWhole(t *testing.T) {
	seed := map[string][]json.RawMessage{}
	for ev, groups := range foreignGroups {
		for _, g := range groups {
			seed[ev] = append(seed[ev], json.RawMessage(g))
		}
	}
	// A group shared between our hook and a foreign one.
	seed["UserPromptSubmit"] = []json.RawMessage{json.RawMessage(
		`{"z":true,"hooks":[{"type":"command","command":"'/old dir/mnemos' hook recall --db 'sqlite:///tmp/a b.db'"},{"type":"command","command":"/x","args":["y"]}],"a":1}`)}
	body, err := encodeJSON(map[string]any{"hooks": seed})
	if err != nil {
		t.Fatal(err)
	}
	path := seedSettings(t, string(body))
	specs := hookSpecsFor(map[string]bool{"recall": true, "brief": true, "capture": true})
	// Ours is brought up to date where it stands, and the rest is as before.
	shared := `{"z":true,"hooks":[{"type":"command","command":"/bin/mnemos hook recall --db sqlite:///tmp/a.db","timeout":15},{"type":"command","command":"/x","args":["y"]}],"a":1}`

	for run := 1; run <= 2; run++ {
		if _, err := installHooks(path, "/bin/mnemos", "sqlite:///tmp/a.db", specs, true); err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
		got := eventGroups(t, path)
		want := map[string][]string{"UserPromptSubmit": {shared}}
		for ev, groups := range foreignGroups {
			for _, g := range groups {
				want[ev] = append(want[ev], compact(t, []byte(g)))
			}
		}
		for ev, groups := range want {
			if len(got[ev]) < len(groups) {
				t.Fatalf("run %d, %s: got %v", run, ev, got[ev])
			}
			for i, g := range groups {
				if got[ev][i] != g {
					t.Errorf("run %d, %s[%d]\n got %s\nwant %s", run, ev, i, got[ev][i], g)
				}
			}
		}
		// A new entry of ours comes after the foreign ones; each is there once.
		for ev, n := range map[string]int{"UserPromptSubmit": 1, "SessionStart": 3, "SessionEnd": 1} {
			if len(got[ev]) != n {
				t.Errorf("run %d, %s: %d groups, want %d: %v", run, ev, len(got[ev]), n, got[ev])
			}
		}
	}
}

func TestInstallHooksChangesNothingItCannotRead(t *testing.T) {
	for name, body := range map[string]string{
		"hooks is a list":    `{"hooks":[{"command":"x"}]}`,
		"event is an object": `{"hooks":{"Stop":{"command":"x"},"PreToolUse":[]}}`,
		"hooks is a string":  `{"hooks":"x"}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := seedSettings(t, body)
			specs := hookSpecsFor(map[string]bool{"recall": true})
			if _, err := installHooks(path, "/bin/mnemos", "sqlite:///tmp/a.db", specs, true); err == nil {
				t.Error("want an error")
			}
			if data, _ := os.ReadFile(path); string(data) != body {
				t.Errorf("file changed to %s", data)
			}
		})
	}
}

func TestInstallHooksKeepsTheFirstBackup(t *testing.T) {
	const before = `{"model":"opus"}`
	path := seedSettings(t, before)
	specs := hookSpecsFor(map[string]bool{"recall": true})
	first, err := installHooks(path, "/bin/mnemos", "sqlite:///tmp/a.db", specs, true)
	if err != nil {
		t.Fatal(err)
	}
	// A later run that changes the settings must not write over it.
	if _, err := installHooks(path, "/bin/mnemos", "sqlite:///tmp/b.db", specs, true); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(first.Backup); err != nil || string(data) != before {
		t.Errorf("backup holds %s (%v)", data, err)
	}
}

// The new settings replace the file in one step: a write that stops half way
// must not leave the user with a cut-off file and only an old backup.
func TestWriteSettingsReplacesTheFile(t *testing.T) {
	const before = `{"model":"opus"}`
	real := seedSettings(t, before)
	if err := os.Chmod(real, 0o640); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(real)
	old, link := filepath.Join(dir, "old"), filepath.Join(dir, "link.json")
	if err := os.Link(real, old); err != nil {
		t.Fatal(err)
	}
	// People keep their settings in a dotfiles folder and link to it.
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("no symbolic links here: %v", err) // on Windows they take a right
	}
	if err := writeSettings(link, map[string]json.RawMessage{"model": json.RawMessage(`"new"`)}); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(old); string(data) != before {
		t.Errorf("the file was rewritten in place: %s", data)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link was replaced: %v %v", info, err)
	}
	info, err := os.Stat(real)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o640 {
		t.Errorf("mode = %v, want 0640", info.Mode().Perm())
	}
	if data, _ := os.ReadFile(real); compact(t, data) != `{"model":"new"}` {
		t.Errorf("content = %s", data)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.tmp-*")); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
}

// A backup cut off half way would later pass for the earliest one.
func TestBackupFileReplacesTheFile(t *testing.T) {
	path := seedSettings(t, `{"model":"new"}`)
	backup, old := path+".bak-mnemos", filepath.Join(filepath.Dir(path), "old")
	if err := os.WriteFile(backup, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(backup, old); err != nil {
		t.Fatal(err)
	}
	if _, err := backupFile(path); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(old); string(data) != "before" {
		t.Errorf("the backup was rewritten in place: %s", data)
	}
}
