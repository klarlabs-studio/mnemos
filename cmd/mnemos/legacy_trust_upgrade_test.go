package main

import (
	"compress/gzip"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/clock"
	"go.klarlabs.de/mnemos/internal/store"
	"go.klarlabs.de/mnemos/internal/trust"
)

// legacyRememberFixture is a brain written by the released v0.139.0 binary,
// before #598 made remember score trust. It holds six synthetic records
// remembered over MCP stdio into an empty brain (run_id "fixture-run"):
//
//	decision 0.95  The Falcon ledger service stores invoices in PostgreSQL.
//	decision 0.95  The Heron gateway rotates signing keys every thirty days.
//	decision 0.95  The Osprey scheduler runs nightly batches at 02:00 UTC.
//	fact     0.9   Synthetic fixture record alpha describes a blue widget.
//	fact     0.9   Synthetic fixture record beta describes a green gadget.
//	fact     0.9   Synthetic fixture record gamma describes a red sprocket.
//
// Every row holds what v0.139.0 left: trust_score 0, no trust_computed_at, no
// trust_model_version, one evidence link each. Regenerate it only from a
// v0.139.0 build (`git archive v0.139.0`), never from a later one, which
// would score the rows and stop reproducing #602.
const legacyRememberFixture = "testdata/mnemos-v0.139.0-remember.db.gz"

// legacyFixtureWrittenAt is when the fixture's records were remembered. The
// test runs at a fixed instant after it, so freshness decay does not make the
// assertions depend on the day the test runs.
var legacyFixtureWrittenAt = time.Date(2026, 12, 8, 7, 53, 38, 0, time.UTC)

// openLegacyFixture copies the v0.139.0 fixture to a throwaway file and pins
// MNEMOS_DB_URL to it. The fixture itself is never opened, so the migration
// under test cannot modify it.
func openLegacyFixture(t *testing.T) (context.Context, *store.Conn) {
	t.Helper()
	src, err := os.Open(legacyRememberFixture)
	if err != nil {
		t.Fatalf("open fixture: %v", err)
	}
	defer func() { _ = src.Close() }()
	zr, err := gzip.NewReader(src)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	path := filepath.Join(t.TempDir(), "upgraded.db")
	dst, err := os.Create(path)
	if err != nil {
		t.Fatalf("create brain: %v", err)
	}
	if _, err := io.Copy(dst, zr); err != nil {
		t.Fatalf("copy fixture: %v", err)
	}
	if err := dst.Close(); err != nil {
		t.Fatalf("close brain: %v", err)
	}

	restore := clock.Install(func() time.Time { return legacyFixtureWrittenAt.Add(time.Hour) })
	t.Cleanup(restore)

	dsn := "sqlite://" + path
	t.Setenv("MNEMOS_DB_URL", dsn)
	conn, err := store.Open(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open upgraded brain: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return context.Background(), conn
}

// #602: upgrading a brain written by v0.139.0 must score the beliefs remember
// stored without trust, from the evidence they already carry. Before the fix
// the three decisions recalled with trust 0 and sufficiency 0.344, under the
// 0.35 floor, while a fresh brain holding the same records graded 0.441.
func TestUpgradeFromV0139_RememberedBeliefsAreScoredFromTheirEvidence(t *testing.T) {
	ctx, conn := openLegacyFixture(t)

	claims, err := conn.Claims.ListAll(ctx)
	if err != nil {
		t.Fatalf("list claims: %v", err)
	}
	if len(claims) != 6 {
		t.Fatalf("fixture holds %d beliefs, want 6", len(claims))
	}
	for _, c := range claims {
		if c.TrustModelVersion != trust.ModelVersion || c.TrustComputedAt.IsZero() {
			t.Errorf("%s: trust stamp = (%q, %v), want scored under %s on upgrade",
				c.ID, c.TrustModelVersion, c.TrustComputedAt, trust.ModelVersion)
		}
		// Derived from one fresh piece of evidence: positive, never above the
		// confidence it was asserted with. Confidence itself is untouched.
		if c.TrustScore <= 0 || c.TrustScore > c.Confidence {
			t.Errorf("%s: trust_score = %v, want in (0, %v]", c.ID, c.TrustScore, c.Confidence)
		}
	}

	for _, q := range []struct{ question, wantText string }{
		{"Where does the Falcon ledger service store invoices?", "The Falcon ledger service stores invoices in PostgreSQL."},
		{"How often does the Heron gateway rotate signing keys?", "The Heron gateway rotates signing keys every thirty days."},
		{"When does the Osprey scheduler run nightly batches?", "The Osprey scheduler runs nightly batches at 02:00 UTC."},
	} {
		out := shadowPilotRecall(t, ctx, q.question, "fixture-run")
		if len(out.Results) == 0 || out.Results[0].Text != q.wantText {
			t.Fatalf("%q: recall did not return the remembered decision: %+v", q.question, out.Results)
		}
		if out.Results[0].TrustScore <= 0.9 {
			t.Errorf("%q: trust_score = %v, want the 0.95 decision scored above 0.9", q.question, out.Results[0].TrustScore)
		}
		suf := out.Sufficiency
		if suf == nil || !suf.Sufficient {
			t.Errorf("%q: sufficiency = %+v, want sufficient: the decision is exact and evidenced", q.question, suf)
		}
	}
}
