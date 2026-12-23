package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"go.klarlabs.de/mnemos/internal/clock"
	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/store/sqlite/sqlcgen"
)

// ClaimRepository provides SQLite-backed storage for claims and claim evidence.
type ClaimRepository struct {
	db *sql.DB
	q  *sqlcgen.Queries
}

// NewClaimRepository returns a ClaimRepository backed by the given database.
func NewClaimRepository(db *sql.DB) ClaimRepository {
	return ClaimRepository{db: db, q: sqlcgen.New(db)}
}

// Upsert inserts or updates the given claims in a single transaction. When
// a claim's status changes (or a new claim is created), a row is appended
// to claim_status_history so the lifecycle is reviewable. Callers don't
// opt in — status is a first-class concept and its timeline should be
// recorded for every write.
func (r ClaimRepository) Upsert(ctx context.Context, claims []domain.Claim) error {
	return r.upsertWithReason(ctx, claims, "", "", false)
}

// UpsertWithReason is like Upsert but records a human-readable reason on
// each status transition. Use this when the caller has meaningful context
// (e.g., "auto: contradiction detected with cl_abc", "resolved via mnemos
// resolve"); pass empty to Upsert and the transition records "" which
// still captures the when, just not the why.
func (r ClaimRepository) UpsertWithReason(ctx context.Context, claims []domain.Claim, reason string) error {
	return r.upsertWithReason(ctx, claims, reason, "", false)
}

// UpsertWithReasonAs is the actor-aware variant of UpsertWithReason. The
// changedBy id is recorded on every status transition row so the audit
// trail can attribute the change to a specific user. Empty string falls
// back to SystemUser via actorOr.
func (r ClaimRepository) UpsertWithReasonAs(ctx context.Context, claims []domain.Claim, reason, changedBy string) error {
	return r.upsertWithReason(ctx, claims, reason, changedBy, false)
}

// UpsertAssertingStatusAs is UpsertWithReasonAs that records a status
// history row for every claim, unchanged status included (see the ports
// method).
func (r ClaimRepository) UpsertAssertingStatusAs(ctx context.Context, claims []domain.Claim, reason, changedBy string) error {
	return r.upsertWithReason(ctx, claims, reason, changedBy, true)
}

func (r ClaimRepository) upsertWithReason(ctx context.Context, claims []domain.Claim, reason, changedBy string, assert bool) error {
	if len(claims) == 0 {
		return nil
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin claim upsert tx: %w", err)
	}
	defer rollbackTx(tx)

	qtx := r.q.WithTx(tx)
	writtenAt := clock.Now().UTC()
	now := writtenAt.Format(time.RFC3339Nano)
	existed := make(map[string]bool, len(claims))

	for _, claim := range claims {
		if err := claim.Validate(); err != nil {
			return fmt.Errorf("invalid claim %s: %w", claim.ID, err)
		}

		priorStatus, err := currentClaimStatus(ctx, tx, claim.ID)
		if err != nil {
			return fmt.Errorf("look up prior status for %s: %w", claim.ID, err)
		}
		// currentClaimStatus returns "" only for a claim not yet stored.
		existed[claim.ID] = existed[claim.ID] || priorStatus != ""
		priorInputs, err := readTrustInputs(ctx, tx, claim.ID)
		if err != nil {
			return err
		}

		// valid_from defaults to created_at when the caller hasn't
		// already populated it (legacy code paths and tests). The
		// pipeline normally fills this from the earliest evidence
		// event before reaching the repo.
		validFrom := claim.ValidFrom
		if validFrom.IsZero() {
			validFrom = claim.CreatedAt
		}
		lastExecuted := ""
		if !claim.LastExecuted.IsZero() {
			lastExecuted = claim.LastExecuted.UTC().Format(time.RFC3339Nano)
		}
		testLastModified := ""
		if !claim.TestLastModified.IsZero() {
			testLastModified = claim.TestLastModified.UTC().Format(time.RFC3339Nano)
		}
		testLastRunAt := ""
		if !claim.TestLastRunAt.IsZero() {
			testLastRunAt = claim.TestLastRunAt.UTC().Format(time.RFC3339Nano)
		}
		err = qtx.UpsertClaim(ctx, sqlcgen.UpsertClaimParams{
			ID:                  claim.ID,
			Text:                claim.Text,
			Type:                string(claim.Type),
			Confidence:          claim.Confidence,
			Status:              string(claim.Status),
			CreatedAt:           claim.CreatedAt.UTC().Format(time.RFC3339Nano),
			CreatedBy:           actorOr(claim.CreatedBy),
			ValidFrom:           validFrom.UTC().Format(time.RFC3339Nano),
			HalfLifeDays:        claim.HalfLifeDays,
			HalfLifeClassifier:  claim.HalfLifeClassifier,
			ExtractedBy:         claim.ExtractedBy,
			ScopeService:        claim.Scope.Service,
			ScopeEnv:            claim.Scope.Env,
			ScopeTeam:           claim.Scope.Team,
			SourceDocument:      claim.SourceDocument,
			SourceType:          string(claim.SourceType),
			SourceAuthority:     claim.SourceAuthority,
			Liveness:            string(claim.Liveness),
			LastExecuted:        lastExecuted,
			CitationCount:       int64(claim.CitationCount),
			ProvenanceRationale: claim.ProvenanceRationale,
			TestID:              claim.TestID,
			TestRequirementRef:  claim.TestRequirementRef,
			TestAuthor:          claim.TestAuthor,
			TestLastModified:    testLastModified,
			TestLastRunAt:       testLastRunAt,
			TestPassCount:       int64(claim.TestPassCount),
			TestFailCount:       int64(claim.TestFailCount),
			// Bound RAW, not normalised to the default (#346). The upsert's
			// preserve-on-zero rule has to distinguish "the caller said nothing"
			// from "the caller said team", and normalising here collapses both to
			// "team" — which would silently reset a claim curated as `personal` on
			// any partial re-write. Reads still normalise, so an empty stored value
			// presents as domain.DefaultVisibility exactly as before.
			Visibility: string(claim.Visibility),
			// The conflict rule for the column, applied here against the row
			// read in this transaction (domain.UpsertComponents).
			ConfidenceComponents: encodeConfidenceComponents(domain.UpsertComponents(claim.ConfidenceComponents, priorInputs.components)),
			Lifecycle:            string(claim.Lifecycle),
			SubjectClass:         string(claim.SubjectClass),
			Durability:           string(claim.Durability.Normalized()),
			TextKey:              domain.ClaimTextKey(claim.Text),
			MergedInto:           claim.MergedInto,
		})
		if err != nil {
			return fmt.Errorf("upsert claim %s: %w", claim.ID, err)
		}
		if err := recordTrustInputChange(ctx, tx, claim.ID, priorInputs, writtenAt); err != nil {
			return err
		}

		// Append a claim_versions snapshot for every write (Refs #38).
		// Each Upsert — fresh insert OR field edit — produces a new
		// row, so the audit trail captures text/confidence changes
		// not just status transitions.
		if _, err := tx.ExecContext(ctx, `
INSERT INTO claim_versions (claim_id, version, text, confidence, status, written_at, written_by)
VALUES (
	?,
	COALESCE((SELECT MAX(version) FROM claim_versions WHERE claim_id = ?), 0) + 1,
	?, ?, ?, ?, ?
)`, claim.ID, claim.ID, claim.Text, claim.Confidence, string(claim.Status), now, actorOr(changedBy)); err != nil {
			return fmt.Errorf("append claim_version for %s: %w", claim.ID, err)
		}

		newStatus := string(claim.Status)
		if priorStatus == newStatus && !assert {
			continue // no status transition row, but version row above still recorded the snapshot
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO claim_status_history (claim_id, from_status, to_status, changed_at, reason, changed_by) VALUES (?, ?, ?, ?, ?, ?)`,
			claim.ID, priorStatus, newStatus, now, reason, actorOr(changedBy),
		); err != nil {
			return fmt.Errorf("record status transition for %s: %w", claim.ID, err)
		}
	}

	// In the same transaction, so a claim's relate tokens can never disagree
	// with its committed text.
	if err := writeClaimTokens(ctx, tx, claims, existed); err != nil {
		return fmt.Errorf("claim tokens: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit claim upsert tx: %w", err)
	}

	return nil
}

// currentClaimStatus returns the claim's stored status, or "" when the
// claim does not yet exist (meaning the incoming write is a fresh insert
// and the transition row will record an empty from_status).
func currentClaimStatus(ctx context.Context, tx *sql.Tx, claimID string) (string, error) {
	var status string
	err := tx.QueryRowContext(ctx, `SELECT status FROM claims WHERE id = ?`, claimID).Scan(&status)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return status, err
}

// UpsertEvidence inserts or updates claim-to-event evidence links in a single transaction.
func (r ClaimRepository) UpsertEvidence(ctx context.Context, links []domain.ClaimEvidence) error {
	if len(links) == 0 {
		return nil
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin claim evidence tx: %w", err)
	}
	defer rollbackTx(tx)

	qtx := r.q.WithTx(tx)
	now := clock.Now().UTC()

	for _, link := range links {
		if err := link.Validate(); err != nil {
			return fmt.Errorf("invalid claim evidence: %w", err)
		}
		err := qtx.UpsertClaimEvidence(ctx, sqlcgen.UpsertClaimEvidenceParams{
			ClaimID:   link.ClaimID,
			EventID:   link.EventID,
			CreatedAt: domain.EvidenceRecordedAt(link, now).Format(time.RFC3339Nano),
		})
		if err != nil {
			return fmt.Errorf("upsert claim evidence (%s,%s): %w", link.ClaimID, link.EventID, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit claim evidence tx: %w", err)
	}

	return nil
}

// ListByEventIDs returns all claims linked to the given event IDs via claim evidence.
func (r ClaimRepository) listByEventIDsChunk(ctx context.Context, eventIDs []string) ([]domain.Claim, error) {
	if len(eventIDs) == 0 {
		return []domain.Claim{}, nil
	}

	placeholders := make([]string, 0, len(eventIDs))
	args := make([]any, 0, len(eventIDs))
	for _, id := range eventIDs {
		placeholders = append(placeholders, "?")
		args = append(args, id)
	}

	query := fmt.Sprintf(`
SELECT DISTINCT c.id, c.text, c.type, c.confidence, c.status, c.created_at, c.created_by, c.trust_score, c.trust_computed_at, c.trust_model_version, c.valid_from, c.valid_to, c.last_verified, c.verify_count, c.last_confirmed, c.half_life_days, c.half_life_classifier, c.extracted_by, c.scope_service, c.scope_env, c.scope_team, c.source_document, c.source_type, c.source_authority, c.liveness, c.last_executed, c.citation_count, c.provenance_rationale, c.test_id, c.test_requirement_ref, c.test_author, c.test_last_modified, c.test_last_run_at, c.test_pass_count, c.test_fail_count, c.visibility, c.confidence_components, c.lifecycle, c.subject_class, c.durability, c.merged_into, c.archived_at
FROM claims c
JOIN claim_evidence ce ON ce.claim_id = c.id
WHERE ce.event_id IN (%s)
ORDER BY c.created_at ASC`, strings.Join(placeholders, ",")) //nolint:gosec // G201: placeholders are literal "?" strings, not user input

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list claims by event ids: %w", err)
	}
	defer closeRows(rows)

	claims := make([]domain.Claim, 0)
	for rows.Next() {
		claim, err := scanClaim(rows)
		if err != nil {
			return nil, err
		}
		claims = append(claims, claim)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate claims rows: %w", err)
	}

	return claims, nil
}

// ListStatusHistoryByClaimID returns the claim's status transitions in
// chronological order (oldest first). An empty slice means either the
// claim doesn't exist, or it exists but its status has never changed
// (pre-existing claims from before the history table was added fall into
// this bucket).
func (r ClaimRepository) ListStatusHistoryByClaimID(ctx context.Context, claimID string) ([]domain.ClaimStatusTransition, error) {
	// Order by id, not changed_at: id is AUTOINCREMENT so it reflects
	// insertion order exactly. RFC3339Nano string sort is theoretically
	// correct too, but two upserts in the same millisecond can collide,
	// and id always disambiguates.
	rows, err := r.db.QueryContext(ctx,
		`SELECT claim_id, from_status, to_status, changed_at, reason, changed_by
		 FROM claim_status_history
		 WHERE claim_id = ?
		 ORDER BY id ASC`, claimID)
	if err != nil {
		return nil, fmt.Errorf("list status history for %s: %w", claimID, err)
	}
	defer closeRows(rows)

	out := make([]domain.ClaimStatusTransition, 0)
	for rows.Next() {
		var (
			cid, from, to, changedAt, reason, changedBy string
		)
		if err := rows.Scan(&cid, &from, &to, &changedAt, &reason, &changedBy); err != nil {
			return nil, fmt.Errorf("scan status history row: %w", err)
		}
		t, err := time.Parse(time.RFC3339Nano, changedAt)
		if err != nil {
			return nil, fmt.Errorf("parse status history changed_at: %w", err)
		}
		out = append(out, domain.ClaimStatusTransition{
			ClaimID:    cid,
			FromStatus: domain.ClaimStatus(from),
			ToStatus:   domain.ClaimStatus(to),
			ChangedAt:  t,
			Reason:     reason,
			ChangedBy:  changedBy,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate status history rows: %w", err)
	}
	return out, nil
}

// ListEvidenceByClaimIDs returns the (claim_id, event_id) link rows for the
// given claim IDs. Used by the query engine to attribute claim provenance
// back to the events they were extracted from.
func (r ClaimRepository) listEvidenceByClaimIDsChunk(ctx context.Context, claimIDs []string) ([]domain.ClaimEvidence, error) {
	if len(claimIDs) == 0 {
		return []domain.ClaimEvidence{}, nil
	}

	placeholders := make([]string, 0, len(claimIDs))
	args := make([]any, 0, len(claimIDs))
	for _, id := range claimIDs {
		placeholders = append(placeholders, "?")
		args = append(args, id)
	}

	query := fmt.Sprintf(`
SELECT claim_id, event_id, created_at
FROM claim_evidence
WHERE claim_id IN (%s)`, strings.Join(placeholders, ",")) //nolint:gosec // G201: placeholders are literal "?" strings, not user input

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list evidence by claim ids: %w", err)
	}
	defer closeRows(rows)
	return scanEvidenceRows(rows)
}

// scanEvidenceRows reads (claim_id, event_id, created_at) rows. A ” created_at
// (a link from before the column) reads as the zero time.
func scanEvidenceRows(rows *sql.Rows) ([]domain.ClaimEvidence, error) {
	out := make([]domain.ClaimEvidence, 0)
	for rows.Next() {
		var (
			ev        domain.ClaimEvidence
			createdAt string
		)
		if err := rows.Scan(&ev.ClaimID, &ev.EventID, &createdAt); err != nil {
			return nil, fmt.Errorf("scan claim evidence row: %w", err)
		}
		at, err := parseOptionalTime(createdAt)
		if err != nil {
			return nil, fmt.Errorf("parse claim evidence created_at (%s,%s): %w", ev.ClaimID, ev.EventID, err)
		}
		ev.CreatedAt = at
		out = append(out, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate claim evidence rows: %w", err)
	}
	return out, nil
}

// scanClaimColumns is the projection scanClaim reads, in its order.
const scanClaimColumns = `id, text, type, confidence, status, created_at, created_by, trust_score, trust_computed_at, trust_model_version, valid_from, valid_to, last_verified, verify_count, last_confirmed, half_life_days, half_life_classifier, extracted_by, scope_service, scope_env, scope_team, source_document, source_type, source_authority, liveness, last_executed, citation_count, provenance_rationale, test_id, test_requirement_ref, test_author, test_last_modified, test_last_run_at, test_pass_count, test_fail_count, visibility, confidence_components, lifecycle, subject_class, durability, merged_into, archived_at`

// ListByIDs returns the claims with the given IDs (in unspecified order).
// Used by the query engine for hop-expanded claim lookup — given a set of
// neighbor claim IDs from relationship traversal, materialize the full
// Claim records.
func (r ClaimRepository) listByIDsChunk(ctx context.Context, claimIDs []string) ([]domain.Claim, error) {
	if len(claimIDs) == 0 {
		return []domain.Claim{}, nil
	}

	placeholders := make([]string, 0, len(claimIDs))
	args := make([]any, 0, len(claimIDs))
	for _, id := range claimIDs {
		placeholders = append(placeholders, "?")
		args = append(args, id)
	}

	query := fmt.Sprintf(`SELECT `+scanClaimColumns+` FROM claims WHERE id IN (%s)`,
		strings.Join(placeholders, ",")) //nolint:gosec // G201: placeholders are literal "?" strings, not user input

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list claims by ids: %w", err)
	}
	defer closeRows(rows)

	out := make([]domain.Claim, 0, len(claimIDs))
	for rows.Next() {
		c, err := scanClaim(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate claims by ids rows: %w", err)
	}
	return out, nil
}

// SetLifecycle transitions a claim's promotion state in place. Raw exec
// (not sqlc) so a single-column update needs no query regeneration.
func (r ClaimRepository) SetLifecycle(ctx context.Context, claimID string, lifecycle domain.ClaimLifecycle) error {
	res, err := r.db.ExecContext(ctx, `UPDATE claims SET lifecycle = ? WHERE id = ?`, string(lifecycle), claimID)
	if err != nil {
		return fmt.Errorf("set lifecycle for %s: %w", claimID, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("claim %s: %w", claimID, sql.ErrNoRows)
	}
	return nil
}

// MarkVerified bumps last_verified to verifiedAt and increments
// verify_count. A non-zero halfLifeDays writes the per-claim
// override; zero leaves any existing override untouched (the SQL
// CASE branch keeps the column's prior value).
func (r ClaimRepository) MarkVerified(ctx context.Context, claimID string, verifiedAt time.Time, halfLifeDays float64) error {
	if verifiedAt.IsZero() {
		verifiedAt = clock.Now().UTC()
	}
	return r.versionedTrustInputWrite(ctx, claimID, func(q *sqlcgen.Queries) error {
		return q.MarkClaimVerified(ctx, sqlcgen.MarkClaimVerifiedParams{
			LastVerified: verifiedAt.UTC().Format(time.RFC3339Nano),
			Column2:      halfLifeDays,
			HalfLifeDays: halfLifeDays,
			ID:           claimID,
		})
	})
}

// versionedTrustInputWrite runs write, a single-claim statement that may change
// claimID's stored trust inputs, in a transaction that versions the change
// (recordTrustInputChange).
func (r ClaimRepository) versionedTrustInputWrite(ctx context.Context, claimID string, write func(*sqlcgen.Queries) error) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin trust input write tx: %w", err)
	}
	defer rollbackTx(tx)
	prior, err := readTrustInputs(ctx, tx, claimID)
	if err != nil {
		return err
	}
	if err := write(r.q.WithTx(tx)); err != nil {
		return err
	}
	if err := recordTrustInputChange(ctx, tx, claimID, prior, clock.Now().UTC()); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit trust input write tx: %w", err)
	}
	return nil
}

// MarkConfirmed implements [ports.ClaimRepository.MarkConfirmed].
func (r ClaimRepository) MarkConfirmed(ctx context.Context, claimID string, confirmedAt time.Time) error {
	if confirmedAt.IsZero() {
		confirmedAt = clock.Now().UTC()
	}
	return r.versionedTrustInputWrite(ctx, claimID, func(q *sqlcgen.Queries) error {
		return q.MarkClaimConfirmed(ctx, sqlcgen.MarkClaimConfirmedParams{
			LastConfirmed: confirmedAt.UTC().Format(time.RFC3339Nano),
			ID:            claimID,
		})
	})
}

// RecomputeTrust recalculates trust_score for every claim based on its
// confidence, the count of distinct corroborating events, and the
// freshness of the most recent evidence. Returns the number of claims
// touched. Caller supplies the scoring function (typically
// trust.Score) so the repository stays free of policy decisions.
func (r ClaimRepository) RecomputeTrust(ctx context.Context, scoring domain.TrustScoring) (int, error) {
	rows, err := r.q.ListClaimTrustInputs(ctx)
	if err != nil {
		return 0, fmt.Errorf("list trust inputs: %w", err)
	}
	return r.applyTrustRows(ctx, toTrustRows(rows), scoring)
}

// RecomputeTrustForClaims implements [ports.ScopedTrustScorer]: the same
// recomputation bounded to claimIDs, so the cost of a write tracks what the
// write touched instead of the size of the store.
func (r ClaimRepository) RecomputeTrustForClaims(ctx context.Context, claimIDs []string, scoring domain.TrustScoring) (int, error) {
	claimIDs = sortedUniqueIDs(claimIDs)
	written := 0
	for start := 0; start < len(claimIDs); start += trustWriteBatch {
		if start > 0 {
			if err := pause(ctx, trustBatchPause); err != nil {
				return written, err
			}
		}
		n, err := r.rescoreClaims(ctx, claimIDs[start:min(start+trustWriteBatch, len(claimIDs))], scoring)
		if err != nil {
			return written, err
		}
		written += n
	}
	return written, nil
}

// rescoreClaims reads the trust inputs of ids and writes their scores in one
// transaction (#619). Every transaction here is BEGIN IMMEDIATE
// (_txlock=immediate), so it holds the write lock from the read on: a
// concurrent rescore waits for it and then reads the inputs this one may not
// have seen, instead of writing first and being overwritten by an older score.
func (r ClaimRepository) rescoreClaims(ctx context.Context, ids []string, scoring domain.TrustScoring) (int, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	qtx := r.q.WithTx(tx)
	rows, err := qtx.ListClaimTrustInputsForClaims(ctx, ids)
	if err != nil {
		return 0, fmt.Errorf("list trust inputs for claims: %w", err)
	}
	afterTrustInputsRead()
	for _, row := range toTrustRowsScoped(rows) {
		if err := qtx.UpdateClaimTrust(ctx, sqlcgen.UpdateClaimTrustParams{
			TrustScore:        scoring.Score(row.toDomain()),
			TrustComputedAt:   scoring.At.UTC().Format(time.RFC3339Nano),
			TrustModelVersion: scoring.ModelVersion,
			ID:                row.claimID,
		}); err != nil {
			return 0, fmt.Errorf("update trust for %s: %w", row.claimID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit trust update: %w", err)
	}
	return len(rows), nil
}

// trustRow is the backend-agnostic shape both trust queries produce, so the
// scoring + write loop below is written once.
type trustRow struct {
	claimID              string
	confidence           float64
	distinctSources      int64
	totalEvents          int64
	latestEvidenceAt     string
	lastConfirmed        string
	halfLifeDays         float64
	confidenceComponents string
}

func toTrustRows(rows []sqlcgen.ListClaimTrustInputsRow) []trustRow {
	out := make([]trustRow, len(rows))
	for i, r := range rows {
		out[i] = trustRow{r.ClaimID, r.Confidence, r.DistinctSources, r.TotalEvents, r.LatestEvidenceAt, r.LastConfirmed, r.HalfLifeDays, r.ConfidenceComponents}
	}
	return out
}

func toTrustRowsScoped(rows []sqlcgen.ListClaimTrustInputsForClaimsRow) []trustRow {
	out := make([]trustRow, len(rows))
	for i, r := range rows {
		out[i] = trustRow{r.ClaimID, r.Confidence, r.DistinctSources, r.TotalEvents, r.LatestEvidenceAt, r.LastConfirmed, r.HalfLifeDays, r.ConfidenceComponents}
	}
	return out
}

// toDomain assembles the canonical trust input (ADR 0026) for one row. The
// recompute and ListTrustInputs both go through it, so what a consumer projects
// is exactly what the recompute scores.
func (row trustRow) toDomain() domain.TrustInput {
	var latest time.Time
	if row.latestEvidenceAt != "" {
		if t, perr := time.Parse(time.RFC3339Nano, row.latestEvidenceAt); perr == nil {
			latest = t
		}
	}
	// last_confirmed is written by MarkConfirmed in this same format; an
	// unparseable value reads as "never confirmed".
	lastConfirmed, _ := parseOptionalTime(row.lastConfirmed)
	return domain.TrustInput{
		Confidence: row.confidence,
		// Corroboration graded by independence (echo-chamber guard): distinct
		// evidence-event authors count fully, same-source repeats are discounted.
		EvidenceCount:  domain.EffectiveEvidenceCount(int(row.distinctSources), int(row.totalEvents)),
		LatestEvidence: latest,
		LastConfirmed:  lastConfirmed,
		HalfLifeDays:   row.halfLifeDays,
		Credit:         domain.AppliedCredit(decodeConfidenceComponents(row.confidenceComponents)),
	}
}

// ListTrustInputs implements [ports.TrustInputLister].
func (r ClaimRepository) ListTrustInputs(ctx context.Context, claimIDs []string) (map[string]domain.TrustInput, error) {
	var rows []trustRow
	if len(claimIDs) == 0 {
		all, err := r.q.ListClaimTrustInputs(ctx)
		if err != nil {
			return nil, fmt.Errorf("list trust inputs: %w", err)
		}
		rows = toTrustRows(all)
	} else {
		some, err := r.q.ListClaimTrustInputsForClaims(ctx, claimIDs)
		if err != nil {
			return nil, fmt.Errorf("list trust inputs for claims: %w", err)
		}
		rows = toTrustRowsScoped(some)
	}
	out := make(map[string]domain.TrustInput, len(rows))
	for _, row := range rows {
		out[row.claimID] = row.toDomain()
	}
	return out, nil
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

// trustWriteBatch is how many trust updates one transaction commits.
//
// The full recompute used to write the whole corpus in one transaction, holding
// the write lock for all of it (#466). Each row's update is independent, so a
// pass that stops part-way leaves every committed row correctly rescored and a
// re-run finishes the rest.
var trustWriteBatch = 5000

// trustBatchPause separates batches so other writers get the lock. A writer
// waiting on SQLITE_BUSY retries on its busy handler's schedule, which backs off
// to 100 ms; batches committed back to back leave gaps too short for it to land
// in, so to everyone else the pass still looks like one long lock.
var trustBatchPause = 100 * time.Millisecond

func (r ClaimRepository) applyTrustRows(ctx context.Context, rows []trustRow, scoring domain.TrustScoring) (int, error) {
	written := 0
	for start := 0; start < len(rows); start += trustWriteBatch {
		if start > 0 {
			if err := pause(ctx, trustBatchPause); err != nil {
				return written, err
			}
		}
		batch := rows[start:min(start+trustWriteBatch, len(rows))]
		if err := r.writeTrustBatch(ctx, batch, scoring); err != nil {
			return written, err
		}
		written += len(batch)
	}
	return written, nil
}

func (r ClaimRepository) writeTrustBatch(ctx context.Context, rows []trustRow, scoring domain.TrustScoring) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	qtx := r.q.WithTx(tx)
	for _, row := range rows {
		s := scoring.Score(row.toDomain())
		if err := qtx.UpdateClaimTrust(ctx, sqlcgen.UpdateClaimTrustParams{
			TrustScore:        s,
			TrustComputedAt:   scoring.At.UTC().Format(time.RFC3339Nano),
			TrustModelVersion: scoring.ModelVersion,
			ID:                row.claimID,
		}); err != nil {
			return fmt.Errorf("update trust for %s: %w", row.claimID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit trust update: %w", err)
	}
	return nil
}

// pause waits d, or returns the context's error if it ends first. A zero d
// still reports a context that has already ended.
func pause(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// ApplyBeliefCredit implements [ports.BeliefCreditWriter]: it writes the
// credit-assignment result for one claim — the merged confidence_components audit
// map and the resulting trust_score — in a single UPDATE, bypassing the
// claim_versions / status_history churn a full Upsert would append. The
// confidence_components column already exists in the schema, so credit
// assignment needs no migration. Idempotent: callers pass an already-merged map,
// so re-running writes the same value.
//
// A change to the applied net credit is recorded in claim_credit_history in
// the same transaction (ADR 0036 step 3), so the credit a belief held at an
// earlier instant stays recoverable. A write that leaves it unchanged (an
// inhibition decay, an idempotent re-run) records nothing.
func (r ClaimRepository) ApplyBeliefCredit(ctx context.Context, claimID string, components map[string]float64, trustScore float64) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin apply belief credit tx: %w", err)
	}
	defer rollbackTx(tx)
	prior, err := readTrustInputs(ctx, tx, claimID)
	if err != nil {
		return err
	}
	if !prior.found {
		return fmt.Errorf("apply belief credit: claim %s: %w", claimID, sql.ErrNoRows)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE claims SET confidence_components = ?, trust_score = ? WHERE id = ?`,
		encodeConfidenceComponents(components), trustScore, claimID); err != nil {
		return fmt.Errorf("apply belief credit for %s: %w", claimID, err)
	}
	if err := recordTrustInputChange(ctx, tx, claimID, prior, clock.Now().UTC()); err != nil {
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
	err := inChunks(claimIDs, func(chunk []string) error {
		part, err := r.listCreditHistoryChunk(ctx, chunk)
		out = append(out, part...)
		return err
	})
	if err != nil {
		return nil, err
	}
	// Chunks are each ordered; the whole list must be too.
	sort.SliceStable(out, func(i, j int) bool { return out[i].ChangedAt.Before(out[j].ChangedAt) })
	return out, nil
}

func (r ClaimRepository) listCreditHistoryChunk(ctx context.Context, ids []string) ([]domain.CreditChange, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT claim_id, from_credit, to_credit, changed_at FROM claim_credit_history WHERE claim_id IN (`+placeholders(len(ids))+`) ORDER BY id`, //nolint:gosec // G202: placeholders are literal "?" strings
		anyArgs(ids)...)
	if err != nil {
		return nil, fmt.Errorf("list credit history: %w", err)
	}
	defer closeRows(rows)
	var out []domain.CreditChange
	for rows.Next() {
		var (
			c  domain.CreditChange
			at string
		)
		if err := rows.Scan(&c.ClaimID, &c.From, &c.To, &at); err != nil {
			return nil, fmt.Errorf("scan credit history row: %w", err)
		}
		if c.ChangedAt, err = time.Parse(time.RFC3339Nano, at); err != nil {
			return nil, fmt.Errorf("parse credit history changed_at of %s: %w", c.ClaimID, err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate credit history rows: %w", err)
	}
	return out, nil
}

// AverageTrust returns the mean trust_score across all claims; 0 when
// the table is empty.
func (r ClaimRepository) AverageTrust(ctx context.Context) (float64, error) {
	return r.q.AverageTrust(ctx)
}

// CountClaimsBelowTrust returns how many claims fall under the given
// trust_score threshold. Useful for the metrics output and for
// surfacing low-quality knowledge to the user.
func (r ClaimRepository) CountClaimsBelowTrust(ctx context.Context, threshold float64) (int64, error) {
	return r.q.CountClaimsBelowTrust(ctx, threshold)
}

// RepointEvidence implements [ports.ClaimRepository.RepointEvidence]: the
// loser's links are closed and the winner gains each episode as a link
// recorded now. Single-tx so partial failures don't leave dangling pointers.
func (r ClaimRepository) RepointEvidence(ctx context.Context, fromClaimID, toClaimID string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin repoint evidence tx: %w", err)
	}
	defer rollbackTx(tx)
	now := clock.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO closed_claim_evidence (claim_id, event_id, created_at, closed_at, closed_by, reason)
		 SELECT claim_id, event_id, created_at, ?, ?, ? FROM claim_evidence WHERE claim_id = ?`,
		now, domain.SystemUser, domain.MergeClosedReason(fromClaimID, toClaimID), fromClaimID,
	); err != nil {
		return fmt.Errorf("close evidence of %s: %w", fromClaimID, err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO claim_evidence (claim_id, event_id, created_at)
		 SELECT ?, event_id, ? FROM claim_evidence WHERE claim_id = ?`,
		toClaimID, now, fromClaimID,
	); err != nil {
		return fmt.Errorf("copy evidence %s -> %s: %w", fromClaimID, toClaimID, err)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM claim_evidence WHERE claim_id = ?`, fromClaimID,
	); err != nil {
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
		`DELETE FROM claim_evidence WHERE claim_id = ? AND event_id = ?`, claimID, eventID,
	); err != nil {
		return fmt.Errorf("unlink evidence %s -> %s: %w", claimID, eventID, err)
	}
	return nil
}

// DeleteCascade removes a claim and every claim-keyed row it owns:
// claim_evidence, claim_status_history, claim_versions,
// claim_feedback, claim_expectations, then the claim row. That is the
// full canonical set from [ports.ClaimRepository] — SQLite declares
// all five side tables, so it clears all five. Embeddings,
// relationships, and claim_entities belong to other repositories —
// callers must clean those up separately. Single-tx for atomicity.
func (r ClaimRepository) DeleteCascade(ctx context.Context, claimID string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin claim delete tx: %w", err)
	}
	defer rollbackTx(tx)
	if _, err := tx.ExecContext(ctx, `DELETE FROM claim_evidence WHERE claim_id = ?`, claimID); err != nil {
		return fmt.Errorf("delete claim_evidence: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM closed_claim_evidence WHERE claim_id = ?`, claimID); err != nil {
		return fmt.Errorf("delete closed_claim_evidence: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM claim_status_history WHERE claim_id = ?`, claimID); err != nil {
		return fmt.Errorf("delete claim_status_history: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM claim_validity_history WHERE claim_id = ?`, claimID); err != nil {
		return fmt.Errorf("delete claim_validity_history: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM claim_credit_history WHERE claim_id = ?`, claimID); err != nil {
		return fmt.Errorf("delete claim_credit_history: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM claim_trust_input_history WHERE claim_id = ?`, claimID); err != nil {
		return fmt.Errorf("delete claim_trust_input_history: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM claim_versions WHERE claim_id = ?`, claimID); err != nil {
		return fmt.Errorf("delete claim_versions: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM claim_feedback WHERE claim_id = ?`, claimID); err != nil {
		return fmt.Errorf("delete claim_feedback: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM claim_expectations WHERE claim_id = ?`, claimID); err != nil {
		return fmt.Errorf("delete claim_expectations: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM claims WHERE id = ?`, claimID); err != nil {
		return fmt.Errorf("delete claim: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit claim delete tx: %w", err)
	}
	return nil
}

// CountAll returns the total number of claims stored.
func (r ClaimRepository) CountAll(ctx context.Context) (int64, error) {
	var n int64
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM claims`).Scan(&n); err != nil {
		return 0, fmt.Errorf("count claims: %w", err)
	}
	return n, nil
}

// ListAllEvidence returns every (claim_id, event_id) link in
// claim_evidence. Order is undefined.
func (r ClaimRepository) ListAllEvidence(ctx context.Context) ([]domain.ClaimEvidence, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT claim_id, event_id, created_at FROM claim_evidence`)
	if err != nil {
		return nil, fmt.Errorf("list all claim evidence: %w", err)
	}
	defer closeRows(rows)
	return scanEvidenceRows(rows)
}

// DeleteAll wipes claims plus the rows owned by claims (claim_evidence,
// claim_status_history) inside a single transaction. Caller is
// responsible for cross-repo cleanup (relationships pointing at
// claims, embeddings keyed on claim id).
func (r ClaimRepository) DeleteAll(ctx context.Context) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin claims delete-all tx: %w", err)
	}
	defer rollbackTx(tx)
	if _, err := tx.ExecContext(ctx, `DELETE FROM claim_evidence`); err != nil {
		return fmt.Errorf("delete claim_evidence: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM closed_claim_evidence`); err != nil {
		return fmt.Errorf("delete closed_claim_evidence: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM claim_status_history`); err != nil {
		return fmt.Errorf("delete claim_status_history: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM claim_validity_history`); err != nil {
		return fmt.Errorf("delete claim_validity_history: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM claim_credit_history`); err != nil {
		return fmt.Errorf("delete claim_credit_history: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM claim_trust_input_history`); err != nil {
		return fmt.Errorf("delete claim_trust_input_history: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM claim_versions`); err != nil {
		return fmt.Errorf("delete claim_versions: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM claim_feedback`); err != nil {
		return fmt.Errorf("delete claim_feedback: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM claims`); err != nil {
		return fmt.Errorf("delete claims: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit claims delete-all tx: %w", err)
	}
	return nil
}

// ListIDsMissingEmbedding returns claim ids that have no embedding
// row. Backed by a single anti-join query.
func (r ClaimRepository) ListIDsMissingEmbedding(ctx context.Context) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT c.id FROM claims c
		LEFT JOIN embeddings e ON e.entity_id = c.id AND e.entity_type = 'claim'
		WHERE e.entity_id IS NULL
		ORDER BY c.created_at ASC`)
	if err != nil {
		return nil, fmt.Errorf("list ids missing embedding: %w", err)
	}
	defer closeRows(rows)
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

// ListAllStatusHistory returns every claim_status_history row in
// chronological order. Used by `mnemos audit who` to filter by
// ChangedBy in-process — we keep the filter caller-side so the
// port surface stays small.
func (r ClaimRepository) ListAllStatusHistory(ctx context.Context) ([]domain.ClaimStatusTransition, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT claim_id, from_status, to_status, changed_at, reason, changed_by
		 FROM claim_status_history
		 ORDER BY id ASC`)
	if err != nil {
		return nil, fmt.Errorf("list all status history: %w", err)
	}
	defer closeRows(rows)

	out := make([]domain.ClaimStatusTransition, 0)
	for rows.Next() {
		var (
			cid, from, to, changedAt, reason, changedBy string
		)
		if err := rows.Scan(&cid, &from, &to, &changedAt, &reason, &changedBy); err != nil {
			return nil, fmt.Errorf("scan status_history row: %w", err)
		}
		t, err := time.Parse(time.RFC3339Nano, changedAt)
		if err != nil {
			return nil, fmt.Errorf("parse changed_at: %w", err)
		}
		out = append(out, domain.ClaimStatusTransition{
			ClaimID:    cid,
			FromStatus: domain.ClaimStatus(from),
			ToStatus:   domain.ClaimStatus(to),
			ChangedAt:  t,
			Reason:     reason,
			ChangedBy:  changedBy,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate status_history rows: %w", err)
	}
	return out, nil
}

// ListAll returns every claim stored in the database.
func (r ClaimRepository) ListAll(ctx context.Context) ([]domain.Claim, error) {
	rows, err := r.q.ListAllClaims(ctx)
	if err != nil {
		return nil, fmt.Errorf("list all claims: %w", err)
	}

	claims := make([]domain.Claim, 0, len(rows))
	for _, row := range rows {
		claim, err := mapSQLClaim(row)
		if err != nil {
			return nil, err
		}
		claims = append(claims, claim)
	}

	return claims, nil
}

// ListByTestRequirementRef returns every test_result claim sharing the
// given non-empty TestRequirementRef, ordered TestLastRunAt DESC then
// CreatedAt DESC so the freshest run sorts first when the trust scorer
// breaks a tie. Empty ref short-circuits with no rows, which is also what
// the partial index idx_claims_test_requirement_ref
// (test_requirement_ref, type) WHERE test_requirement_ref != ” covers —
// added in schema v24. Before that this was a full scan of claims.
func (r ClaimRepository) ListByTestRequirementRef(ctx context.Context, ref string) ([]domain.Claim, error) {
	if ref == "" {
		return nil, nil
	}
	rows, err := r.q.ListClaimsByTestRequirementRef(ctx, ref)
	if err != nil {
		return nil, fmt.Errorf("list claims by test_requirement_ref: %w", err)
	}
	claims := make([]domain.Claim, 0, len(rows))
	for _, row := range rows {
		claim, err := mapSQLClaim(row)
		if err != nil {
			return nil, err
		}
		claims = append(claims, claim)
	}
	return claims, nil
}

func mapSQLClaim(row sqlcgen.Claim) (domain.Claim, error) {
	claim := domain.Claim{
		ID:                   row.ID,
		Text:                 row.Text,
		Type:                 domain.ClaimType(row.Type),
		Confidence:           row.Confidence,
		Status:               domain.ClaimStatus(row.Status),
		CreatedBy:            row.CreatedBy,
		TrustScore:           row.TrustScore,
		TrustModelVersion:    row.TrustModelVersion,
		VerifyCount:          int(row.VerifyCount),
		HalfLifeDays:         row.HalfLifeDays,
		HalfLifeClassifier:   row.HalfLifeClassifier,
		ExtractedBy:          row.ExtractedBy,
		Scope:                domain.Scope{Service: row.ScopeService, Env: row.ScopeEnv, Team: row.ScopeTeam},
		SourceDocument:       row.SourceDocument,
		SourceType:           domain.SourceType(row.SourceType),
		SourceAuthority:      row.SourceAuthority,
		Liveness:             domain.LivenessStatus(row.Liveness),
		CitationCount:        int(row.CitationCount),
		ProvenanceRationale:  row.ProvenanceRationale,
		TestID:               row.TestID,
		TestRequirementRef:   row.TestRequirementRef,
		TestAuthor:           row.TestAuthor,
		TestPassCount:        int(row.TestPassCount),
		TestFailCount:        int(row.TestFailCount),
		Visibility:           domain.Visibility(visibilityOrDefault(domain.Visibility(row.Visibility))),
		ConfidenceComponents: decodeConfidenceComponents(row.ConfidenceComponents),
		Lifecycle:            domain.ClaimLifecycle(row.Lifecycle),
		SubjectClass:         domain.SubjectClass(row.SubjectClass),
		Durability:           domain.Durability(row.Durability),
		MergedInto:           row.MergedInto,
	}
	if aa, perr := parseOptionalTime(row.ArchivedAt); perr != nil {
		return domain.Claim{}, fmt.Errorf("parse claim archived_at: %w", perr)
	} else {
		claim.ArchivedAt = aa
	}
	if lv, perr := parseOptionalTime(row.LastVerified); perr != nil {
		return domain.Claim{}, fmt.Errorf("parse claim last_verified: %w", perr)
	} else {
		claim.LastVerified = lv
	}
	if lc, perr := parseOptionalTime(row.LastConfirmed); perr != nil {
		return domain.Claim{}, fmt.Errorf("parse claim last_confirmed: %w", perr)
	} else {
		claim.LastConfirmed = lc
	}
	if tc, perr := parseOptionalTime(row.TrustComputedAt); perr != nil {
		return domain.Claim{}, fmt.Errorf("parse claim trust_computed_at: %w", perr)
	} else {
		claim.TrustComputedAt = tc
	}
	if le, perr := parseOptionalTime(row.LastExecuted); perr != nil {
		return domain.Claim{}, fmt.Errorf("parse claim last_executed: %w", perr)
	} else {
		claim.LastExecuted = le
	}
	if tlm, perr := parseOptionalTime(row.TestLastModified); perr != nil {
		return domain.Claim{}, fmt.Errorf("parse claim test_last_modified: %w", perr)
	} else {
		claim.TestLastModified = tlm
	}
	if tlr, perr := parseOptionalTime(row.TestLastRunAt); perr != nil {
		return domain.Claim{}, fmt.Errorf("parse claim test_last_run_at: %w", perr)
	} else {
		claim.TestLastRunAt = tlr
	}

	t, err := time.Parse(time.RFC3339Nano, row.CreatedAt)
	if err != nil {
		return domain.Claim{}, fmt.Errorf("parse claim created_at: %w", err)
	}
	claim.CreatedAt = t

	if vf, perr := parseOptionalTime(row.ValidFrom); perr != nil {
		return domain.Claim{}, fmt.Errorf("parse claim valid_from: %w", perr)
	} else {
		claim.ValidFrom = vf
	}
	if row.ValidTo.Valid {
		if vt, perr := parseOptionalTime(row.ValidTo.String); perr != nil {
			return domain.Claim{}, fmt.Errorf("parse claim valid_to: %w", perr)
		} else {
			claim.ValidTo = vt
		}
	}

	if err := claim.Validate(); err != nil {
		return domain.Claim{}, fmt.Errorf("validate persisted claim %s: %w", claim.ID, err)
	}

	return claim, nil
}

// parseOptionalTime returns the zero time for empty strings (the
// sentinel produced by ALTER TABLE ADD COLUMN ... DEFAULT ” on
// legacy rows that haven't been touched since the v0.8 migration ran
// the backfill, and the storage form for "no upper bound" on
// valid_to). RFC3339Nano otherwise.
func parseOptionalTime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	return time.Parse(time.RFC3339Nano, s)
}

type claimRowScanner interface {
	Scan(dest ...any) error
}

func scanClaim(scanner claimRowScanner) (domain.Claim, error) {
	var (
		claim                domain.Claim
		claimType            string
		status               string
		createdAt            string
		trustComputedAt      string
		validFrom            string
		validTo              sql.NullString
		lastVerified         string
		verifyCount          int64
		lastConfirmed        string
		halfLifeDays         float64
		scopeService         string
		scopeEnv             string
		scopeTeam            string
		sourceDocument       string
		sourceType           string
		sourceAuthority      float64
		liveness             string
		lastExecuted         string
		citationCount        int64
		provenanceRationale  string
		testID               string
		testRequirementRef   string
		testAuthor           string
		testLastModified     string
		testLastRunAt        string
		testPassCount        int64
		testFailCount        int64
		visibility           string
		confidenceComponents string
		lifecycle            string
		subjectClass         string
		durability           string
		archivedAt           string
	)

	if err := scanner.Scan(
		&claim.ID,
		&claim.Text,
		&claimType,
		&claim.Confidence,
		&status,
		&createdAt,
		&claim.CreatedBy,
		&claim.TrustScore,
		&trustComputedAt,
		&claim.TrustModelVersion,
		&validFrom,
		&validTo,
		&lastVerified,
		&verifyCount,
		&lastConfirmed,
		&halfLifeDays,
		&claim.HalfLifeClassifier,
		&claim.ExtractedBy,
		&scopeService,
		&scopeEnv,
		&scopeTeam,
		&sourceDocument,
		&sourceType,
		&sourceAuthority,
		&liveness,
		&lastExecuted,
		&citationCount,
		&provenanceRationale,
		&testID,
		&testRequirementRef,
		&testAuthor,
		&testLastModified,
		&testLastRunAt,
		&testPassCount,
		&testFailCount,
		&visibility,
		&confidenceComponents,
		&lifecycle,
		&subjectClass,
		&durability,
		&claim.MergedInto,
		&archivedAt,
	); err != nil {
		return domain.Claim{}, err
	}
	if aa, perr := parseOptionalTime(archivedAt); perr != nil {
		return domain.Claim{}, fmt.Errorf("parse claim archived_at: %w", perr)
	} else {
		claim.ArchivedAt = aa
	}
	claim.VerifyCount = int(verifyCount)
	claim.HalfLifeDays = halfLifeDays
	claim.Scope = domain.Scope{Service: scopeService, Env: scopeEnv, Team: scopeTeam}
	claim.SourceDocument = sourceDocument
	claim.SourceType = domain.SourceType(sourceType)
	claim.SourceAuthority = sourceAuthority
	claim.Liveness = domain.LivenessStatus(liveness)
	claim.CitationCount = int(citationCount)
	claim.ProvenanceRationale = provenanceRationale
	claim.TestID = testID
	claim.TestRequirementRef = testRequirementRef
	claim.TestAuthor = testAuthor
	claim.TestPassCount = int(testPassCount)
	claim.TestFailCount = int(testFailCount)
	claim.Visibility = domain.Visibility(visibilityOrDefault(domain.Visibility(visibility)))
	claim.ConfidenceComponents = decodeConfidenceComponents(confidenceComponents)
	claim.Lifecycle = domain.ClaimLifecycle(lifecycle)
	claim.SubjectClass = domain.SubjectClass(subjectClass)
	claim.Durability = domain.Durability(durability)
	if lastVerified != "" {
		if t, perr := time.Parse(time.RFC3339Nano, lastVerified); perr == nil {
			claim.LastVerified = t
		}
	}
	if lc, perr := parseOptionalTime(lastConfirmed); perr != nil {
		return domain.Claim{}, fmt.Errorf("parse claim last_confirmed: %w", perr)
	} else {
		claim.LastConfirmed = lc
	}
	if tc, perr := parseOptionalTime(trustComputedAt); perr != nil {
		return domain.Claim{}, fmt.Errorf("parse claim trust_computed_at: %w", perr)
	} else {
		claim.TrustComputedAt = tc
	}
	if le, perr := parseOptionalTime(lastExecuted); perr != nil {
		return domain.Claim{}, fmt.Errorf("parse claim last_executed: %w", perr)
	} else {
		claim.LastExecuted = le
	}
	if tlm, perr := parseOptionalTime(testLastModified); perr != nil {
		return domain.Claim{}, fmt.Errorf("parse claim test_last_modified: %w", perr)
	} else {
		claim.TestLastModified = tlm
	}
	if tlr, perr := parseOptionalTime(testLastRunAt); perr != nil {
		return domain.Claim{}, fmt.Errorf("parse claim test_last_run_at: %w", perr)
	} else {
		claim.TestLastRunAt = tlr
	}

	claim.Type = domain.ClaimType(claimType)
	claim.Status = domain.ClaimStatus(status)

	t, err := time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return domain.Claim{}, fmt.Errorf("parse claim created_at: %w", err)
	}
	claim.CreatedAt = t

	if vf, perr := parseOptionalTime(validFrom); perr != nil {
		return domain.Claim{}, fmt.Errorf("parse claim valid_from: %w", perr)
	} else {
		claim.ValidFrom = vf
	}
	if validTo.Valid {
		if vt, perr := parseOptionalTime(validTo.String); perr != nil {
			return domain.Claim{}, fmt.Errorf("parse claim valid_to: %w", perr)
		} else {
			claim.ValidTo = vt
		}
	}

	if err := claim.Validate(); err != nil {
		return domain.Claim{}, fmt.Errorf("validate persisted claim %s: %w", claim.ID, err)
	}

	return claim, nil
}

// visibilityOrDefault normalises a Visibility value: empty string and any
// unrecognised value fall back to domain.DefaultVisibility ("team") so that
// legacy rows written before v10 automatically present as team-visible.
func visibilityOrDefault(v domain.Visibility) string {
	switch v {
	case domain.VisibilityPersonal, domain.VisibilityTeam, domain.VisibilityOrg:
		return string(v)
	default:
		return string(domain.DefaultVisibility)
	}
}

// sortedUniqueIDs returns a sorted copy of ids without repeats, so an id
// named twice is scored and counted once even across a chunk border, and the
// caller's slice is left as it was.
func sortedUniqueIDs(ids []string) []string {
	out := slices.Clone(ids)
	slices.Sort(out)
	return slices.Compact(out)
}
