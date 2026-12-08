package sqlite

import (
	"context"
	"database/sql"
	"fmt"

	"go.klarlabs.de/mnemos/internal/clock"
	"go.klarlabs.de/mnemos/internal/trust"
)

// unscoredTrustBatch bounds one reconciliation step, so its cost never grows
// with the brain and a pass interrupted part-way resumes on the next open.
const unscoredTrustBatch = 500

// reconcileUnscoredTrust scores the beliefs whose trust was never computed
// (#602). Until #598 (v0.140.0) MCP remember, remember_belief, CLI extract and
// the id-addressed belief writes stored a claim and linked its evidence
// without rescoring it, so those rows still hold the column defaults: trust 0,
// no computed-at instant, no model version. #598 fixed the writes, not the rows
// already written, and recall reads the stored zero as a measured one — so an
// upgraded brain reported trust 0 and graded its own well-evidenced decisions
// insufficient while a fresh brain holding the same records did not.
//
// It runs on every open, like backfillClaimTextKeys. What it selects is narrow
// on purpose:
//
//   - never scored: trust 0, and neither a computed-at instant nor a model
//     version. A row any model ever scored carries a version or a non-zero
//     score and is left to `recompute-trust --stale`, the deliberate path for
//     a model change.
//   - evidenced: at least one live evidence link to a stored episode. Trust is
//     derived from that evidence (trust.At over confidence, independent
//     sources and freshness, the same scoped recompute every write runs). A
//     belief with no evidence has nothing to derive it from, so it keeps its
//     zero rather than being handed its confidence as trust.
//
// Nothing else is written: confidence, evidence and history are untouched,
// and each scored row is stamped with the model and instant, so it is never
// selected again. A failure is reported by the caller and retried on the next
// open; it never makes the brain unopenable.
func reconcileUnscoredTrust(db *sql.DB) (int, error) {
	// The partial index keeps the per-open check proportional to the rows
	// that might need it, not to the brain. It is created here rather than in
	// the schema block because trust_computed_at only exists once migrate has
	// added it to a pre-v27 brain.
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS idx_claims_trust_unscored ON claims(id) WHERE trust_computed_at = ''`); err != nil {
		return 0, fmt.Errorf("create unscored-trust index: %w", err)
	}
	ctx := context.Background()
	repo := NewClaimRepository(db)
	scoring := trust.Scorer(clock.Now().UTC())
	scored, after := 0, ""
	for {
		ids, err := unscoredEvidencedClaimIDs(ctx, db, after, unscoredTrustBatch)
		if err != nil {
			return scored, err
		}
		if len(ids) == 0 {
			return scored, nil
		}
		n, err := repo.RecomputeTrustForClaims(ctx, ids, scoring)
		if err != nil {
			return scored, fmt.Errorf("score never-scored beliefs: %w", err)
		}
		scored += n
		after = ids[len(ids)-1]
	}
}

// unscoredEvidencedClaimIDs pages through the never-scored, evidenced claims
// in id order. A scored row carries a model version and leaves the selection;
// the id cursor additionally guarantees the pass ends even if a write did not
// persist, instead of selecting the same rows forever.
func unscoredEvidencedClaimIDs(ctx context.Context, db *sql.DB, after string, limit int) ([]string, error) {
	rows, err := db.QueryContext(ctx, `
SELECT c.id FROM claims c
WHERE c.trust_computed_at = ''
  AND c.trust_model_version = ''
  AND c.trust_score = 0
  AND c.id > ?
  AND EXISTS (
    SELECT 1 FROM claim_evidence ce
    JOIN events e ON e.id = ce.event_id
    WHERE ce.claim_id = c.id
  )
ORDER BY c.id
LIMIT ?`, after, limit)
	if err != nil {
		return nil, fmt.Errorf("select never-scored beliefs: %w", err)
	}
	defer closeRows(rows)
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan never-scored belief: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate never-scored beliefs: %w", err)
	}
	return ids, nil
}
