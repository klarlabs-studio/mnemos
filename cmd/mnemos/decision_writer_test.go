package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/mnemos"
	"go.klarlabs.de/mnemos/internal/auth"
	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/store"
)

func lastWriter(t *testing.T, conn *store.Conn, id string) domain.WrittenBy {
	t.Helper()
	versions, err := conn.Decisions.ListVersions(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if len(versions) == 0 {
		t.Fatalf("decision %s has no versions", id)
	}
	return versions[len(versions)-1].By
}

// The command line never records a person: every agent started from a shell has
// that shell's user id too (ADR 0052).
func TestDecisionWriter_CommandLine(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	dsn := "sqlite://" + filepath.Join(home, "brain.db")
	run := func(env []string, args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = home
		cmd.Env = append([]string{
			"PATH=" + os.Getenv("PATH"), "HOME=" + home, "USERPROFILE=" + home,
			"MNEMOS_DB_URL=" + dsn, "MNEMOS_LLM_PROVIDER=none", runCommandEnv + "=1",
		}, env...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	user := []string{"MNEMOS_USER_ID=usr_1"}
	agent := []string{"MNEMOS_USER_ID=usr_1", "CLAUDECODE=1", "CLAUDE_CODE_SESSION_ID=s-1"}
	for _, tc := range []struct {
		id   string
		env  []string
		args []string
		want domain.WrittenBy
	}{
		{"dc_nobody", nil, nil, domain.WrittenBy{Kind: domain.WriterUnknown}},
		{"dc_user", user, nil, domain.WrittenBy{Kind: domain.WriterConfiguredUser, ID: "usr_1"}},
		{"dc_as", user, []string{"--as", "usr_2"}, domain.WrittenBy{Kind: domain.WriterConfiguredUser, ID: "usr_2"}},
		{"dc_agent", agent, nil, domain.WrittenBy{Kind: domain.WriterAgent, ID: "claude-code", Session: "s-1", ForUser: "usr_1"}},
	} {
		args := slices.Concat(tc.args, []string{"decision", "record", "--id", tc.id, "--statement", "use sqlite", "--risk", "low"})
		if out, err := run(tc.env, args...); err != nil {
			t.Fatalf("%s: %v\n%s", tc.id, err, out)
		}
	}
	// An outcome for a decision nobody made is the caller's mistake and says so.
	out, err := run(nil, "decision", "attach-outcome", "dc_missing", "oc_1")
	if err == nil || !strings.Contains(out, "there is no decision dc_missing") {
		t.Errorf("attach-outcome to a missing decision: %v\n%s", err, out)
	}

	conn, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	for id, want := range map[string]domain.WrittenBy{
		"dc_nobody": {Kind: domain.WriterUnknown},
		"dc_user":   {Kind: domain.WriterConfiguredUser, ID: "usr_1"},
		"dc_as":     {Kind: domain.WriterConfiguredUser, ID: "usr_2"},
		"dc_agent":  {Kind: domain.WriterAgent, ID: "claude-code", Session: "s-1", ForUser: "usr_1"},
	} {
		if got := lastWriter(t, conn, id); got != want {
			t.Errorf("%s: got %+v, want %+v", id, got, want)
		}
	}
}

func TestDecisionWriter_REST(t *testing.T) {
	secret, _ := setupJWTTestEnv(t)
	dsn := "sqlite://" + filepath.Join(t.TempDir(), "brain.db")
	t.Setenv("MNEMOS_DB_URL", dsn)
	conn, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	mem, err := mnemos.New(mnemos.WithStorage(dsn))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mem.Close() })
	srv := httptest.NewServer(newServerMuxWithMemory(conn, mem, false, false, false))
	t.Cleanup(srv.Close)
	person, _, err := auth.NewIssuer(secret).IssueUserToken(domain.User{ID: "usr_1", Status: domain.UserStatusActive}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	agent, _, err := auth.NewIssuer(secret).IssueAgentToken("agt_1", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for token, want := range map[string]domain.WrittenBy{
		person: {Kind: domain.WriterPerson, ID: "usr_1"},
		agent:  {Kind: domain.WriterAgent, ID: "agt_1"},
	} {
		body := `{"statement":"use sqlite","risk_level":"low"}`
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/v1/decisions", bytes.NewBufferString(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			ID    string `json:"id"`
			Error any    `json:"error"`
		}
		err = json.NewDecoder(resp.Body).Decode(&out)
		_ = resp.Body.Close()
		if err != nil || out.ID == "" {
			t.Fatalf("status %d, %+v, %v", resp.StatusCode, out, err)
		}
		if got := lastWriter(t, conn, out.ID); got != want {
			t.Errorf("got %+v, want %+v", got, want)
		}
	}
}
