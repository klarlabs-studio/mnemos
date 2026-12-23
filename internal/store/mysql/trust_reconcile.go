package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"time"

	"go.klarlabs.de/mnemos/internal/clock"
	"go.klarlabs.de/mnemos/internal/trust"
)

// unscoredTrustBatch bounds one reconciliation step, so its cost never grows
// with the brain and a pass interrupted part-way resumes on the next open.
const unscoredTrustBatch = 500

// reconcileUnscoredTrust scores the beliefs whose trust was never computed
// (#602), as the SQLite and Postgres providers do on open. Until #598
// (v0.140.0) MCP remember, remember_belief, CLI extract and the id-addressed
// belief writes stored a claim and linked its evidence without rescoring it,
// so those rows still hold the column defaults: trust 0, no computed-at
// instant, no model version. Recall reads that stored zero as a measured one.
//
// It selects only beliefs that were never scored and that have at least one
// evidence link to a stored episode, and scores them with the same scoped
// recompute every write runs. A belief with no evidence keeps its zero; a
// measured or versioned score is left to `recompute-trust --stale`.
// Confidence, evidence and history are not written. A failure is logged and
// retried on the next open, never a reason to refuse the store.
func reconcileUnscoredTrust(ctx context.Context, db *sql.DB) {
	n, err := scoreUnscoredTrust(ctx, db)
	if err != nil {
		slog.Warn("never-scored beliefs not reconciled yet; they read trust 0 until a later open finishes",
			"scored", n, "error", err)
		return
	}
	if n > 0 {
		slog.Info("scored beliefs written before v0.140.0 left unscored", "scored", n)
	}
}

func scoreUnscoredTrust(ctx context.Context, db *sql.DB) (int, error) {
	repo := ClaimRepository{db: db}
	scoring := trust.Scorer(clock.Now().UTC().Truncate(time.Microsecond))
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
// persist. idx_claims_trust_unscored (schema.sql) leads with
// trust_model_version, so once every row is versioned the probe finds nothing
// without scanning the claims.
func unscoredEvidencedClaimIDs(ctx context.Context, db *sql.DB, after string, limit int) ([]string, error) {
	rows, err := db.QueryContext(ctx, unscoredProbeSQL, after, limit)
	if err != nil {
		return nil, fmt.Errorf("select never-scored beliefs: %w", err)
	}
	defer func() { _ = rows.Close() }()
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

// unscoredProbeSQL is the page query of the reconciliation: the id cursor,
// then the page size. The scale test explains this exact statement.
const unscoredProbeSQL = `
SELECT c.id FROM claims c
WHERE c.trust_model_version = ''
  AND c.trust_computed_at IS NULL
  AND c.trust_score = 0
  AND c.id > ?
  AND EXISTS (
    SELECT 1 FROM claim_evidence ce
    JOIN events e ON e.id = ce.event_id
    WHERE ce.claim_id = c.id
  )
ORDER BY c.id
LIMIT ?`
