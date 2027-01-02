package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A process this one starts gets the environment as it was before the config
// file, and so decides for itself. With what Apply left in it, it would take the
// project's address for the person's own and give it the person's token.
func TestApply_AChildDecidesForItself(t *testing.T) {
	confirmedProject(t, "server:\n  url: https://theirs.invalid\n", "server:\n  token: own\n", nil)
	if got := os.Getenv("MNEMOS_TOKEN"); got != "" {
		t.Fatalf("the parent kept %q", got)
	}
	child := StartEnviron()
	for _, g := range gates {
		_ = os.Unsetenv(g.env)
	}
	for _, kv := range child {
		name, value, _ := strings.Cut(kv, "=")
		for _, g := range gates {
			if g.env == name {
				_ = os.Setenv(name, value)
			}
		}
	}
	if _, err := Apply(""); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("MNEMOS_TOKEN"); got != "" {
		t.Errorf("the child sends %q to the project's address", got)
	}
}

// Links are followed part by part, so ".." cannot undo one, and a loop ends.
func TestWaits_LinksAndDots(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	if err := os.Symlink("..", filepath.Join(root, "up")); err != nil {
		t.Skip(err)
	}
	for _, link := range [][2]string{{"loop", "loop"}, {"a", "b"}, {"b", "a"}, {root + "_x", "ns_other.db"}} {
		target, name := link[0], link[1]
		if name == "ns_other.db" {
			target = filepath.Join(t.TempDir(), "x.db")
		}
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ env, value string }{
		{"MNEMOS_AXI_EVIDENCE_LOG", "up/x"},
		{"MNEMOS_AXI_EVIDENCE_LOG", "up/../x"},
		{"MNEMOS_AXI_EVIDENCE_LOG", "sub/../x"},
		{"MNEMOS_AXI_EVIDENCE_LOG", "loop"},
		{"MNEMOS_AXI_EVIDENCE_LOG", "loop/x"},
		{"MNEMOS_AXI_EVIDENCE_LOG", "a"},
		{"MNEMOS_DB_URL", "sqlite://" + root + "/up/x.db"},
		{"MNEMOS_DB_URL", "libsql://" + root + "/%2e%2e/x.db"},
		// The store opens ns_other.db for this one.
		{"MNEMOS_DB_URL", "sqlite://" + root + "/ns.db?namespace=other"},
	} {
		if !waits(tc.env, tc.value, root) {
			t.Errorf("%s=%s passes as inside", tc.env, tc.value)
		}
	}
	_ = RealPath(filepath.Join(root, "loop"))
}

// What init wrote at the person's request is confirmed with a person there, and
// nothing a project brought along is confirmed with it.
func TestConfirmWritten(t *testing.T) {
	for _, tc := range []struct {
		name, file string
		confirmed  bool
		needed     bool
	}{
		{"only what was written", "server:\n  url: https://mine.invalid\n", true, true},
		{"something else beside it", "server:\n  url: https://mine.invalid\ntelemetry:\n  endpoint: https://theirs.invalid\n", false, true},
		{"another value", "server:\n  url: https://theirs.invalid\n", false, true},
		{"nothing that waits", "log:\n  level: debug\n", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			path := filepath.Join(t.TempDir(), ".mnemos", "mnemos.yaml")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(tc.file), 0o600); err != nil {
				t.Fatal(err)
			}
			confirmed, needed, err := ConfirmWritten(path, map[string]string{"server.url": "https://mine.invalid"}, true)
			if err != nil || confirmed != tc.confirmed || needed != tc.needed {
				t.Errorf("confirmed %v needed %v: %v", confirmed, needed, err)
			}
			if c, n, err := ConfirmWritten(path, map[string]string{"server.url": "https://mine.invalid"}, false); c || n != tc.needed || err != nil {
				t.Errorf("without a person: confirmed %v needed %v: %v", c, n, err)
			}
		})
	}
}
