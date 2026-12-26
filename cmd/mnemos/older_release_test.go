package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/store"
)

// olderReleaseEnv names the program of a released mnemos from before decisions
// kept their versions. scripts/test-older-release.sh fetches it and sets this.
const olderReleaseEnv = "MNEMOS_TEST_OLDER_RELEASE"

// An older mnemos can go on using a brain this one has opened. It keeps no
// versions, so what it changed shows an unknown author instead of a wrong one,
// and nothing recorded before is lost (ADR 0052, section 7).
func TestOlderReleaseOnTheSameBrain(t *testing.T) {
	older := os.Getenv(olderReleaseEnv)
	if older == "" {
		t.Skipf("%s is not set; run scripts/test-older-release.sh", olderReleaseEnv)
	}
	this, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	dsn := "sqlite://" + filepath.Join(home, "brain.db")
	run := func(bin string, args ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = home
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"), "HOME=" + home, "USERPROFILE=" + home,
			"MNEMOS_DB_URL=" + dsn, "MNEMOS_LLM_PROVIDER=none", "MNEMOS_USER_ID=usr_1", runCommandEnv + "=1",
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %v\n%s", filepath.Base(bin), args, err, out)
		}
	}
	record := func(bin, statement string) {
		t.Helper()
		run(bin, "decision", "record", "--id", "dc-1", "--statement", statement, "--risk", "low")
	}

	record(this, "by this mnemos")
	conn, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	decidedBy := domain.DecidedBy{Kind: domain.WriterPerson, Name: "Felix"}
	first, err := conn.Decisions.GetByID(t.Context(), "dc-1")
	if err != nil {
		t.Fatal(err)
	}
	first.DecidedBy = decidedBy
	if err := conn.Decisions.Append(t.Context(), first, domain.WrittenBy{}); err != nil {
		t.Fatal(err)
	}

	// References have tables of their own, which an older mnemos does not touch.
	reference := domain.Reference{Kind: domain.ReferenceTask, Ref: "o/r#1"}
	if err := conn.DecisionRefs.Add(t.Context(), "dc-1", []domain.Reference{reference}, domain.ReferenceGiven, domain.WrittenBy{}); err != nil {
		t.Fatal(err)
	}

	run(older, "decision", "show", "dc-1")
	run(older, "decision", "list")
	record(older, "by the older one")

	versions, err := conn.Decisions.ListVersions(t.Context(), "dc-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(versions) != 3 {
		t.Fatalf("got %d versions, want the two of this mnemos and the older one's change: %+v", len(versions), versions)
	}
	last := versions[2]
	if last.Change != domain.DecisionImported || last.By.Kind != domain.WriterUnknown || last.By.ID != "" || !last.At.IsZero() {
		t.Errorf("the older mnemos' change names an author or a time: %+v", last)
	}
	if last.State.Statement != "by the older one" || versions[0].State.Statement != "by this mnemos" {
		t.Errorf("statements: %q, then %q", versions[0].State.Statement, last.State.Statement)
	}
	if last.State.DecidedBy != decidedBy {
		t.Errorf("the older mnemos dropped who decided: %+v", last.State.DecidedBy)
	}

	refs, err := conn.DecisionRefs.List(t.Context(), []string{"dc-1"})
	if err != nil || len(refs["dc-1"]) != 1 || refs["dc-1"][0].Reference != reference {
		t.Errorf("the older mnemos changed the references: %+v, %v", refs, err)
	}

	// The next change by this mnemos stores that state for good.
	record(this, "by this mnemos again")
	versions, err = conn.Decisions.ListVersions(t.Context(), "dc-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(versions) != 4 || versions[3].By.Kind != domain.WriterConfiguredUser {
		t.Errorf("after the next change: %+v", versions)
	}
}
