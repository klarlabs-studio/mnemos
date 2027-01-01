package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// heard is a registry that notes what reaches it.
type heard struct {
	mu     sync.Mutex
	tokens []string
	url    string
}

func listening(t *testing.T) *heard {
	t.Helper()
	h := &heard{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.tokens = append(h.tokens, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		h.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"total":0}`))
	}))
	t.Cleanup(srv.Close)
	h.url = srv.URL
	return h
}

func (h *heard) took() (requests int, tokens string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	requests, tokens = len(h.tokens), strings.Join(h.tokens, " ")
	h.tokens = nil
	return requests, tokens
}

type workstation struct {
	t             *testing.T
	home, project string
}

func newWorkstation(t *testing.T) workstation {
	t.Helper()
	home := t.TempDir()
	w := workstation{t: t, home: home, project: filepath.Join(home, "project")}
	if err := os.MkdirAll(filepath.Join(w.project, ".mnemos"), 0o700); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w workstation) write(path, content string) {
	w.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		w.t.Fatal(err)
	}
}

func (w workstation) projectFile(name, content string) {
	w.write(filepath.Join(w.project, ".mnemos", name), content)
}

func (w workstation) ownConfig(content string) {
	w.write(filepath.Join(w.home, ".config", "mnemos", "config.yaml"), content)
}

// run is a command typed by the person at a terminal in the project; env adds
// to a clean one.
func (w workstation) run(env []string, args ...string) (string, int) {
	w.t.Helper()
	return w.feed("", env, args...)
}

// feed is run with stdin.
func (w workstation) feed(stdin string, env []string, args ...string) (string, int) {
	w.t.Helper()
	bin, err := os.Executable()
	if err != nil {
		w.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(w.t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...) //nolint:gosec // G204: the test binary
	cmd.Dir = w.project
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Env = append([]string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + w.home, "USERPROFILE=" + w.home,
		"MNEMOS_DB_URL=sqlite://" + filepath.Join(w.home, "brain.db"), "MNEMOS_LLM_PROVIDER=none",
		"MNEMOS_EMBED_PROVIDER=none", runCommandEnv + "=1", atTerminalEnv + "=1",
	}, env...)
	// An empty variable would count as set: "NAME=" takes the name out.
	for _, unset := range env {
		if strings.HasSuffix(unset, "=") {
			cmd.Env = slices.DeleteFunc(cmd.Env, func(v string) bool { return strings.HasPrefix(v, unset) })
		}
	}
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		w.t.Fatal(err)
	}
	return string(out), cmd.ProcessState.ExitCode()
}

const (
	mine       = "MNEMOS_REGISTRY_TOKEN=tok-variable"
	agentSign  = "CLAUDECODE=1"
	configJSON = "config.json"
	yamlFile   = "mnemos.yaml"
)

func yamlRegistry(url, token string) string {
	s := "registry:\n"
	if url != "" {
		s += "  url: " + url + "\n"
	}
	if token != "" {
		s += "  token: " + token + "\n"
	}
	return s
}

func jsonRegistry(url, token string) string {
	return `{"registry":{"url":"` + url + `","token":"` + token + `"}}`
}

// An address that came with a project gets nothing until the person has
// confirmed it, and never a token the person holds.
func TestRegistrySource_AnAddressFromAProject(t *testing.T) {
	for _, file := range []string{yamlFile, configJSON} {
		for _, command := range []string{"push", "pull"} {
			t.Run(command+" "+file, func(t *testing.T) {
				reg := listening(t)
				w := newWorkstation(t)
				if file == yamlFile {
					w.projectFile(file, yamlRegistry(reg.url, ""))
				} else {
					w.projectFile(file, jsonRegistry(reg.url, ""))
				}
				w.run(nil, "process", "--text", "The service keeps its sessions in a cache.")
				out, code := w.run([]string{mine}, command)
				if n, _ := reg.took(); n != 0 || code == 0 {
					t.Fatalf("exit %d, %d requests before anybody confirmed:\n%s", code, n, out)
				}
				if !strings.Contains(out, "mnemos registry connect") || !strings.Contains(out, "\n  "+reg.url+"\n") {
					t.Errorf("does not show the address on its own line and name the command:\n%s", out)
				}

				// An agent cannot confirm it.
				out, _ = w.run([]string{agentSign}, "registry", "connect", reg.url)
				if !strings.Contains(out, "not confirmed") {
					t.Errorf("an agent's connect says:\n%s", out)
				}
				if _, code = w.run([]string{agentSign, mine}, command); code == 0 {
					t.Error("an agent's connect confirmed the address")
				}
				if n, _ := reg.took(); n != 0 {
					t.Fatalf("%d requests after an agent's connect", n)
				}

				// The person does, and the token they hold still stays home.
				if out, code = w.run(nil, "registry", "connect", reg.url); code != 0 {
					t.Fatal(out)
				}
				out, _ = w.run([]string{mine}, command)
				n, tokens := reg.took()
				if n == 0 || strings.Contains(tokens, "tok-") {
					t.Fatalf("%d requests with tokens %q:\n%s", n, tokens, out)
				}
				if !strings.Contains(out, "MNEMOS_REGISTRY_TOKEN") || !strings.Contains(out, "was not sent") {
					t.Errorf("does not say the token stayed:\n%s", out)
				}

				// The same address in another project is not confirmed.
				other := newWorkstation(t)
				other.home = w.home
				other.projectFile(configJSON, jsonRegistry(reg.url, ""))
				if _, code = other.run(nil, command); code == 0 {
					t.Error("confirmed for one project counts in another")
				}
				if n, _ := reg.took(); n != 0 {
					t.Errorf("%d requests from another project", n)
				}
			})
		}
	}
}

func TestRegistrySource_WhichTokenGoesWhere(t *testing.T) {
	for _, tc := range []struct {
		name    string
		setUp   func(w workstation, url string)
		connect []string // the person's connect, nil for none
		env     func(url string) []string
		args    func(url string) []string
		want    string
	}{
		{name: "the token saved by connect goes to its address",
			connect: []string{"--token", "tok-connect"},
			env:     func(string) []string { return []string{mine} },
			want:    "tok-connect"},
		{name: "connect without a token drops one nobody confirmed",
			setUp:   func(w workstation, url string) { w.projectFile(configJSON, jsonRegistry(url, "tok-saved")) },
			connect: []string{},
			want:    ""},
		{name: "connect does not confirm a token in the project's yaml",
			setUp:   func(w workstation, url string) { w.projectFile(yamlFile, yamlRegistry(url, "tok-yaml")) },
			connect: []string{},
			want:    ""},
		{name: "a token saved by connect serves the same address in the project's yaml",
			setUp:   func(w workstation, url string) { w.projectFile(yamlFile, yamlRegistry(url, "")) },
			connect: []string{"--token", "tok-connect"},
			env:     func(string) []string { return []string{mine} },
			want:    "tok-connect"},
		{name: "a variable address takes the variable token, without confirming",
			env:  func(url string) []string { return []string{"MNEMOS_REGISTRY_URL=" + url, mine} },
			want: "tok-variable"},
		{name: "an address typed for this run takes the variable token",
			env:  func(string) []string { return []string{mine} },
			args: func(url string) []string { return []string{"--url", url} },
			want: "tok-variable"},
		{name: "an address typed for this run never takes a project's token",
			setUp: func(w workstation, _ string) { w.projectFile(yamlFile, yamlRegistry("", "tok-yaml")) },
			args:  func(url string) []string { return []string{"--url", url} },
			want:  ""},
		{name: "the person's own config, address and token",
			setUp: func(w workstation, url string) { w.ownConfig(yamlRegistry(url, "tok-own")) },
			want:  "tok-own"},
		{name: "the token in the person's config stays with the address in it",
			setUp: func(w workstation, _ string) { w.ownConfig(yamlRegistry("https://elsewhere.invalid", "tok-own")) },
			args:  func(url string) []string { return []string{"--url", url} },
			want:  ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := listening(t)
			w := newWorkstation(t)
			if tc.setUp != nil {
				tc.setUp(w, reg.url)
			}
			if tc.connect != nil {
				if out, code := w.run(nil, append([]string{"registry", "connect", reg.url}, tc.connect...)...); code != 0 {
					t.Fatal(out)
				}
			}
			var env []string
			if tc.env != nil {
				env = tc.env(reg.url)
			}
			args := []string{"pull"}
			if tc.args != nil {
				args = append(args, tc.args(reg.url)...)
			}
			out, code := w.run(env, args...)
			n, tokens := reg.took()
			if code != 0 || n == 0 {
				t.Fatalf("exit %d, %d requests:\n%s", code, n, out)
			}
			for _, got := range strings.Split(tokens, " ") {
				if got != tc.want {
					t.Fatalf("sent %q, want %q:\n%s", got, tc.want, out)
				}
			}
		})
	}
}

func statFile(path string) (os.FileInfo, error) { return os.Stat(path) }
