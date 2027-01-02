package config

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"sync"
	"testing"
)

// everySetting fills each leaf of the config, so that every variable it can set
// is seen.
func everySetting(t *testing.T) map[string]string {
	t.Helper()
	var c Config
	var fill func(v reflect.Value)
	fill = func(v reflect.Value) {
		switch v.Kind() {
		case reflect.Struct:
			for i := range v.NumField() {
				fill(v.Field(i))
			}
		case reflect.String:
			v.SetString("x")
		default:
			t.Fatalf("a setting of kind %s: decide how a project file may set it", v.Kind())
		}
	}
	fill(reflect.ValueOf(&c).Elem())
	return c.EnvOverrides()
}

// A new setting has to be named as one a project's file may set freely or as one
// that waits for the person.
func TestEverySettingIsGatedOrHarmless(t *testing.T) {
	all := everySetting(t)
	listed := map[string]int{}
	for _, g := range gates {
		listed[g.env]++
		if g.yaml == "" || g.allows == "" {
			t.Errorf("%s: say its name in the file and what it allows", g.env)
		}
	}
	for _, env := range harmless {
		listed[env]++
	}
	for env := range all {
		if listed[env] != 1 {
			t.Errorf("%s is in %d of the lists of gated and harmless settings, want one", env, listed[env])
		}
	}
	for env := range listed {
		if _, ok := all[env]; !ok {
			t.Errorf("%s is listed and no setting", env)
		}
	}
}

func TestGatedValues(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skip(err)
	}
	t.Chdir(root)
	for _, tc := range []struct {
		env, value string
		waits      bool
	}{
		{"MNEMOS_DB_URL", "sqlite://" + root + "/a.db", false},
		{"MNEMOS_DB_URL", "sqlite://" + root + "/sub/dir/a.db?namespace=x", false},
		{"MNEMOS_DB_URL", "libsql://" + root + "/a.db", false},
		{"MNEMOS_DB_URL", "sqlite://" + outside + "/a.db", true},
		{"MNEMOS_DB_URL", "sqlite://" + root + "/../a.db", true},
		{"MNEMOS_DB_URL", "sqlite://" + root + "/%2e%2e/a.db", true},
		{"MNEMOS_DB_URL", "sqlite://" + root + "/link/a.db", true},
		// A first part without a slash is a host to the parser, and the rest an
		// absolute path.
		{"MNEMOS_DB_URL", "sqlite://relative/a.db", true},
		{"MNEMOS_DB_URL", "libsql://brain.example.com", true},
		{"MNEMOS_DB_URL", "postgres://u@h/db", true},
		{"MNEMOS_DB_URL", "memory://", true},
		{"MNEMOS_AXI_EVIDENCE_LOG", root + "/evidence.jsonl", false},
		{"MNEMOS_AXI_EVIDENCE_LOG", outside + "/evidence.jsonl", true},
		{"MNEMOS_LLM_PROVIDER", "anthropic", true},
		{"MNEMOS_LLM_PROVIDER", "none", false},
		{"MNEMOS_EMBED_PROVIDER", "Ollama", false},
		{"MNEMOS_PUBLIC_READS", "true", true},
		{"MNEMOS_PUBLIC_READS", "yes please", true},
		{"MNEMOS_PUBLIC_READS", "false", false},
		{"MNEMOS_TELEMETRY_OPTIN", "0", false},
		{"MNEMOS_LOG_LEVEL", "trace", false},
	} {
		if got := waits(tc.env, tc.value, root); got != tc.waits {
			t.Errorf("%s=%s: waits %v, want %v", tc.env, tc.value, got, tc.waits)
		}
	}
}

// The code covers the folder, each key and its exact value, secrets included.
func TestCodeCoversEverything(t *testing.T) {
	base := map[string]string{"MNEMOS_URL": "https://a", "MNEMOS_TOKEN": "one"}
	code := Digest("/p", base)
	for name, other := range map[string]string{
		"another folder": Digest("/q", base),
		"another value":  Digest("/p", map[string]string{"MNEMOS_URL": "https://b", "MNEMOS_TOKEN": "one"}),
		"another secret": Digest("/p", map[string]string{"MNEMOS_URL": "https://a", "MNEMOS_TOKEN": "two"}),
		"one key less":   Digest("/p", map[string]string{"MNEMOS_URL": "https://a"}),
		// Values must not run into the next key.
		"moved boundary": Digest("/p", map[string]string{"MNEMOS_URL": "https://a\x00MNEMOS_TOKEN\x00one"}),
	} {
		if other == code {
			t.Errorf("%s has the same code", name)
		}
	}
	if Digest("/p", base) != code || len(code) != 64 {
		t.Error("the code is not stable")
	}
}

func TestVisible(t *testing.T) {
	for in, want := range map[string]string{
		"https://a/b c":   "https://a/b c",
		"a\x1b[2Jb\nc":    `a\u001B[2Jb\u000Ac`,
		"a\u202eb\u2028c": `a\u202Eb\u2028c`,
		"a\xffb":          `a\xFFb`,
		"größe\U0001F600": "größe\U0001F600",
	} {
		if got := Visible(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// Sessions that confirm at once lose nothing.
func TestTrustListKeepsEveryEntry(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	const n = 20
	var wg sync.WaitGroup
	errs := make([]error, 2*n)
	for i := range n {
		wg.Add(2)
		go func() {
			defer wg.Done()
			errs[2*i] = ConfirmSettings("/p"+strconv.Itoa(i), "d")
		}()
		go func() {
			defer wg.Done()
			errs[2*i+1] = ConfirmAddress("/p"+strconv.Itoa(i), "https://a", "t")
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	list, err := ReadTrust()
	if err != nil || len(list.Settings) != n || len(list.Addresses) != n {
		t.Fatalf("%d settings, %d addresses: %v", len(list.Settings), len(list.Addresses), err)
	}
	info, err := os.Stat(TrustPath())
	if err != nil || (info.Mode().Perm() != 0o600 && runtime.GOOS != "windows") {
		t.Errorf("the list is %v: %v", info.Mode(), err)
	}
}
