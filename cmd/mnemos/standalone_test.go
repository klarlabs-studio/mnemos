//go:build unix

package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// mnemos does its whole job alone: the finished program, with only the system's
// programs on PATH, an empty home, no settings and no model. The tools it can
// work with are the user's choice.
func TestStandalone_TheWholeJobWithoutAnyOtherTool(t *testing.T) {
	const systemPath = "/usr/bin:/bin"
	for _, tool := range []string{
		"warden", "nox", "vee", "kiln", "netrun", "rollops", "scout", "roady", "tokenops", "coverctl",
		"relicta", "praxis", "nous", "ollama",
	} {
		for dir := range strings.SplitSeq(systemPath, ":") {
			if _, err := os.Stat(filepath.Join(dir, tool)); err == nil {
				t.Fatalf("%s is in %s, so this test would prove nothing", tool, dir)
			}
		}
	}
	bin := filepath.Join(t.TempDir(), "mnemos")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	home := t.TempDir()
	run := func(stdin string, args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = home
		// A model on this machine would be used by itself, so it is turned off.
		cmd.Env = []string{"PATH=" + systemPath, "HOME=" + home, "USERPROFILE=" + home, "MNEMOS_LLM_PROVIDER=none"}
		cmd.Stdin = strings.NewReader(stdin)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("mnemos %v: %v\n%s%s", args, err, out, stderr.String())
		}
		return string(out)
	}
	has := func(what, out string, words ...string) {
		t.Helper()
		for _, word := range words {
			if !strings.Contains(out, word) {
				t.Errorf("%s: no %q in %s", what, word, out)
			}
		}
	}

	// It remembers, answers, and notices what contradicts itself.
	run("", "process", "--text", "The billing service runs on Postgres. The billing service does not run on Postgres.")
	var answer struct {
		Answerability string `json:"answerability"`
	}
	out := run("", "query", "What does the billing service run on?")
	if err := json.Unmarshal([]byte(out), &answer); err != nil || answer.Answerability == "" || answer.Answerability == "insufficient" {
		t.Errorf("no answer (%v): %s", err, out)
	}
	var metrics map[string]any
	out = run("", "metrics")
	if err := json.Unmarshal([]byte(out), &metrics); err != nil {
		t.Fatalf("metrics: %v: %s", err, out)
	}
	has("metrics", out, "contradict")

	// It keeps decisions with their history.
	run("", "decision", "record", "--id", "dc-1", "--statement", "Keep Postgres", "--ref", "task=o/r#1")
	run("", "decision", "record", "--id", "dc-1", "--statement", "Keep Postgres for billing")
	has("decision list", run("", "decision", "list", "--ref", "o/r#1"), "Keep Postgres for billing")
	has("decision history", run("", "decision", "history", "dc-1"), `"recorded"`, `"revised"`)
	has("health", run("", "health"), "status")

	// An agent can use it over MCP.
	mcp := run(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_decision","arguments":{"id":"dc-1"}}}
`, "mcp")
	has("MCP", mcp, "Keep Postgres for billing")

	// Everything is in this home, and nowhere else was asked for.
	if _, err := os.Stat(filepath.Join(home, ".local", "share", "mnemos", "mnemos.db")); err != nil {
		t.Errorf("the brain is not in the home: %v", err)
	}
}
