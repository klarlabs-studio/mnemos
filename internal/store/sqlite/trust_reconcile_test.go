package sqlite

import (
	"path/filepath"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/clock"
	"go.klarlabs.de/mnemos/internal/trust"
)

type storedTrust struct {
	score      float64
	computedAt string
	version    string
	confidence float64
	evidence   int
}

func readStoredTrust(t *testing.T, path, id string) storedTrust {
	t.Helper()
	db, err := open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = db.Close() }()
	var s storedTrust
	if err := db.QueryRow(`SELECT trust_score, trust_computed_at, trust_model_version, confidence,
		(SELECT COUNT(*) FROM claim_evidence WHERE claim_id = claims.id) FROM claims WHERE id = ?`, id).
		Scan(&s.score, &s.computedAt, &s.version, &s.confidence, &s.evidence); err != nil {
		t.Fatalf("read %s: %v", id, err)
	}
	return s
}

// #602: opening a brain scores exactly the beliefs that were never scored and
// have evidence to score them from, and nothing else.
func TestOpen_ScoresOnlyNeverScoredEvidencedBeliefs(t *testing.T) {
	now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	t.Cleanup(clock.Install(func() time.Time { return now }))

	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	const at = "2026-12-08T08:00:00Z"
	scoredAt := "2026-12-01T00:00:00Z"
	for _, stmt := range []string{
		`INSERT INTO events (id, run_id, schema_version, content, source_input_id, timestamp, metadata_json, ingested_at)
		 VALUES ('ev_a', 'r', 'v1', 'Service A uses PostgreSQL.', 'in_a', '` + at + `', '{}', '` + at + `')`,
		`INSERT INTO events (id, run_id, schema_version, content, source_input_id, timestamp, metadata_json, ingested_at)
		 VALUES ('ev_c', 'r', 'v1', 'Service C uses MySQL.', 'in_c', '` + at + `', '{}', '` + at + `')`,
		`INSERT INTO events (id, run_id, schema_version, content, source_input_id, timestamp, metadata_json, ingested_at)
		 VALUES ('ev_d', 'r', 'v1', 'Service D uses Redis.', 'in_d', '` + at + `', '{}', '` + at + `')`,
		// A: written by a pre-#598 remember — the column defaults, one evidence link.
		`INSERT INTO claims (id, text, type, confidence, status, created_at) VALUES ('cl_a', 'Service A uses PostgreSQL.', 'decision', 0.95, 'active', '` + at + `')`,
		`INSERT INTO claim_evidence (claim_id, event_id) VALUES ('cl_a', 'ev_a')`,
		// B: never scored and no evidence: nothing to derive trust from.
		`INSERT INTO claims (id, text, type, confidence, status, created_at) VALUES ('cl_b', 'Service B uses SQLite.', 'decision', 0.95, 'active', '` + at + `')`,
		// C: a measured zero — scored by a model, which stamped it.
		`INSERT INTO claims (id, text, type, confidence, status, created_at, trust_score, trust_computed_at, trust_model_version)
		 VALUES ('cl_c', 'Service C uses MySQL.', 'fact', 0.0, 'active', '` + at + `', 0, '` + scoredAt + `', '` + trust.ModelVersion + `')`,
		`INSERT INTO claim_evidence (claim_id, event_id) VALUES ('cl_c', 'ev_c')`,
		// D: scored before trust was versioned (trust/v1). Rescoring it is a
		// model change, left to recompute-trust --stale.
		`INSERT INTO claims (id, text, type, confidence, status, created_at, trust_score) VALUES ('cl_d', 'Service D uses Redis.', 'fact', 0.8, 'active', '` + at + `', 0.61)`,
		`INSERT INTO claim_evidence (claim_id, event_id) VALUES ('cl_d', 'ev_d')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seed: %v\n%s", err, stmt)
		}
	}
	_ = db.Close()

	// Reopening is the upgrade.
	a := readStoredTrust(t, path, "cl_a")
	if a.version != trust.ModelVersion || a.computedAt == "" {
		t.Fatalf("cl_a stamp = (%q, %q), want scored under %s", a.version, a.computedAt, trust.ModelVersion)
	}
	if a.score <= 0.9 || a.score > 0.95 {
		t.Fatalf("cl_a trust = %v, want derived from one fresh evidence link: in (0.9, 0.95]", a.score)
	}
	if a.confidence != 0.95 || a.evidence != 1 {
		t.Fatalf("cl_a confidence/evidence = %v/%d, want 0.95/1 unchanged", a.confidence, a.evidence)
	}

	if b := readStoredTrust(t, path, "cl_b"); b.score != 0 || b.version != "" || b.computedAt != "" {
		t.Fatalf("cl_b = %+v, want left unscored: a belief with no evidence is not handed trust", b)
	}
	if c := readStoredTrust(t, path, "cl_c"); c.score != 0 || c.computedAt != scoredAt {
		t.Fatalf("cl_c = %+v, want the measured zero left as computed at %s", c, scoredAt)
	}
	if d := readStoredTrust(t, path, "cl_d"); d.score != 0.61 || d.version != "" {
		t.Fatalf("cl_d = %+v, want the trust/v1 score left for recompute-trust --stale", d)
	}

	// A later open finds nothing to do and rewrites nothing.
	now = now.Add(time.Hour)
	if again := readStoredTrust(t, path, "cl_a"); again != a {
		t.Fatalf("cl_a after a second open = %+v, want unchanged %+v", again, a)
	}
}
