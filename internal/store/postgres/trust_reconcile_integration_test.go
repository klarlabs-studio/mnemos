package postgres_test

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/clock"
	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/store"
	"go.klarlabs.de/mnemos/internal/testdsn"
	"go.klarlabs.de/mnemos/internal/trust"
)

type pgExec interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type pgStoredTrust struct {
	score      float64
	computedAt sql.NullTime
	version    string
	confidence float64
	evidence   int
}

func readPgStoredTrust(t *testing.T, db pgExec, ns, id string) pgStoredTrust {
	t.Helper()
	var s pgStoredTrust
	q := fmt.Sprintf(`SELECT trust_score, trust_computed_at, trust_model_version, confidence,
		(SELECT COUNT(*) FROM %[1]s.claim_evidence WHERE claim_id = c.id) FROM %[1]s.claims c WHERE c.id = $1`, ns)
	if err := db.QueryRowContext(context.Background(), q, id).
		Scan(&s.score, &s.computedAt, &s.version, &s.confidence, &s.evidence); err != nil {
		t.Fatalf("read %s: %v", id, err)
	}
	return s
}

// #602 on Postgres: opening a namespace scores exactly the beliefs that were
// never scored and have evidence to score them from, and nothing else, as the
// SQLite provider does (internal/store/sqlite/trust_reconcile_test.go).
func TestPostgres_OpenScoresOnlyNeverScoredEvidencedBeliefs(t *testing.T) {
	dsn := requireLiveDSN(t)
	now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	t.Cleanup(clock.Install(func() time.Time { return now }))
	ctx := context.Background()

	ns := fmt.Sprintf("mnemos_test_%d", time.Now().UnixNano())
	full := testdsn.WithNamespace(t, dsn, ns)
	open := func() *store.Conn {
		t.Helper()
		octx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		conn, err := store.Open(octx, full)
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		return conn
	}
	raw := func(conn *store.Conn) pgExec {
		t.Helper()
		db, ok := conn.Raw.(pgExec)
		if !ok {
			t.Fatalf("cannot exec on %T", conn.Raw)
		}
		return db
	}

	seed := open()
	// Registered before seeding, so a failure while seeding still drops the
	// namespace. The seed connection stays open until then; later opens are
	// separate pools.
	seedDB := raw(seed)
	t.Cleanup(func() {
		if _, err := seedDB.ExecContext(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %s CASCADE`, ns)); err != nil {
			t.Errorf("drop per-test namespace: %v", err)
		}
		_ = seed.Close()
	})
	at := now.Add(-time.Hour)
	scoredAt := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, id := range []string{"a", "c", "d"} {
		ev := domain.Event{ID: "ev_" + id, RunID: "r", SchemaVersion: "v1", Content: "Service " + id + " fixture.",
			SourceInputID: "in_" + id, Timestamp: at, IngestedAt: at}
		if err := seed.Events.Append(ctx, ev); err != nil {
			t.Fatalf("append %s: %v", ev.ID, err)
		}
	}
	claims := []domain.Claim{
		{ID: "cl_a", Text: "Service A uses PostgreSQL.", Type: domain.ClaimTypeDecision, Confidence: 0.95, Status: domain.ClaimStatusActive, CreatedAt: at},
		{ID: "cl_b", Text: "Service B uses SQLite.", Type: domain.ClaimTypeDecision, Confidence: 0.95, Status: domain.ClaimStatusActive, CreatedAt: at},
		{ID: "cl_c", Text: "Service C uses MySQL.", Type: domain.ClaimTypeFact, Confidence: 0.5, Status: domain.ClaimStatusActive, CreatedAt: at},
		{ID: "cl_d", Text: "Service D uses Redis.", Type: domain.ClaimTypeFact, Confidence: 0.8, Status: domain.ClaimStatusActive, CreatedAt: at},
	}
	if err := seed.Claims.Upsert(ctx, claims); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if err := seed.Claims.UpsertEvidence(ctx, []domain.ClaimEvidence{
		{ClaimID: "cl_a", EventID: "ev_a"}, {ClaimID: "cl_c", EventID: "ev_c"}, {ClaimID: "cl_d", EventID: "ev_d"},
	}); err != nil {
		t.Fatalf("evidence: %v", err)
	}
	db := raw(seed)
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		// A and B: the column defaults a pre-#598 write left; B has no evidence.
		{fmt.Sprintf(`UPDATE %s.claims SET trust_score = 0, trust_computed_at = NULL, trust_model_version = '' WHERE id IN ('cl_a', 'cl_b')`, ns), nil},
		// C: a measured zero, stamped by the model that computed it.
		{fmt.Sprintf(`UPDATE %s.claims SET trust_score = 0, trust_computed_at = $1, trust_model_version = $2 WHERE id = 'cl_c'`, ns), []any{scoredAt, trust.ModelVersion}},
		// D: scored before trust was versioned; rescoring it is a model change.
		{fmt.Sprintf(`UPDATE %s.claims SET trust_score = 0.61, trust_computed_at = NULL, trust_model_version = '' WHERE id = 'cl_d'`, ns), nil},
	} {
		if _, err := db.ExecContext(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, stmt.sql)
		}
	}

	// Reopening is the upgrade.
	conn := open()
	t.Cleanup(func() { _ = conn.Close() })
	db = raw(conn)

	a := readPgStoredTrust(t, db, ns, "cl_a")
	if a.version != trust.ModelVersion || !a.computedAt.Valid {
		t.Fatalf("cl_a stamp = (%q, %v), want scored under %s", a.version, a.computedAt, trust.ModelVersion)
	}
	if a.score <= 0.9 || a.score > 0.95 {
		t.Fatalf("cl_a trust = %v, want derived from one fresh evidence link: in (0.9, 0.95]", a.score)
	}
	if a.confidence != 0.95 || a.evidence != 1 {
		t.Fatalf("cl_a confidence/evidence = %v/%d, want 0.95/1 unchanged", a.confidence, a.evidence)
	}
	if b := readPgStoredTrust(t, db, ns, "cl_b"); b.score != 0 || b.version != "" || b.computedAt.Valid {
		t.Fatalf("cl_b = %+v, want left unscored: a belief with no evidence is not handed trust", b)
	}
	if c := readPgStoredTrust(t, db, ns, "cl_c"); c.score != 0 || !c.computedAt.Valid || !c.computedAt.Time.Equal(scoredAt) {
		t.Fatalf("cl_c = %+v, want the measured zero left as computed at %s", c, scoredAt)
	}
	if d := readPgStoredTrust(t, db, ns, "cl_d"); d.score != 0.61 || d.version != "" {
		t.Fatalf("cl_d = %+v, want the trust/v1 score left for recompute-trust --stale", d)
	}

	// A later open finds nothing to do and rewrites nothing.
	now = now.Add(time.Hour)
	again := open()
	defer func() { _ = again.Close() }()
	if got := readPgStoredTrust(t, raw(again), ns, "cl_a"); got.score != a.score || !got.computedAt.Time.Equal(a.computedAt.Time) {
		t.Fatalf("cl_a after a second open = %+v, want unchanged %+v", got, a)
	}
}

// #602 per tenant (ADR 0007): the reconciliation runs on each tenant's own
// connection, on the per-tenant pool and on the shared pool, where every
// request checks out a pinned *sql.Conn (openSharedTenantConn). Each tenant's
// never-scored belief is scored when that tenant opens, and the shared-pool
// path completes without leaking the pinned tenant.
func TestPostgres_OpenScoresNeverScoredBeliefsPerTenant(t *testing.T) {
	dsn := requireLiveDSN(t)
	ctx := context.Background()
	ns := fmt.Sprintf("mnemos_trust_tnt_%d", time.Now().UnixNano())
	open := func(t *testing.T, tenant string) *store.Conn {
		t.Helper()
		full := testdsn.WithNamespace(t, dsn, ns)
		if tenant != "" {
			full += "&tenant=" + tenant
		}
		conn, err := store.Open(ctx, full)
		if err != nil {
			t.Fatalf("store.Open(tenant=%q): %v", tenant, err)
		}
		return conn
	}
	base := open(t, "")
	t.Cleanup(func() {
		if db, ok := base.Raw.(pgExec); ok {
			if _, err := db.ExecContext(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %s CASCADE`, ns)); err != nil {
				t.Errorf("drop per-test namespace: %v", err)
			}
		}
		_ = base.Close()
	})

	at := time.Now().UTC().Add(-time.Hour)
	seed := func(t *testing.T, tenant, id string) {
		t.Helper()
		conn := open(t, tenant)
		defer func() { _ = conn.Close() }()
		ev := domain.Event{ID: "ev_" + id, RunID: "r", SchemaVersion: "v1", Content: "Source of " + id + ".",
			SourceInputID: "in_" + id, Timestamp: at, IngestedAt: at}
		if err := conn.Events.Append(ctx, ev); err != nil {
			t.Fatalf("append %s: %v", ev.ID, err)
		}
		if err := conn.Claims.Upsert(ctx, []domain.Claim{{ID: "cl_" + id, Text: "Belief " + id + " holds.",
			Type: domain.ClaimTypeDecision, Confidence: 0.95, Status: domain.ClaimStatusActive, CreatedAt: at}}); err != nil {
			t.Fatalf("upsert cl_%s: %v", id, err)
		}
		if err := conn.Claims.UpsertEvidence(ctx, []domain.ClaimEvidence{{ClaimID: "cl_" + id, EventID: "ev_" + id}}); err != nil {
			t.Fatalf("evidence cl_%s: %v", id, err)
		}
		db, ok := conn.Raw.(pgExec)
		if !ok {
			t.Fatalf("cannot exec on %T", conn.Raw)
		}
		// What a pre-#598 write left.
		if _, err := db.ExecContext(ctx, fmt.Sprintf(`UPDATE %s.claims SET trust_score = 0, trust_computed_at = NULL, trust_model_version = '' WHERE id = $1`, ns), "cl_"+id); err != nil {
			t.Fatalf("reset cl_%s: %v", id, err)
		}
	}
	scored := func(t *testing.T, conn *store.Conn, id string) domain.Claim {
		t.Helper()
		got, err := conn.Claims.ListByIDs(ctx, []string{"cl_" + id})
		if err != nil || len(got) != 1 {
			t.Fatalf("read cl_%s: %v (%d rows)", id, err, len(got))
		}
		return got[0]
	}

	for _, shared := range []bool{false, true} {
		mode := "per_tenant_pool"
		if shared {
			mode = "shared_pool"
		}
		t.Run(mode, func(t *testing.T) {
			if shared {
				t.Setenv("MNEMOS_PG_SHARED_POOL", "1")
			} else {
				t.Setenv("MNEMOS_PG_SHARED_POOL", "")
			}
			for _, tenant := range []string{"acme-" + mode, "globex-" + mode} {
				id := strings.ReplaceAll(tenant, "-", "_")
				seed(t, tenant, id)
				conn := open(t, tenant)
				c := scored(t, conn, id)
				_ = conn.Close()
				if c.TrustModelVersion != trust.ModelVersion || c.TrustComputedAt.IsZero() || c.TrustScore <= 0 {
					t.Fatalf("tenant %s: cl_%s = (trust %v, version %q, computed %v), want scored on the tenant's open",
						tenant, id, c.TrustScore, c.TrustModelVersion, c.TrustComputedAt)
				}
			}
		})
	}
}
