package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/config"
	"go.klarlabs.de/mnemos/internal/testhome"
)

// startsAndStops runs a command that must end by itself, as a server that
// refuses to start does.
func (w workstation) startsAndStops(args ...string) (out string, ended bool) {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	bin, err := os.Executable()
	if err != nil {
		w.t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = w.project
	cmd.Env = []string{"HOME=" + w.home, "USERPROFILE=" + w.home, "XDG_CONFIG_HOME=" + filepath.Join(w.home, ".config"), "PATH=" + os.Getenv("PATH"),
		"MNEMOS_DB_URL=sqlite://" + filepath.Join(w.home, "brain.db"), "MNEMOS_LLM_PROVIDER=none", "MNEMOS_EMBED_PROVIDER=none",
		"MNEMOS_JWT_SECRET=" + os.Getenv("MNEMOS_JWT_SECRET"), runCommandEnv + "=1"}
	raw, _ := cmd.CombinedOutput()
	return string(raw), ctx.Err() == nil
}

// A server does not start with less protection than its file asks for.
func TestTrust_AServerRefusesToStartWithoutItsProtection(t *testing.T) {
	for _, args := range [][]string{{"serve", "--port", "0"}, {"mcp", "--http", "127.0.0.1:0"}} {
		w := newWorkstation(t)
		w.projectFile(yamlFile, "serve:\n  mtls_client_ca_file: ca.pem\n")
		out, ended := w.startsAndStops(args...)
		if !ended || !strings.Contains(out, "does not start") || !strings.Contains(out, "serve.mtls_client_ca_file") || !strings.Contains(out, "mnemos trust") {
			t.Errorf("%v: ended %v:\n%s", args, ended, out)
		}
	}
}

// A request is never a person at a terminal, wherever the server was started.
func TestTrust_ConfigureByRequestConfirmsNothing(t *testing.T) {
	for _, env := range os.Environ() {
		name, _, _ := strings.Cut(env, "=")
		for _, agent := range []string{"CLAUDE", "CODEX", "GEMINI", "CURSOR", "AI_AGENT", "OPENCODE", "AMP_", "AGENT", "COPILOT"} {
			if strings.HasPrefix(name, agent) {
				t.Setenv(name, "")
				_ = os.Unsetenv(name)
			}
		}
	}
	was := atTerminal
	atTerminal = func() bool { return true }
	t.Cleanup(func() { atTerminal = was })
	if why := noPerson(); why != "" {
		t.Fatalf("the test cannot stand in for a person: %s", why)
	}
	home, project := t.TempDir(), t.TempDir()
	testhome.Set(t, home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("MNEMOS_DB_URL", "postgres://u:p"+atSign+"db.invalid/brain?sslmode=require")
	t.Chdir(project)
	if _, err := mcpRunConfigure(mcpConfigureInput{Project: true, NoSkills: true, Force: true, Hooks: "recall"}); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(filepath.Join(project, ".mnemos", "mnemos.yaml"))
	if err != nil || !strings.Contains(string(written), "db.invalid") {
		t.Fatalf("nothing that waits was written, so nothing is tested: %v %s", err, written)
	}
	list, err := config.ReadTrust()
	if err != nil || len(list.Settings) != 0 {
		t.Errorf("confirmed by a request: %v %v", list.Settings, err)
	}
}

// No password in any address is printed by trust.
func TestTrust_ShowsNoPassword(t *testing.T) {
	w := newWorkstation(t)
	w.projectFile(yamlFile, "server:\n  url: https://u:s3cret1"+atSign+"a.invalid\n"+
		"registry:\n  url: https://b.invalid/?token=s3cret2\n"+
		"llm:\n  base_url: https://:s3cret3@c.invalid\n"+
		"embed:\n  base_url: https://u:s3cret4"+atSign+"d.invalid\n"+
		"db:\n  url: postgres://u:s3cret5"+atSign+"e.invalid/brain?sslpassword=s3cret6\n"+
		"telemetry:\n  endpoint: https://f.invalid/?api_key=s3cret7\n")
	out, code := w.run(nil, "trust")
	// Each of these is refused whole: a password belongs in no such place.
	if code != 0 || !strings.Contains(out, "server.url") || !strings.Contains(out, "telemetry.endpoint") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if strings.Contains(out, "s3cret") {
		t.Errorf("prints a password:\n%s", out)
	}
}
