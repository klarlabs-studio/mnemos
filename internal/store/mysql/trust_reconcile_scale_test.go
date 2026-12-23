package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"os"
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

// digitsSQL and numbersSQL generate 0..99999 without a recursive CTE, whose
// default depth limit (1000) would stop it.
const digitsSQL = `(SELECT 0 AS d UNION ALL SELECT 1 UNION ALL SELECT 2 UNION ALL SELECT 3 UNION ALL SELECT 4
 UNION ALL SELECT 5 UNION ALL SELECT 6 UNION ALL SELECT 7 UNION ALL SELECT 8 UNION ALL SELECT 9)`

var numbersSQL = fmt.Sprintf(`(SELECT a.d + 10*b.d + 100*c.d + 1000*x.d + 10000*y.d AS n
 FROM %[1]s a, %[1]s b, %[1]s c, %[1]s x, %[1]s y)`, digitsSQL)

// TestMySQL_ReconcileOpenCostAt100k measures what the #602 reconciliation
// costs on open in a 100k-belief namespace: once with 1,000 never-scored
// beliefs to score, then the probe every later open runs, which must use
// idx_claims_trust_unscored rather than scan the claims. Opt-in: it seeds
// 100k rows. Durations are logged; only the plan and a generous bound are
// asserted, so a slow machine does not fail it.
func TestMySQL_ReconcileOpenCostAt100k(t *testing.T) {
	dsn := os.Getenv("TEST_MYSQL_DSN")
	if dsn == "" || os.Getenv("MNEMOS_TEST_RECONCILE_SCALE") == "" {
		t.Skip("set TEST_MYSQL_DSN and MNEMOS_TEST_RECONCILE_SCALE=1 to measure the #602 reconciliation at 100k beliefs")
	}
	ctx := context.Background()
	ns := fmt.Sprintf("mnemos_scale_%d", time.Now().UnixNano())
	conn, err := store.Open(ctx, testdsn.WithNamespace(t, dsn, ns))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	db, ok := conn.Raw.(*sql.DB)
	if !ok {
		t.Fatalf("cannot query on %T", conn.Raw)
	}
	t.Cleanup(func() {
		if _, err := db.ExecContext(context.Background(), "DROP DATABASE IF EXISTS `"+ns+"`"); err != nil {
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
	cols := myColumns(t, db, "claims")
	names := make([]string, len(cols))
	sel := make([]string, len(cols))
	for i, c := range cols {
		names[i] = "`" + c + "`"
		switch c {
		case "id":
			sel[i] = `CONCAT('cl_s', LPAD(g.n, 6, '0'))`
		case "text":
			sel[i] = `CONCAT('Scale belief number ', g.n)`
		case "trust_score":
			sel[i] = `0.8`
		case "trust_computed_at":
			sel[i] = `CURRENT_TIMESTAMP(6)`
		case "trust_model_version":
			sel[i] = `'` + trust.ModelVersion + `'`
		default:
			sel[i] = "s.`" + c + "`"
		}
	}
	for _, stmt := range []string{
		fmt.Sprintf("INSERT INTO claims (%s) SELECT %s FROM claims s, %s g WHERE s.id = 'cl_seed'",
			strings.Join(names, ", "), strings.Join(sel, ", "), numbersSQL),
		fmt.Sprintf("INSERT INTO claim_evidence (claim_id, event_id, created_at) SELECT CONCAT('cl_s', LPAD(g.n, 6, '0')), 'ev_seed', CURRENT_TIMESTAMP(6) FROM %s g",
			numbersSQL),
		// The first 1,000 hold what a pre-v0.140.0 write left.
		"UPDATE claims SET trust_score = 0, trust_computed_at = NULL, trust_model_version = '' WHERE id >= 'cl_s000000' AND id < 'cl_s001000'",
		"ANALYZE TABLE claims, claim_evidence",
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed: %v\n%s", err, stmt)
		}
	}

	start := time.Now()
	n, err := scoreUnscoredTrust(ctx, db)
	first := time.Since(start)
	if err != nil || n != 1000 {
		t.Fatalf("first pass scored %d, %v; want the 1000 never-scored beliefs", n, err)
	}
	var report strings.Builder
	fmt.Fprintf(&report, "mysql, %d beliefs: scoring 1000 never-scored took %s\n", scaleBeliefs+1, first)
	type probeResult struct {
		label   string
		probe   time.Duration
		keys    []string
		without time.Duration
	}
	var results []probeResult
	measure := func(label string) {
		start := time.Now()
		n, err := scoreUnscoredTrust(ctx, db)
		probe := time.Since(start)
		if err != nil || n != 0 {
			t.Fatalf("%s: the probe scored %d, %v; want nothing left", label, n, err)
		}
		r := probeResult{label: label, probe: probe,
			keys:    myChosenKeys(t, db, "c", unscoredProbeSQL, "", unscoredTrustBatch),
			without: bestOf(t, db, ignoreUnscoredIndex(unscoredProbeSQL), "", unscoredTrustBatch)}
		results = append(results, r)
		fmt.Fprintf(&report, "  %s: probe %s, key chosen on claims %v; best of 5 with idx_claims_trust_unscored ignored %s, with it %s\n",
			label, r.probe, r.keys, r.without, bestOf(t, db, unscoredProbeSQL, "", unscoredTrustBatch))
	}
	measure("fully scored")
	// Half the beliefs become measured zeros: trust 0, but computed and
	// versioned, so outside the selection and inside idx_claims_trust_score.
	for _, stmt := range []string{
		"UPDATE claims SET trust_score = 0 WHERE id BETWEEN 'cl_s000000' AND 'cl_s099999' AND RIGHT(id, 1) IN ('0', '2', '4', '6', '8')",
		"ANALYZE TABLE claims",
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("measured zeros: %v\n%s", err, stmt)
		}
	}
	measure("half measured zeros")
	writeScaleReport(t, report.String())
	for _, r := range results {
		// Fully scored, the planner may prefer idx_claims_trust_score: few
		// rows hold trust 0 and either index is fast. With many measured
		// zeros that index stops being selective; measured at 100k with half
		// of them, the probe took 53ms without idx_claims_trust_unscored and
		// 1.6ms with it, so there it must be the chosen key.
		if r.label == "half measured zeros" && !slices.Contains(r.keys, "idx_claims_trust_unscored") {
			t.Errorf("%s: the probe uses %v, not idx_claims_trust_unscored", r.label, r.keys)
		}
		if r.probe > 2*time.Second {
			t.Errorf("%s: the probe took %s, want well under 2s", r.label, r.probe)
		}
	}
}

// ignoreUnscoredIndex is the probe as it runs without idx_claims_trust_unscored.
func ignoreUnscoredIndex(query string) string {
	return strings.Replace(query, "FROM claims c", "FROM claims c IGNORE INDEX (idx_claims_trust_unscored)", 1)
}

// bestOf runs query five times and returns the fastest, reading every row.
func bestOf(t *testing.T, db *sql.DB, query string, args ...any) time.Duration {
	t.Helper()
	best := time.Duration(-1)
	for range 5 {
		start := time.Now()
		rows, err := db.QueryContext(context.Background(), query, args...)
		if err != nil {
			t.Fatalf("time query: %v", err)
		}
		for rows.Next() {
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			t.Fatalf("time query: %v", err)
		}
		if d := time.Since(start); best < 0 || d < best {
			best = d
		}
	}
	return best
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

func myColumns(t *testing.T, db *sql.DB, table string) []string {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), `SELECT COLUMN_NAME FROM information_schema.COLUMNS
		WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ? AND EXTRA NOT LIKE '%GENERATED%' ORDER BY ORDINAL_POSITION`, table)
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
		t.Fatalf("no columns found for %s", table)
	}
	return out
}

// myChosenKeys returns the index or indexes EXPLAIN says the probe uses on
// the table with the given alias: the key column, not possible_keys. An
// index merge lists several, comma-separated.
func myChosenKeys(t *testing.T, db *sql.DB, alias, query string, args ...any) []string {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), "EXPLAIN "+query, args...)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for rows.Next() {
		vals := make([]sql.NullString, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		row := map[string]string{}
		for i, c := range cols {
			row[strings.ToLower(c)] = vals[i].String
		}
		if row["table"] != alias || row["key"] == "" {
			continue
		}
		keys = append(keys, strings.Split(row["key"], ",")...)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return keys
}
