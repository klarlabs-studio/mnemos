package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/store"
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
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	conn, err := store.Open(ctx, dsn+sep+"namespace="+ns)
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
	start = time.Now()
	n, err = scoreUnscoredTrust(ctx, db)
	probe := time.Since(start)
	if err != nil || n != 0 {
		t.Fatalf("second pass scored %d, %v; want nothing left", n, err)
	}
	plan := myExplain(t, db, unscoredProbeSQL, "", unscoredTrustBatch)
	report := fmt.Sprintf("%s, %d beliefs: scoring 1000 took %s; the probe of a fully scored namespace took %s\nplan:\n%s\n",
		"mysql", scaleBeliefs+1, first, probe, plan)
	t.Log(report)
	// go test hides a passing test's log unless -v; the integration script
	// runs without it, so the measurement can also go to a file.
	if path := os.Getenv("MNEMOS_TEST_RECONCILE_SCALE_REPORT"); path != "" {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatalf("open scale report: %v", err)
		}
		_, werr := f.WriteString(report)
		if cerr := f.Close(); werr != nil || cerr != nil {
			t.Fatalf("write scale report: %v %v", werr, cerr)
		}
	}
	if !strings.Contains(plan, "idx_claims_trust_unscored") {
		t.Errorf("the probe does not use idx_claims_trust_unscored, so every open scans the claims:\n%s", plan)
	}
	if probe > 2*time.Second {
		t.Errorf("the probe of a scored 100k namespace took %s, want well under 2s", probe)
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

// myExplain returns every row of the EXPLAIN output, all columns, one line
// per row: the index chosen is in the key column.
func myExplain(t *testing.T, db *sql.DB, query string, args ...any) string {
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
	var lines []string
	for rows.Next() {
		vals := make([]sql.NullString, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		parts := make([]string, len(cols))
		for i, v := range vals {
			parts[i] = cols[i] + "=" + v.String
		}
		lines = append(lines, strings.Join(parts, " "))
	}
	return strings.Join(lines, "\n")
}
