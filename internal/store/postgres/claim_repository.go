package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"go.klarlabs.de/mnemos/internal/clock"
	"go.klarlabs.de/mnemos/internal/domain"
)

// ClaimRepository persists claims, claim evidence links, and
// claim_status_history. Trust scoring (RecomputeTrust /
// AverageTrust / CountClaimsBelowTrust) is implemented so this
// repository satisfies ports.TrustScorer.
type ClaimRepository struct {
	db pgQuerier
	ns string
}

// claimUpsertSQL is the claim write statement, namespace-qualified.
//
// It lives in its own function so the projection guard
// (TestClaimProjection_* in claim_projection_guard_test.go) can parse the
// statement the repository actually executes rather than a copy that
// would drift from it — the very failure mode the guard exists to catch.
// Every column in the ON CONFLICT set is rewritten from whatever a read
// returned, so a column here that claimColumnNames omits is silently
// zeroed by any read-modify-write pass.
//
// The scope, provenance and visibility columns all resolve a conflict with
// "the incoming value wins ONLY when it carries one" rather than a plain
// EXCLUDED assignment. The reason is #334's, generalised: no ingest path
// produces any of these (extraction sets none of them), and every partial
// writer — POST /v1/beliefs and the gRPC WriteBeliefs equivalent build a claim
// field-by-field from a request whose scope, citation_count, last_executed and
// provenance_rationale fields do not even exist — therefore carries a zero. A
// blind EXCLUDED would let any such write silently ERASE a scope set by
// markdown import or consolidate/promote, an audience set explicitly through
// the API, or provenance that nothing can reconstruct. The reverse risk is
// bounded and recoverable: a stale value is overwritten by supplying the new
// one, since a non-empty incoming value always wins. Clearing a value back to
// empty is not expressible through the upsert — as with verify_count, that
// needs a statement that owns the column.
//
// This diverges from SQLite, which assigns these blindly and therefore still
// carries the erase hazard. Mirroring the hazard for symmetry's sake was the
// alternative, and #340 already set the precedent against it by declining to
// copy Postgres's lifecycle rule to MySQL.
func claimUpsertSQL(ns string) string {
	return fmt.Sprintf(`
INSERT INTO %s (id, text, type, confidence, status, created_at, created_by, valid_from, trust_score, valid_to, half_life_days, lifecycle, subject_class, durability, confidence_components,
                test_id, test_requirement_ref, test_author, test_last_modified, test_last_run_at, test_pass_count, test_fail_count,
                scope_service, scope_env, scope_team,
                source_document, source_type, source_authority, liveness, last_executed, citation_count, provenance_rationale, visibility, half_life_classifier, text_key, merged_into, extracted_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 0, NULL, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20,
        $21, $22, $23,
        $24, $25, $26, $27, $28, $29, $30, $31, $32, $33, $34, $35)
ON CONFLICT (id) DO UPDATE SET
  text = EXCLUDED.text,
  type = EXCLUDED.type,
  confidence = EXCLUDED.confidence,
  status = EXCLUDED.status,
  valid_from = EXCLUDED.valid_from,
  half_life_days = CASE WHEN EXCLUDED.half_life_days > 0 THEN EXCLUDED.half_life_days ELSE claims.half_life_days END,
  -- Preserved on empty for the same reason: a writer carrying no classifier
  -- verdict must not erase one, or coverage would decay under write traffic.
  half_life_classifier = CASE WHEN EXCLUDED.half_life_classifier <> '' THEN EXCLUDED.half_life_classifier ELSE claims.half_life_classifier END,
  -- A merge redirect survives a write that carries none: re-extraction rebuilds
  -- a claim from its text and never sets merged_into (#387).
  merged_into = CASE WHEN EXCLUDED.merged_into <> '' THEN EXCLUDED.merged_into ELSE claims.merged_into END,
  -- The extractor that produced the claim (#445, ADR 0029 point 3) survives a
  -- write that carries none: maintenance passes and API writers never set it.
  extracted_by = CASE WHEN EXCLUDED.extracted_by <> '' THEN EXCLUDED.extracted_by ELSE claims.extracted_by END,
  lifecycle = EXCLUDED.lifecycle,
  subject_class = EXCLUDED.subject_class,
  durability = EXCLUDED.durability,
  confidence_components = EXCLUDED.confidence_components,
  test_id = EXCLUDED.test_id,
  test_requirement_ref = EXCLUDED.test_requirement_ref,
  test_author = EXCLUDED.test_author,
  test_last_modified = EXCLUDED.test_last_modified,
  test_last_run_at = EXCLUDED.test_last_run_at,
  test_pass_count = EXCLUDED.test_pass_count,
  test_fail_count = EXCLUDED.test_fail_count,
  scope_service = CASE WHEN EXCLUDED.scope_service <> '' THEN EXCLUDED.scope_service ELSE claims.scope_service END,
  scope_env = CASE WHEN EXCLUDED.scope_env <> '' THEN EXCLUDED.scope_env ELSE claims.scope_env END,
  scope_team = CASE WHEN EXCLUDED.scope_team <> '' THEN EXCLUDED.scope_team ELSE claims.scope_team END,
  source_document = CASE WHEN EXCLUDED.source_document <> '' THEN EXCLUDED.source_document ELSE claims.source_document END,
  source_type = CASE WHEN EXCLUDED.source_type <> '' THEN EXCLUDED.source_type ELSE claims.source_type END,
  source_authority = CASE WHEN EXCLUDED.source_authority > 0 THEN EXCLUDED.source_authority ELSE claims.source_authority END,
  liveness = CASE WHEN EXCLUDED.liveness <> '' THEN EXCLUDED.liveness ELSE claims.liveness END,
  last_executed = CASE WHEN EXCLUDED.last_executed IS NOT NULL THEN EXCLUDED.last_executed ELSE claims.last_executed END,
  citation_count = CASE WHEN EXCLUDED.citation_count > 0 THEN EXCLUDED.citation_count ELSE claims.citation_count END,
  provenance_rationale = CASE WHEN EXCLUDED.provenance_rationale <> '' THEN EXCLUDED.provenance_rationale ELSE claims.provenance_rationale END,
  visibility = CASE WHEN EXCLUDED.visibility <> '' THEN EXCLUDED.visibility ELSE claims.visibility END,
  -- Always the incoming text's key: text is overwritten above, and a stale key
  -- would let the duplicate check match words the claim no longer says.
  text_key = EXCLUDED.text_key`, qualify(ns, "claims"))
}

// Upsert satisfies the corresponding ports method.
func (r ClaimRepository) Upsert(ctx context.Context, claims []domain.Claim) error {
	return r.upsertWithReason(ctx, claims, "", "", false)
}

// UpsertWithReason satisfies the corresponding ports method.
func (r ClaimRepository) UpsertWithReason(ctx context.Context, claims []domain.Claim, reason string) error {
	return r.upsertWithReason(ctx, claims, reason, "", false)
}

// UpsertWithReasonAs satisfies the corresponding ports method.
func (r ClaimRepository) UpsertWithReasonAs(ctx context.Context, claims []domain.Claim, reason, changedBy string) error {
	return r.upsertWithReason(ctx, claims, reason, changedBy, false)
}

// UpsertAssertingStatusAs satisfies the corresponding ports method.
func (r ClaimRepository) UpsertAssertingStatusAs(ctx context.Context, claims []domain.Claim, reason, changedBy string) error {
	return r.upsertWithReason(ctx, claims, reason, changedBy, true)
}

// upsertWithReason satisfies the corresponding ports method.
func (r ClaimRepository) upsertWithReason(ctx context.Context, claims []domain.Claim, reason, changedBy string, assert bool) error {
	if len(claims) == 0 {
		return nil
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin claim upsert tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	now := clock.Now().UTC()
	upsert := claimUpsertSQL(r.ns)
	historyInsert := fmt.Sprintf(`
INSERT INTO %s (claim_id, from_status, to_status, changed_at, reason, changed_by)
VALUES ($1, $2, $3, $4, $5, $6)`, qualify(r.ns, "claim_status_history"))
	priorQuery := fmt.Sprintf(`SELECT status FROM %s WHERE id = $1`, qualify(r.ns, "claims"))

	for _, claim := range claims {
		if err := claim.Validate(); err != nil {
			return fmt.Errorf("invalid claim %s: %w", claim.ID, err)
		}
		var priorStatus string
		err := tx.QueryRowContext(ctx, priorQuery, claim.ID).Scan(&priorStatus)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("look up prior status for %s: %w", claim.ID, err)
		}
		priorInputs, err := r.readTrustInputs(ctx, tx, claim.ID)
		if err != nil {
			return err
		}

		validFrom := claim.ValidFrom
		if validFrom.IsZero() {
			validFrom = claim.CreatedAt
		}
		if _, err := tx.ExecContext(ctx, upsert,
			claim.ID, claim.Text, string(claim.Type), claim.Confidence,
			string(claim.Status), claim.CreatedAt.UTC(), actorOr(claim.CreatedBy),
			validFrom.UTC(), claim.HalfLifeDays, string(claim.Lifecycle), string(claim.SubjectClass),
			string(claim.Durability.Normalized()),
			// The conflict rule for the column, applied against the row read
			// FOR UPDATE in this transaction (domain.UpsertComponents).
			encodeConfidenceComponents(domain.UpsertComponents(claim.ConfidenceComponents, priorInputs.components)),
			claim.TestID, claim.TestRequirementRef, claim.TestAuthor,
			nullTime(claim.TestLastModified), nullTime(claim.TestLastRunAt),
			claim.TestPassCount, claim.TestFailCount,
			claim.Scope.Service, claim.Scope.Env, claim.Scope.Team,
			claim.SourceDocument, string(claim.SourceType), claim.SourceAuthority,
			string(claim.Liveness), nullTime(claim.LastExecuted), claim.CitationCount,
			claim.ProvenanceRationale,
			// Visibility is bound RAW, not normalised to the default the way
			// SQLite does on write. Normalising here would make "unset" and
			// "explicitly team" the same string, and the conflict rule above
			// distinguishes exactly those two: an unset audience must preserve a
			// stored 'personal', an explicit 'team' must override it. The read
			// side normalises instead (see scanClaimRow), so no caller ever sees
			// an empty audience.
			string(claim.Visibility),
			claim.HalfLifeClassifier,
			domain.ClaimTextKey(claim.Text),
			claim.MergedInto,
			claim.ExtractedBy,
		); err != nil {
			return fmt.Errorf("upsert claim %s: %w", claim.ID, err)
		}
		if err := r.recordTrustInputChange(ctx, tx, claim.ID, priorInputs, now); err != nil {
			return err
		}

		newStatus := string(claim.Status)
		if priorStatus == newStatus && !assert {
			continue
		}
		if _, err := tx.ExecContext(ctx, historyInsert,
			claim.ID, priorStatus, newStatus, now, reason, actorOr(changedBy),
		); err != nil {
			return fmt.Errorf("record status transition for %s: %w", claim.ID, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit claim upsert tx: %w", err)
	}
	return nil
}

// UpsertEvidence inserts (claim, event) link rows. Idempotent.
func (r ClaimRepository) UpsertEvidence(ctx context.Context, links []domain.ClaimEvidence) error {
	if len(links) == 0 {
		return nil
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin evidence tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// DO NOTHING keeps the original created_at: a link is recorded once.
	stmt := fmt.Sprintf(`
INSERT INTO %s (claim_id, event_id, created_at) VALUES ($1, $2, $3)
ON CONFLICT (claim_id, event_id) DO NOTHING`, qualify(r.ns, "claim_evidence"))
	now := clock.Now().UTC()
	for _, link := range links {
		if err := link.Validate(); err != nil {
			return fmt.Errorf("invalid claim evidence: %w", err)
		}
		if _, err := tx.ExecContext(ctx, stmt, link.ClaimID, link.EventID, domain.EvidenceRecordedAt(link, now)); err != nil {
			return fmt.Errorf("upsert claim evidence (%s,%s): %w", link.ClaimID, link.EventID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit evidence tx: %w", err)
	}
	return nil
}

// ListByEventIDs returns the claims linked to any of the given event ids.
func (r ClaimRepository) ListByEventIDs(ctx context.Context, eventIDs []string) ([]domain.Claim, error) {
	if len(eventIDs) == 0 {
		return []domain.Claim{}, nil
	}
	q := fmt.Sprintf(`
SELECT DISTINCT `+claimColumns("c")+`
FROM %s c
JOIN %s ce ON ce.claim_id = c.id
WHERE ce.event_id = ANY($1)
ORDER BY c.created_at ASC`, qualify(r.ns, "claims"), qualify(r.ns, "claim_evidence"))
	rows, err := r.db.QueryContext(ctx, q, pgArray(eventIDs))
	if err != nil {
		return nil, fmt.Errorf("list claims by event ids: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return collectClaimRows(rows)
}

// ListEvidenceByClaimIDs satisfies the corresponding ports method.
func (r ClaimRepository) ListEvidenceByClaimIDs(ctx context.Context, claimIDs []string) ([]domain.ClaimEvidence, error) {
	if len(claimIDs) == 0 {
		return []domain.ClaimEvidence{}, nil
	}
	rows, err := r.db.QueryContext(ctx, fmt.Sprintf(`
SELECT claim_id, event_id, created_at FROM %s WHERE claim_id = ANY($1)`, qualify(r.ns, "claim_evidence")), pgArray(claimIDs))
	if err != nil {
		return nil, fmt.Errorf("list evidence by claim ids: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return scanEvidenceRows(rows)
}

// scanEvidenceRows reads (claim_id, event_id, created_at) rows. A NULL
// created_at (a link from before the column, ADR 0036 step 3) reads as the
// zero time.
func scanEvidenceRows(rows *sql.Rows) ([]domain.ClaimEvidence, error) {
	out := make([]domain.ClaimEvidence, 0)
	for rows.Next() {
		var (
			ev        domain.ClaimEvidence
			createdAt sql.NullTime
		)
		if err := rows.Scan(&ev.ClaimID, &ev.EventID, &createdAt); err != nil {
			return nil, fmt.Errorf("scan claim evidence row: %w", err)
		}
		if createdAt.Valid {
			ev.CreatedAt = createdAt.Time.UTC()
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// ListByIDs satisfies the corresponding ports method.
func (r ClaimRepository) ListByIDs(ctx context.Context, claimIDs []string) ([]domain.Claim, error) {
	if len(claimIDs) == 0 {
		return []domain.Claim{}, nil
	}
	rows, err := r.db.QueryContext(ctx, fmt.Sprintf(`
SELECT `+claimColumns("")+`
FROM %s WHERE id = ANY($1)`, qualify(r.ns, "claims")), pgArray(claimIDs))
	if err != nil {
		return nil, fmt.Errorf("list claims by ids: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return collectClaimRows(rows)
}

// RepointEvidence rewrites claim_evidence rows from one claim id
// to another inside a transaction. Duplicate (claim_id, event_id)
// pairs collapse via ON CONFLICT DO NOTHING.
func (r ClaimRepository) RepointEvidence(ctx context.Context, fromClaimID, toClaimID string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin repoint evidence tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// The loser's links are closed (ADR 0036 §8); the winner gains each
	// episode as a link recorded now.
	now := clock.Now().UTC().Truncate(time.Microsecond)
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`
INSERT INTO %s (claim_id, event_id, created_at, closed_at, closed_by, reason)
SELECT claim_id, event_id, created_at, $2, $3, $4 FROM %s WHERE claim_id = $1
ON CONFLICT DO NOTHING`, qualify(r.ns, "closed_claim_evidence"), qualify(r.ns, "claim_evidence")),
		fromClaimID, now, domain.SystemUser, domain.MergeClosedReason(fromClaimID, toClaimID),
	); err != nil {
		return fmt.Errorf("close evidence of %s: %w", fromClaimID, err)
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`
INSERT INTO %s (claim_id, event_id, created_at)
SELECT $1, event_id, $3 FROM %s WHERE claim_id = $2
ON CONFLICT (claim_id, event_id) DO NOTHING`,
		qualify(r.ns, "claim_evidence"), qualify(r.ns, "claim_evidence")),
		toClaimID, fromClaimID, now,
	); err != nil {
		return fmt.Errorf("copy evidence %s -> %s: %w", fromClaimID, toClaimID, err)
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`DELETE FROM %s WHERE claim_id = $1`, qualify(r.ns, "claim_evidence")), fromClaimID); err != nil {
		return fmt.Errorf("delete original evidence %s: %w", fromClaimID, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit repoint evidence tx: %w", err)
	}
	return nil
}

// UnlinkEvidence implements [ports.ClaimRepository.UnlinkEvidence].
func (r ClaimRepository) UnlinkEvidence(ctx context.Context, claimID, eventID string) error {
	if _, err := r.db.ExecContext(ctx,
		fmt.Sprintf(`DELETE FROM %s WHERE claim_id = $1 AND event_id = $2`, qualify(r.ns, "claim_evidence")),
		claimID, eventID,
	); err != nil {
		return fmt.Errorf("unlink evidence %s -> %s: %w", claimID, eventID, err)
	}
	return nil
}

// DeleteCascade removes a claim plus every claim-keyed row it owns.
//
// The set is the canonical one from [ports.ClaimRepository], narrowed to
// the tables this backend declares: claim_evidence, claim_status_history,
// claim_expectations, then the claim row. Postgres has no claim_versions
// or claim_feedback table, so there is nothing to clear for those.
// claim_expectations was previously skipped here while SQLite cleared it,
// which is how the same delete left different residue per DSN — the
// orphaned forward prediction then survived to be re-read against a claim
// id that no longer resolves.
func (r ClaimRepository) DeleteCascade(ctx context.Context, claimID string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin claim delete tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, q := range []string{
		fmt.Sprintf(`DELETE FROM %s WHERE claim_id = $1`, qualify(r.ns, "claim_evidence")),
		fmt.Sprintf(`DELETE FROM %s WHERE claim_id = $1`, qualify(r.ns, "closed_claim_evidence")),
		fmt.Sprintf(`DELETE FROM %s WHERE claim_id = $1`, qualify(r.ns, "claim_status_history")),
		fmt.Sprintf(`DELETE FROM %s WHERE claim_id = $1`, qualify(r.ns, "claim_validity_history")),
		fmt.Sprintf(`DELETE FROM %s WHERE claim_id = $1`, qualify(r.ns, "claim_credit_history")),
		fmt.Sprintf(`DELETE FROM %s WHERE claim_id = $1`, qualify(r.ns, "claim_trust_input_history")),
		fmt.Sprintf(`DELETE FROM %s WHERE claim_id = $1`, qualify(r.ns, "claim_expectations")),
		fmt.Sprintf(`DELETE FROM %s WHERE id = $1`, qualify(r.ns, "claims")),
	} {
		if _, err := tx.ExecContext(ctx, q, claimID); err != nil {
			return fmt.Errorf("claim delete cascade: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit claim delete tx: %w", err)
	}
	return nil
}

// ListAll satisfies the corresponding ports method.
func (r ClaimRepository) ListAll(ctx context.Context) ([]domain.Claim, error) {
	rows, err := r.db.QueryContext(ctx, fmt.Sprintf(`
SELECT `+claimColumns("")+`
FROM %s ORDER BY created_at ASC`, qualify(r.ns, "claims")))
	if err != nil {
		return nil, fmt.Errorf("list all claims: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return collectClaimRows(rows)
}

// ListByTestRequirementRef returns every test_result claim sharing the given
// non-empty ref, freshest run first. Backed by idx_claims_test_requirement_ref
// (test_requirement_ref, type). Both the index and the test-provenance columns
// it covers were only declared alongside this fix: before that the query named
// columns the schema never had and failed with 42703, so test-vs-test
// contradiction resolution was not slow on Postgres, it was broken.
func (r ClaimRepository) ListByTestRequirementRef(ctx context.Context, ref string) ([]domain.Claim, error) {
	if ref == "" {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, fmt.Sprintf(`
SELECT `+claimColumns("")+`
FROM %s
WHERE type = 'test_result' AND test_requirement_ref = $1
ORDER BY test_last_run_at DESC, created_at DESC`, qualify(r.ns, "claims")), ref)
	if err != nil {
		return nil, fmt.Errorf("list claims by test_requirement_ref: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return collectClaimRows(rows)
}

// CountAll satisfies the corresponding ports method.
func (r ClaimRepository) CountAll(ctx context.Context) (int64, error) {
	var n int64
	if err := r.db.QueryRowContext(ctx, fmt.Sprintf(
		`SELECT COUNT(*) FROM %s`, qualify(r.ns, "claims"),
	)).Scan(&n); err != nil {
		return 0, fmt.Errorf("count claims: %w", err)
	}
	return n, nil
}

// ListAllEvidence satisfies the corresponding ports method.
func (r ClaimRepository) ListAllEvidence(ctx context.Context) ([]domain.ClaimEvidence, error) {
	rows, err := r.db.QueryContext(ctx, fmt.Sprintf(
		`SELECT claim_id, event_id, created_at FROM %s`, qualify(r.ns, "claim_evidence"),
	))
	if err != nil {
		return nil, fmt.Errorf("list all claim evidence: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return scanEvidenceRows(rows)
}

// DeleteAll satisfies the corresponding ports method. Wipes claims
// and the rows owned by claims (claim_evidence, claim_status_history)
// in a single transaction.
func (r ClaimRepository) DeleteAll(ctx context.Context) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin claims delete-all tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`DELETE FROM %s`, qualify(r.ns, "claim_evidence"))); err != nil {
		return fmt.Errorf("delete claim_evidence: %w", err)
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`DELETE FROM %s`, qualify(r.ns, "closed_claim_evidence"))); err != nil {
		return fmt.Errorf("delete closed_claim_evidence: %w", err)
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`DELETE FROM %s`, qualify(r.ns, "claim_status_history"))); err != nil {
		return fmt.Errorf("delete claim_status_history: %w", err)
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`DELETE FROM %s`, qualify(r.ns, "claim_validity_history"))); err != nil {
		return fmt.Errorf("delete claim_validity_history: %w", err)
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`DELETE FROM %s`, qualify(r.ns, "claim_credit_history"))); err != nil {
		return fmt.Errorf("delete claim_credit_history: %w", err)
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`DELETE FROM %s`, qualify(r.ns, "claim_trust_input_history"))); err != nil {
		return fmt.Errorf("delete claim_trust_input_history: %w", err)
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`DELETE FROM %s`, qualify(r.ns, "claims"))); err != nil {
		return fmt.Errorf("delete claims: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit claims delete-all tx: %w", err)
	}
	return nil
}

// ListIDsMissingEmbedding satisfies the corresponding ports method.
func (r ClaimRepository) ListIDsMissingEmbedding(ctx context.Context) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, fmt.Sprintf(`
SELECT c.id FROM %s c
LEFT JOIN %s e ON e.entity_id = c.id AND e.entity_type = 'claim'
WHERE e.entity_id IS NULL
ORDER BY c.created_at ASC`, qualify(r.ns, "claims"), qualify(r.ns, "embeddings")))
	if err != nil {
		return nil, fmt.Errorf("list ids missing embedding: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan id: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ListAllStatusHistory satisfies the corresponding ports method.
func (r ClaimRepository) ListAllStatusHistory(ctx context.Context) ([]domain.ClaimStatusTransition, error) {
	rows, err := r.db.QueryContext(ctx, fmt.Sprintf(
		`SELECT claim_id, from_status, to_status, changed_at, reason, changed_by
		 FROM %s ORDER BY id ASC`, qualify(r.ns, "claim_status_history"),
	))
	if err != nil {
		return nil, fmt.Errorf("list all status history: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]domain.ClaimStatusTransition, 0)
	for rows.Next() {
		var t domain.ClaimStatusTransition
		var from, to string
		if err := rows.Scan(&t.ClaimID, &from, &to, &t.ChangedAt, &t.Reason, &t.ChangedBy); err != nil {
			return nil, fmt.Errorf("scan status_history row: %w", err)
		}
		t.FromStatus = domain.ClaimStatus(from)
		t.ToStatus = domain.ClaimStatus(to)
		out = append(out, t)
	}
	return out, rows.Err()
}

// ListStatusHistoryByClaimID satisfies the corresponding ports method.
func (r ClaimRepository) ListStatusHistoryByClaimID(ctx context.Context, claimID string) ([]domain.ClaimStatusTransition, error) {
	rows, err := r.db.QueryContext(ctx, fmt.Sprintf(`
SELECT claim_id, from_status, to_status, changed_at, reason, changed_by
FROM %s WHERE claim_id = $1 ORDER BY id ASC`, qualify(r.ns, "claim_status_history")), claimID)
	if err != nil {
		return nil, fmt.Errorf("list status history for %s: %w", claimID, err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]domain.ClaimStatusTransition, 0)
	for rows.Next() {
		var t domain.ClaimStatusTransition
		var from, to string
		if err := rows.Scan(&t.ClaimID, &from, &to, &t.ChangedAt, &t.Reason, &t.ChangedBy); err != nil {
			return nil, fmt.Errorf("scan status history row: %w", err)
		}
		t.FromStatus = domain.ClaimStatus(from)
		t.ToStatus = domain.ClaimStatus(to)
		out = append(out, t)
	}
	return out, rows.Err()
}

// MarkVerified bumps last_verified, increments verify_count, and
// optionally rewrites half_life_days when the caller supplies a
// non-zero override.
func (r ClaimRepository) MarkVerified(ctx context.Context, claimID string, verifiedAt time.Time, halfLifeDays float64) error {
	if verifiedAt.IsZero() {
		verifiedAt = clock.Now().UTC()
	}
	stmt := fmt.Sprintf(`
UPDATE %s
SET last_verified = $1,
    verify_count = verify_count + 1,
    half_life_days = CASE WHEN $2 > 0 THEN $2 ELSE half_life_days END
WHERE id = $3`, qualify(r.ns, "claims"))
	return r.versionedTrustInputWrite(ctx, claimID, func(tx *sql.Tx) (sql.Result, error) {
		res, err := tx.ExecContext(ctx, stmt, verifiedAt.UTC(), halfLifeDays, claimID)
		if err != nil {
			return nil, fmt.Errorf("mark verified %s: %w", claimID, err)
		}
		return res, nil
	})
}

// MarkConfirmed implements [ports.ClaimRepository.MarkConfirmed].
func (r ClaimRepository) MarkConfirmed(ctx context.Context, claimID string, confirmedAt time.Time) error {
	if confirmedAt.IsZero() {
		confirmedAt = clock.Now().UTC()
	}
	return r.versionedTrustInputWrite(ctx, claimID, func(tx *sql.Tx) (sql.Result, error) {
		res, err := tx.ExecContext(ctx,
			fmt.Sprintf(`UPDATE %s SET last_confirmed = $1 WHERE id = $2`, qualify(r.ns, "claims")),
			confirmedAt.UTC(), claimID)
		if err != nil {
			return nil, fmt.Errorf("mark confirmed %s: %w", claimID, err)
		}
		return res, nil
	})
}

// SetLifecycle transitions a claim's promotion state in place.
func (r ClaimRepository) SetLifecycle(ctx context.Context, claimID string, lifecycle domain.ClaimLifecycle) error {
	stmt := fmt.Sprintf(`UPDATE %s SET lifecycle = $1 WHERE id = $2`, qualify(r.ns, "claims"))
	res, err := r.db.ExecContext(ctx, stmt, string(lifecycle), claimID)
	if err != nil {
		return fmt.Errorf("set lifecycle for %s: %w", claimID, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("claim %s: %w", claimID, sql.ErrNoRows)
	}
	return nil
}

// ApplyBeliefCredit overwrites the claim's confidence_components map and sets its
// trust_score together (the ports.BeliefCreditWriter capability, ADR 0014). The
// caller passes the already-merged map, so the write is a plain assignment and
// re-running is idempotent. This is what lets credit assignment + salience persist
// on the hosted backend (they store in confidence_components).
//
// A change to the applied net credit is recorded in claim_credit_history in
// the same transaction (ADR 0036 step 3); a write that leaves it unchanged
// records nothing. The row lock serialises concurrent credit writes so each
// history row's from-value is the value it replaced.
func (r ClaimRepository) ApplyBeliefCredit(ctx context.Context, claimID string, components map[string]float64, trustScore float64) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin apply belief credit tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	prior, err := r.readTrustInputs(ctx, tx, claimID)
	if err != nil {
		return err
	}
	if !prior.found {
		return fmt.Errorf("apply belief credit: claim %s: %w", claimID, sql.ErrNoRows)
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`UPDATE %s SET confidence_components = $1, trust_score = $2 WHERE id = $3`, qualify(r.ns, "claims")),
		encodeConfidenceComponents(components), trustScore, claimID); err != nil {
		return fmt.Errorf("apply belief credit for %s: %w", claimID, err)
	}
	if err := r.recordTrustInputChange(ctx, tx, claimID, prior, clock.Now().UTC()); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit apply belief credit tx: %w", err)
	}
	return nil
}

// ListCreditHistory implements [ports.CreditHistoryLister]: the applied-credit
// changes of claimIDs, oldest first.
func (r ClaimRepository) ListCreditHistory(ctx context.Context, claimIDs []string) ([]domain.CreditChange, error) {
	out := make([]domain.CreditChange, 0)
	if len(claimIDs) == 0 {
		return out, nil
	}
	rows, err := r.db.QueryContext(ctx, fmt.Sprintf(`SELECT claim_id, from_credit, to_credit, changed_at
		FROM %s WHERE claim_id = ANY($1) ORDER BY changed_at, id`, qualify(r.ns, "claim_credit_history")), pgArray(claimIDs))
	if err != nil {
		return nil, fmt.Errorf("list credit history: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var c domain.CreditChange
		if err := rows.Scan(&c.ClaimID, &c.From, &c.To, &c.ChangedAt); err != nil {
			return nil, fmt.Errorf("scan credit history row: %w", err)
		}
		c.ChangedAt = c.ChangedAt.UTC()
		out = append(out, c)
	}
	return out, rows.Err()
}

// trustInput is one claim's scoring inputs: its own confidence, how many
// DISTINCT evidence origins (ADR 0046) corroborate it, how many evidence events
// there are in total, and the most recent evidence timestamp.
type trustInput struct {
	id              string
	confidence      float64
	distinctSources int
	totalEvents     int
	latest          time.Time
	lastConfirmed   time.Time
	halfLifeDays    float64
	credit          float64
}

// toDomain assembles the canonical trust input (ADR 0026) for one row.
func (in trustInput) toDomain() domain.TrustInput {
	return domain.TrustInput{
		Confidence:     in.confidence,
		EvidenceCount:  domain.EffectiveEvidenceCount(in.distinctSources, in.totalEvents),
		LatestEvidence: in.latest,
		LastConfirmed:  in.lastConfirmed,
		HalfLifeDays:   in.halfLifeDays,
		Credit:         in.credit,
	}
}

// trustInputsSQL builds the aggregate that feeds trust scoring. A non-empty
// where clause bounds it to a subset of claims. COUNT distinct evidence
// ORIGINS and total events separately, so corroboration can be graded by
// independence (echo-chamber guard). LEFT JOIN so claims with no evidence still
// appear.
//
// The origin COALESCE restates domain.EvidenceOrigin, which is the definition
// (ADR 0046): the file path, else the session, else the text with U+0020
// trimmed and ASCII lower-cased. translate() folds ASCII only, as SQLite's
// lower() does; Postgres's lower() would also fold non-ASCII letters.
// An evidence episode that depends on another evidence episode of the same
// claim adds no source (ADR 0038 §3).
//
// MAX(e.timestamp) is deliberately NOT coalesced to a date sentinel. A claim
// with no evidence must reach trust.Score with the ZERO time — the value
// freshnessFactor short-circuits to 1.0 — exactly as it does on sqlite and
// mysql. Coalescing to 'epoch' handed the scorer 1970-01-01, which is not
// "unknown" but "55 years stale": exp(-20000/90) clamps to the freshness floor
// and the same claim scored confidence×0.3 here and confidence×1.0 there,
// dropping it below --min-trust gates and `forget --below-trust` floors on
// Postgres only. NULL is scanned into a sql.NullTime and left zero.
func (r ClaimRepository) trustInputsSQL(where string) string {
	return fmt.Sprintf(`
SELECT c.id, c.confidence,
       COUNT(DISTINCT CASE WHEN NOT EXISTS (
         SELECT 1 FROM %s d JOIN %s ce2 ON ce2.event_id = d.depends_on AND ce2.claim_id = ce.claim_id
         WHERE d.event_id = ce.event_id AND d.removed_at IS NULL
       ) THEN COALESCE(
         'path:' || NULLIF(e.metadata_json->>'input_source_path', ''),
         'session:' || NULLIF(e.metadata_json->>'session_id', ''),
         'session:' || NULLIF(e.metadata_json->>'input_session_id', ''),
         'content:' || translate(trim(e.content), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
       ) END),
       COUNT(DISTINCT ce.event_id),
       MAX(e.timestamp),
       c.last_confirmed, c.half_life_days, c.confidence_components
FROM %s c
LEFT JOIN %s ce ON ce.claim_id = c.id
LEFT JOIN %s e ON e.id = ce.event_id
%s
GROUP BY c.id, c.confidence`,
		qualify(r.ns, "event_dependencies"),
		qualify(r.ns, "claim_evidence"),
		qualify(r.ns, "claims"),
		qualify(r.ns, "claim_evidence"),
		qualify(r.ns, "events"),
		where,
	)
}

// listTrustInputs runs the aggregate and collects its rows. The query goes
// through the same connection as every other read, so the per-request
// mnemos.tenant GUC and its row-level security policy still apply.
func (r ClaimRepository) listTrustInputs(ctx context.Context, query string, args ...any) ([]trustInput, error) {
	return scanTrustInputs(r.db.QueryContext(ctx, query, args...))
}

// scanTrustInputs reads the rows of a trust input query, on the pool or
// inside a transaction.
func scanTrustInputs(rows *sql.Rows, err error) ([]trustInput, error) {
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var inputs []trustInput
	for rows.Next() {
		var in trustInput
		// NULL (no evidence rows) leaves in.latest at the zero time, the
		// cross-backend "unknown freshness" sentinel. See trustInputsSQL.
		// c.id is the primary key, so the per-claim columns are functionally
		// dependent on the GROUP BY and need no aggregate.
		var latest, lastConfirmed sql.NullTime
		var components string
		if err := rows.Scan(&in.id, &in.confidence, &in.distinctSources, &in.totalEvents, &latest,
			&lastConfirmed, &in.halfLifeDays, &components); err != nil {
			return nil, fmt.Errorf("scan trust input: %w", err)
		}
		if latest.Valid {
			in.latest = latest.Time
		}
		if lastConfirmed.Valid {
			in.lastConfirmed = lastConfirmed.Time
		}
		in.credit = domain.AppliedCredit(decodeConfidenceComponents(components))
		inputs = append(inputs, in)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate trust inputs: %w", err)
	}
	return inputs, nil
}

// trustInputsReadHook, when set by a test, runs after a scoped rescore has
// read its inputs and before it writes the score: the window in which a
// concurrent rescore could land (#619). nil in production.
var trustInputsReadHook func()

func afterTrustInputsRead() {
	if h := trustInputsReadHook; h != nil {
		h()
	}
}

// applyTrustInputs scores each row and writes trust_score back in one
// transaction. Returns the number of claims touched.
func (r ClaimRepository) applyTrustInputs(ctx context.Context, inputs []trustInput, scoring domain.TrustScoring) (int, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin trust tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	stmt := fmt.Sprintf(`UPDATE %s SET trust_score = $1, trust_computed_at = $2, trust_model_version = $3 WHERE id = $4`, qualify(r.ns, "claims"))
	at := scoring.At.UTC()
	for _, in := range inputs {
		s := scoring.Score(in.toDomain())
		if _, err := tx.ExecContext(ctx, stmt, s, at, scoring.ModelVersion, in.id); err != nil {
			return 0, fmt.Errorf("update trust for %s: %w", in.id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit trust update: %w", err)
	}
	return len(inputs), nil
}

// RecomputeTrust applies the supplied scoring function to every
// claim. Returns the count touched.
func (r ClaimRepository) RecomputeTrust(ctx context.Context, scoring domain.TrustScoring) (int, error) {
	inputs, err := r.listTrustInputs(ctx, r.trustInputsSQL(""))
	if err != nil {
		return 0, fmt.Errorf("list trust inputs: %w", err)
	}
	return r.applyTrustInputs(ctx, inputs, scoring)
}

// RecomputeTrustForClaims implements [ports.ScopedTrustScorer]: the same
// recomputation bounded to claimIDs, so a write's cost tracks what it touched
// rather than the size of the store. Ids with no matching claim are skipped, so
// the returned count is the number of claims actually rescored.
//
// The id set arrives as a single text[] parameter (= ANY($1), the package's
// existing IN-list idiom), so no chunking is needed however many ids a write
// touched — there is one bind parameter regardless of slice length.
func (r ClaimRepository) RecomputeTrustForClaims(ctx context.Context, claimIDs []string, scoring domain.TrustScoring) (int, error) {
	claimIDs = sortedUniqueIDs(claimIDs)
	written := 0
	for start := 0; start < len(claimIDs); start += trustRescoreChunk {
		n, err := r.rescoreClaims(ctx, claimIDs[start:min(start+trustRescoreChunk, len(claimIDs))], scoring)
		if err != nil {
			return written, err
		}
		written += n
	}
	return written, nil
}

// trustRescoreChunk bounds the claim rows one rescore transaction locks. A
// variable so a test can make chunk borders occur.
var trustRescoreChunk = 1000

// rescoreClaims locks the claim rows of ids, reads their trust inputs and
// writes their scores in one transaction (#619). Reading the inputs before the
// writing transaction let a concurrent rescore that had read newer inputs (a
// source linked in between) write first and then be overwritten by the older
// score. Holding the rows from the read on, a concurrent rescore waits and
// reads after this one commits.
//
// The lock is FOR NO KEY UPDATE, the lock the UPDATE itself takes: it
// excludes other rescores but not the key-share lock a new evidence link
// takes through its foreign key, so linking is never blocked by, and cannot
// deadlock with, a rescore. Rows are locked in id order, so overlapping
// rescores cannot deadlock either. FOR UPDATE is not allowed on the grouped
// input query, hence the separate locking read; only the ids it returned are
// scored, since under READ COMMITTED the input query could otherwise see a
// claim inserted after the lock was taken. That query sees every link
// committed before the lock was granted.
func (r ClaimRepository) rescoreClaims(ctx context.Context, ids []string, scoring domain.TrustScoring) (int, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin trust tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	lock, err := tx.QueryContext(ctx, fmt.Sprintf(`SELECT id FROM %s WHERE id = ANY($1) ORDER BY id FOR NO KEY UPDATE`,
		qualify(r.ns, "claims")), pgArray(ids))
	if err != nil {
		return 0, fmt.Errorf("lock claims for rescore: %w", err)
	}
	var locked []string
	for lock.Next() {
		var id string
		if err := lock.Scan(&id); err != nil {
			_ = lock.Close()
			return 0, fmt.Errorf("lock claims for rescore: %w", err)
		}
		locked = append(locked, id)
	}
	if err := lock.Err(); err != nil {
		_ = lock.Close()
		return 0, fmt.Errorf("lock claims for rescore: %w", err)
	}
	_ = lock.Close()
	if len(locked) == 0 {
		return 0, nil
	}
	inputs, err := scanTrustInputs(tx.QueryContext(ctx, r.trustInputsSQL("WHERE c.id = ANY($1)"), pgArray(locked)))
	if err != nil {
		return 0, fmt.Errorf("list trust inputs for claims: %w", err)
	}
	afterTrustInputsRead()
	stmt := fmt.Sprintf(`UPDATE %s SET trust_score = $1, trust_computed_at = $2, trust_model_version = $3 WHERE id = $4`, qualify(r.ns, "claims"))
	at := scoring.At.UTC()
	for _, in := range inputs {
		if _, err := tx.ExecContext(ctx, stmt, scoring.Score(in.toDomain()), at, scoring.ModelVersion, in.id); err != nil {
			return 0, fmt.Errorf("update trust for %s: %w", in.id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit trust update: %w", err)
	}
	return len(inputs), nil
}

// ListTrustInputs implements [ports.TrustInputLister] with the same aggregate
// and assembly the recompute uses.
func (r ClaimRepository) ListTrustInputs(ctx context.Context, claimIDs []string) (map[string]domain.TrustInput, error) {
	var (
		inputs []trustInput
		err    error
	)
	if len(claimIDs) == 0 {
		inputs, err = r.listTrustInputs(ctx, r.trustInputsSQL(""))
	} else {
		inputs, err = r.listTrustInputs(ctx, r.trustInputsSQL("WHERE c.id = ANY($1)"), pgArray(claimIDs))
	}
	if err != nil {
		return nil, fmt.Errorf("list trust inputs: %w", err)
	}
	out := make(map[string]domain.TrustInput, len(inputs))
	for _, in := range inputs {
		out[in.id] = in.toDomain()
	}
	return out, nil
}

// AverageTrust satisfies the corresponding ports method.
func (r ClaimRepository) AverageTrust(ctx context.Context) (float64, error) {
	var avg sql.NullFloat64
	err := r.db.QueryRowContext(ctx, fmt.Sprintf(`SELECT AVG(trust_score) FROM %s`, qualify(r.ns, "claims"))).Scan(&avg)
	if err != nil {
		return 0, fmt.Errorf("average trust: %w", err)
	}
	if !avg.Valid {
		return 0, nil
	}
	return avg.Float64, nil
}

// CountClaimsBelowTrust satisfies the corresponding ports method.
func (r ClaimRepository) CountClaimsBelowTrust(ctx context.Context, threshold float64) (int64, error) {
	var n int64
	err := r.db.QueryRowContext(ctx, fmt.Sprintf(`SELECT COUNT(*) FROM %s WHERE trust_score < $1`, qualify(r.ns, "claims")), threshold).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count claims below trust: %w", err)
	}
	return n, nil
}

// nullTime maps the zero time to SQL NULL so an unset timestamp reads back as
// "unknown" rather than as year 1 / the epoch — the same sentinel discipline
// the trust scorer depends on.
func nullTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC()
}

// claimColumnNames is the ONE projection every claim read uses, in the exact
// order scanClaimRow scans. Hand-written per-query projections drifted out of
// step with the scanner (ListClaimsForEntity omitted `durability` and failed at
// Scan with an arity mismatch), so the list lives in one place and every reader
// goes through claimColumns.
//
// Being the one projection is not by itself a guard: the list is still
// hand-maintained, and it has silently omitted columns the schema declares
// twice (#331/#334, #335). claim_projection_guard_test.go now diffs it against
// the embedded DDL, the claim upsert's INSERT list and its ON CONFLICT set, so
// an omission fails a test instead of zeroing production rows.
var claimColumnNames = []string{
	"id", "text", "type", "confidence", "status", "created_at", "created_by",
	"trust_score", "trust_computed_at", "trust_model_version", "valid_from", "valid_to", "last_verified", "verify_count", "last_confirmed",
	"half_life_days", "half_life_classifier", "extracted_by", "lifecycle", "subject_class",
	"durability", "confidence_components",
	"test_id", "test_requirement_ref", "test_author", "test_last_modified",
	"test_last_run_at", "test_pass_count", "test_fail_count",
	"scope_service", "scope_env", "scope_team",
	"source_document", "source_type", "source_authority", "liveness",
	"last_executed", "citation_count", "provenance_rationale", "visibility",
	"merged_into", "archived_at",
}

// claimColumns renders the shared projection, optionally table-qualified
// (alias "c" yields "c.id, c.text, ...") for the JOIN queries.
func claimColumns(alias string) string {
	cols := make([]string, len(claimColumnNames))
	for i, c := range claimColumnNames {
		if alias == "" {
			cols[i] = c
			continue
		}
		cols[i] = alias + "." + c
	}
	return strings.Join(cols, ", ")
}

// visibilityOrDefault normalises a stored audience the way SQLite's column
// default and the memory backend both do: empty (a row written before the
// column existed, or by a caller that expressed no audience) and any
// unrecognised value present as domain.DefaultVisibility. A read must never
// hand back an empty audience — query.admission would coerce it anyway, and an
// empty value at the store boundary makes "team" and "never set"
// indistinguishable, which is the ambiguity that let #331 and #335 survive.
func visibilityOrDefault(v domain.Visibility) domain.Visibility {
	switch v {
	case domain.VisibilityPersonal, domain.VisibilityTeam, domain.VisibilityOrg:
		return v
	default:
		return domain.DefaultVisibility
	}
}

func collectClaimRows(rows *sql.Rows) ([]domain.Claim, error) {
	out := make([]domain.Claim, 0)
	for rows.Next() {
		c, err := scanClaimRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func scanClaimRow(rows *sql.Rows) (domain.Claim, error) {
	var c domain.Claim
	var typ, status, lifecycle, subjectClass, durability, confidenceComponents string
	var validFrom sql.NullTime
	var validTo sql.NullTime
	var archivedAt sql.NullTime
	// last_verified is NULL until the first MarkVerified, and NULL is the
	// cross-backend "never verified" sentinel — scanning it into a NullTime
	// keeps the zero time rather than inventing an instant.
	var lastVerified sql.NullTime
	// last_confirmed is NULL until the first explicit confirmation (ADR 0026).
	var lastConfirmed sql.NullTime
	var trustComputedAt sql.NullTime
	var testLastModified, testLastRunAt sql.NullTime
	var scopeService, scopeEnv, scopeTeam string
	var sourceDocument, sourceType, liveness, provenanceRationale, visibility string
	// last_executed is NULL until something records an execution, and NULL is
	// the cross-backend "never executed" sentinel trust.EvaluateLiveness reads
	// as unknown — scanning it into a NullTime keeps the zero time rather than
	// inventing an instant that would read as decades of decay.
	var lastExecuted sql.NullTime
	if err := rows.Scan(
		&c.ID, &c.Text, &typ, &c.Confidence, &status,
		&c.CreatedAt, &c.CreatedBy, &c.TrustScore, &trustComputedAt, &c.TrustModelVersion, &validFrom, &validTo, &lastVerified, &c.VerifyCount, &lastConfirmed,
		&c.HalfLifeDays, &c.HalfLifeClassifier, &c.ExtractedBy, &lifecycle, &subjectClass, &durability, &confidenceComponents,
		&c.TestID, &c.TestRequirementRef, &c.TestAuthor, &testLastModified, &testLastRunAt, &c.TestPassCount, &c.TestFailCount,
		&scopeService, &scopeEnv, &scopeTeam,
		&sourceDocument, &sourceType, &c.SourceAuthority, &liveness,
		&lastExecuted, &c.CitationCount, &provenanceRationale, &visibility,
		&c.MergedInto, &archivedAt,
	); err != nil {
		return domain.Claim{}, fmt.Errorf("scan claim row: %w", err)
	}
	c.Type = domain.ClaimType(typ)
	c.Status = domain.ClaimStatus(status)
	c.Lifecycle = domain.ClaimLifecycle(lifecycle)
	c.SubjectClass = domain.SubjectClass(subjectClass)
	c.Durability = domain.Durability(durability)
	c.ConfidenceComponents = decodeConfidenceComponents(confidenceComponents)
	c.Scope = domain.Scope{Service: scopeService, Env: scopeEnv, Team: scopeTeam}
	c.SourceDocument = sourceDocument
	c.SourceType = domain.SourceType(sourceType)
	c.Liveness = domain.LivenessStatus(liveness)
	c.ProvenanceRationale = provenanceRationale
	c.Visibility = visibilityOrDefault(domain.Visibility(visibility))
	if lastExecuted.Valid {
		c.LastExecuted = lastExecuted.Time
	}
	if validFrom.Valid {
		c.ValidFrom = validFrom.Time
	}
	if validTo.Valid {
		c.ValidTo = validTo.Time
	}
	if archivedAt.Valid {
		c.ArchivedAt = archivedAt.Time
	}
	if lastVerified.Valid {
		c.LastVerified = lastVerified.Time
	}
	if lastConfirmed.Valid {
		c.LastConfirmed = lastConfirmed.Time
	}
	if trustComputedAt.Valid {
		c.TrustComputedAt = trustComputedAt.Time
	}
	if testLastModified.Valid {
		c.TestLastModified = testLastModified.Time
	}
	if testLastRunAt.Valid {
		c.TestLastRunAt = testLastRunAt.Time
	}
	if err := c.Validate(); err != nil {
		return domain.Claim{}, fmt.Errorf("validate persisted claim %s: %w", c.ID, err)
	}
	return c, nil
}

// sortedUniqueIDs returns a sorted copy of ids without repeats, so an id
// named twice is scored and counted once even across a chunk border, and the
// caller's slice is left as it was.
func sortedUniqueIDs(ids []string) []string {
	out := slices.Clone(ids)
	slices.Sort(out)
	return slices.Compact(out)
}
