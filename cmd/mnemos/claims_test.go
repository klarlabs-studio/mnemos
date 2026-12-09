package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/store"
)

// A claim with no evidence is refused, and the refusal says what to supply.
// Before #604 `claim record` printed only "error: record claim", with or
// without --verbose: the library's reason was rendered as a withheld system
// cause and the handler never saw the --verbose flag.
func TestClaimRecord_MissingEvidenceIsActionable(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"no --event-ids", []string{"--text", "Project Amber uses blue widgets", "--type", "fact"}},
		{"blank --event-ids", []string{"--text", "Project Amber uses blue widgets", "--event-ids", " , ,"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "brain.db")
			t.Setenv("MNEMOS_DB_URL", "sqlite://"+dbPath)

			err := runClaimRecord(tc.args)
			if err == nil {
				t.Fatal("claim record without evidence succeeded; the evidence requirement must hold")
			}
			for _, verbose := range []bool{false, true} {
				code, out := renderError(verbose, err)
				if code != ExitUsage {
					t.Errorf("verbose=%v: exit code %d, want %d (a missing flag is a usage error)", verbose, code, ExitUsage)
				}
				for _, want := range []string{"--event-ids", "claims require evidence", "mnemos process --text"} {
					if !strings.Contains(out, want) {
						t.Errorf("verbose=%v: output lacks %q:\n%s", verbose, want, out)
					}
				}
				if strings.Contains(out, verboseHint) {
					t.Errorf("verbose=%v: the reason is already shown; it must not send the user to --verbose:\n%s", verbose, out)
				}
			}
			// Refused before any store was opened, so nothing could be written.
			if _, statErr := os.Stat(dbPath); !os.IsNotExist(statErr) {
				t.Errorf("store file exists after refusal (stat err %v); the check must run before opening the store", statErr)
			}
		})
	}
}

// The evidence-linked path still records, and links the named event.
func TestClaimRecord_WithEvidenceRecordsAndLinks(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "brain.db")
	dsn := "sqlite://" + dbPath
	t.Setenv("MNEMOS_DB_URL", dsn)
	t.Setenv("MNEMOS_LLM_PROVIDER", "")
	t.Setenv("MNEMOS_EMBED_PROVIDER", "")

	ctx := context.Background()
	conn, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	seedEventConn(t, conn, "ev_amber_1", "run_amber", "Project Amber uses blue widgets.", "in_amber", "", time.Now().UTC())
	_ = conn.Close()

	var runErr error
	out := captureStdout(t, func() {
		runErr = runClaimRecord([]string{"--text", "Project Amber uses blue widgets", "--event-ids", "ev_amber_1"})
	})
	if runErr != nil {
		t.Fatalf("claim record with evidence: %v", runErr)
	}
	if !strings.HasPrefix(out, "recorded claim cl_") {
		t.Fatalf("stdout = %q, want \"recorded claim cl_...\"", out)
	}
	claimID := strings.TrimSpace(strings.TrimPrefix(out, "recorded claim "))

	conn, err = store.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	links, err := conn.Claims.ListEvidenceByClaimIDs(ctx, []string{claimID})
	if err != nil {
		t.Fatalf("list evidence: %v", err)
	}
	if len(links) != 1 || links[0].EventID != "ev_amber_1" {
		t.Fatalf("evidence for %s = %+v, want one link to ev_amber_1", claimID, links)
	}
}
