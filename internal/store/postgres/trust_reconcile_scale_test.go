package postgres

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/store"
	"go.klarlabs.de/mnemos/internal/testdsn"
	"go.klarlabs.de/mnemos/internal/trust"
)

// scaleBeliefs is the brain size the on-open reconciliation is measured at.
const scaleBeliefs = 100000

// digitsSQL and numbersSQL generate 0..99999 without a recursive CTE or a
// server function, so the same text runs on Postgres and MySQL.
const digitsSQL = `(SELECT 0 AS d UNION ALL SELECT 1 UNION ALL SELECT 2 UNION ALL SELECT 3 UNION ALL SELECT 4
 UNION ALL SELECT 5 UNION ALL SELECT 6 UNION ALL SELECT 7 UNION ALL SELECT 8 UNION ALL SELECT 9)`

var numbersSQL = fmt.Sprintf(`(SELECT a.d + 10*b.d + 100*c.d + 1000*x.d + 10000*y.d AS n
 FROM %[1]s a, %[1]s b, %[1]s c, %[1]s x, %[1]s y)`, digitsSQL)

// TestPostgres_ReconcileOpenCostAt100k measures what the #602 reconciliation
// costs on open in a 100k-belief namespace: once with 1,000 never-scored
// beliefs to score, then the probe every later open runs, which must use
// idx_claims_trust_unscored rather than scan the claims. Opt-in: it seeds
// 100k rows. Durations are logged; only the plan and a generous bound are
// asserted, so a slow machine does not fail it.
func TestPostgres_ReconcileOpenCostAt100k(t *testing.T) {
	dsn := os.Getenv("TEST_POSTGRES_DSN")
	if dsn == "" || os.Getenv("MNEMOS_TEST_RECONCILE_SCALE") == "" {
		t.Skip("set TEST_POSTGRES_DSN and MNEMOS_TEST_RECONCILE_SCALE=1 to measure the #602 reconciliation at 100k beliefs")
	}
	ctx := context.Background()
	ns := fmt.Sprintf("mnemos_scale_%d", time.Now().UnixNano())
	conn, err := store.Open(ctx, testdsn.WithNamespace(t, dsn, ns))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	db, ok := conn.Raw.(pgQuerier)
	if !ok {
		t.Fatalf("cannot query on %T", conn.Raw)
	}
	t.Cleanup(func() {
		if _, err := db.ExecContext(context.Background(), fmt.Sprintf(`DROP SCHEMA IF EXISTS %s CASCADE`, ns)); err != nil {
			t.Errorf("drop scale namespace: %v", err)
		}
		_ = conn.Close()
	})

	at := time.Now().UTC().Add(-time.Hour)
	if err := conn.Events.Append(ctx, domain.Event{ID: "ev_seed", RunID: "r", SchemaVersion: "v1",
		Content: "Scale fixture source.", SourceInputID: "in_seed", Timestamp: at, IngestedAt: at}); err != nil {
		t.Fatalf("seed event: %v", err)
	}
	if err := conn.Claims.Upsert(ctx, []domain.Claim{{ID: "cl_seed", Text: "Scale fixture belief.",
		Type: domain.ClaimTypeFact, Confidence: 0.8, Status: domain.ClaimStatusActive, CreatedAt: at}}); err != nil {
		t.Fatalf("seed claim: %v", err)
	}
	cols := pgColumns(t, db, ns, "claims")
	sel := make([]string, len(cols))
	for i, c := range cols {
		switch c {
		case "id":
			sel[i] = `'cl_s' || lpad(g.n::text, 6, '0')`
		case "text":
			sel[i] = `'Scale belief number ' || g.n`
		case "trust_score":
			sel[i] = `0.8`
		case "trust_computed_at":
			sel[i] = `now()`
		case "trust_model_version":
			sel[i] = `'` + trust.ModelVersion + `'`
		default:
			sel[i] = "s." + c
		}
	}
	for _, stmt := range []string{
		fmt.Sprintf(`INSERT INTO %s (%s) SELECT %s FROM %s s, %s g WHERE s.id = 'cl_seed'`,
			qualify(ns, "claims"), strings.Join(cols, ", "), strings.Join(sel, ", "), qualify(ns, "claims"), numbersSQL),
		fmt.Sprintf(`INSERT INTO %s (claim_id, event_id, created_at) SELECT 'cl_s' || lpad(g.n::text, 6, '0'), 'ev_seed', now() FROM %s g`,
			qualify(ns, "claim_evidence"), numbersSQL),
		// The first 1,000 hold what a pre-v0.140.0 write left.
		fmt.Sprintf(`UPDATE %s SET trust_score = 0, trust_computed_at = NULL, trust_model_version = '' WHERE id >= 'cl_s000000' AND id < 'cl_s001000'`,
			qualify(ns, "claims")),
		fmt.Sprintf(`ANALYZE %s`, qualify(ns, "claims")),
		fmt.Sprintf(`ANALYZE %s`, qualify(ns, "claim_evidence")),
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed: %v\n%s", err, stmt)
		}
	}

	start := time.Now()
	n, err := scoreUnscoredTrust(ctx, db, ns)
	first := time.Since(start)
	if err != nil || n != 1000 {
		t.Fatalf("first pass scored %d, %v; want the 1000 never-scored beliefs", n, err)
	}
	var report strings.Builder
	fmt.Fprintf(&report, "postgres, %d beliefs: scoring 1000 never-scored took %s\n", scaleBeliefs+1, first)
	type probeResult struct {
		label   string
		probe   time.Duration
		indexes []string
	}
	var results []probeResult
	measure := func(label string) {
		start := time.Now()
		n, err := scoreUnscoredTrust(ctx, db, ns)
		probe := time.Since(start)
		if err != nil || n != 0 {
			t.Fatalf("%s: the probe scored %d, %v; want nothing left", label, n, err)
		}
		r := probeResult{label: label, probe: probe, indexes: pgChosenIndexes(t, db, unscoredProbeSQL(ns), "", unscoredTrustBatch)}
		results = append(results, r)
		fmt.Fprintf(&report, "  %s: probe %s, indexes the plan scans %v\n", label, r.probe, r.indexes)
	}
	measure("fully scored")
	// Half the beliefs become measured zeros: trust 0, but computed and
	// versioned, so outside the selection and inside idx_claims_trust_score.
	for _, stmt := range []string{
		fmt.Sprintf(`UPDATE %s SET trust_score = 0 WHERE id BETWEEN 'cl_s000000' AND 'cl_s099999' AND right(id, 1) IN ('0', '2', '4', '6', '8')`, qualify(ns, "claims")),
		fmt.Sprintf(`ANALYZE %s`, qualify(ns, "claims")),
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("measured zeros: %v\n%s", err, stmt)
		}
	}
	measure("half measured zeros")
	writeScaleReport(t, report.String())
	for _, r := range results {
		if !slices.Contains(r.indexes, "idx_claims_trust_unscored") {
			t.Errorf("%s: the probe does not scan idx_claims_trust_unscored (it scans %v), so every open reads the claims", r.label, r.indexes)
		}
		if r.probe > 2*time.Second {
			t.Errorf("%s: the probe took %s, want well under 2s", r.label, r.probe)
		}
	}
}

func writeScaleReport(t *testing.T, report string) {
	t.Helper()
	t.Log(report)
	// go test hides a passing test's log unless -v; the integration script
	// runs without it, so the measurement can also go to a file.
	path := os.Getenv("MNEMOS_TEST_RECONCILE_SCALE_REPORT")
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("open scale report: %v", err)
	}
	_, werr := f.WriteString(report)
	if cerr := f.Close(); werr != nil || cerr != nil {
		t.Fatalf("write scale report: %v %v", werr, cerr)
	}
}

func pgColumns(t *testing.T, db pgQuerier, ns, table string) []string {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), `SELECT column_name FROM information_schema.columns
		WHERE table_schema = $1 AND table_name = $2 AND is_generated = 'NEVER' ORDER BY ordinal_position`, ns, table)
	if err != nil {
		t.Fatalf("columns of %s: %v", table, err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		t.Fatalf("no columns found for %s.%s", ns, table)
	}
	return out
}

// planIndexRE matches the plan nodes that scan an index and captures its name.
var planIndexRE = regexp.MustCompile(`(?:Index Scan using|Index Only Scan using|Bitmap Index Scan on) (\S+)`)

// pgChosenIndexes returns the indexes the plan of query scans: the plan
// nodes, not the indexes that merely exist.
func pgChosenIndexes(t *testing.T, db pgQuerier, query string, args ...any) []string {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), "EXPLAIN "+query, args...)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		for _, m := range planIndexRE.FindAllStringSubmatch(line, -1) {
			out = append(out, m[1])
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
