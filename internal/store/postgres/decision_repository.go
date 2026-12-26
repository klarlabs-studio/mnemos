package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.klarlabs.de/mnemos/internal/clock"
	"go.klarlabs.de/mnemos/internal/domain"
)

// DecisionRepository persists recorded decisions in the configured
// Postgres namespace.
type DecisionRepository struct {
	db pgQuerier
	ns string
}

// Append records the decision, or records it again under its id by the rules of
// [domain.Decision.RecordedAgain], and keeps every state it has had.
func (r DecisionRepository) Append(ctx context.Context, decision domain.Decision, by domain.WrittenBy) error {
	if err := decision.Validate(); err != nil {
		return fmt.Errorf("invalid decision: %w", err)
	}
	return r.change(ctx, decision.ID, domain.DecisionRevised, by, func(current *domain.Decision) (domain.Decision, error) {
		if current != nil {
			return current.RecordedAgain(decision), nil
		}
		first := decision
		first.CreatedBy, first.ChosenAt = actorOr(decision.CreatedBy), decision.ChosenAt.UTC()
		if first.CreatedAt.IsZero() {
			first.CreatedAt = clock.Now()
		}
		first.CreatedAt = first.CreatedAt.UTC()
		return first, nil
	})
}

// change replaces a decision's state with the one next returns for it (nil for
// a decision that is not stored) and adds the versions that account for it, in
// one transaction. Of two writers at once, the second waits for the first, or
// starts again from what the first one left.
func (r DecisionRepository) change(ctx context.Context, id string, kind domain.DecisionChange, by domain.WrittenBy, next func(current *domain.Decision) (domain.Decision, error)) error {
	const attempts = 5
	var err error
	for range attempts {
		var again bool
		if again, err = r.tryChange(ctx, id, kind, by, next); !again {
			return err
		}
	}
	return err
}

// lock makes the writers of one decision wait for each other. Without it, a
// writer that commits between this one's reads leaves it with a state and a last
// version that do not belong together, which looks like the change of a mnemos
// that keeps no versions. A decision that is not stored has nothing to lock; its
// first two writers meet at the key of decision_versions.
//
// It is the first statement of the transaction, which holds nothing yet, so it
// cannot deadlock. It waits as long as ctx or the database's own limit allows.
func (r DecisionRepository) lock(ctx context.Context, q decisionQuerier, id string) error {
	rows, err := q.QueryContext(ctx, fmt.Sprintf(`SELECT id FROM %s WHERE id = $1 FOR UPDATE`, qualify(r.ns, "decisions")), id)
	if err != nil {
		return fmt.Errorf("lock decision: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		// Reading the row is what locks it.
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("lock decision: %w", err)
	}
	return nil
}

// tryChange reports whether another writer may have been faster, so that the
// change has to start again.
func (r DecisionRepository) tryChange(ctx context.Context, id string, kind domain.DecisionChange, by domain.WrittenBy, next func(current *domain.Decision) (domain.Decision, error)) (again bool, err error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin decision change: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := r.lock(ctx, tx, id); err != nil {
		return false, err // waited too long: waiting again would only add up
	}
	var current *domain.Decision
	switch d, err := r.get(ctx, tx, id); {
	case err == nil:
		current = &d
	case !errors.Is(err, sql.ErrNoRows):
		return false, err
	}
	after, err := next(current)
	if err != nil {
		return false, err
	}
	last, err := r.latestVersion(ctx, tx, id)
	if err != nil {
		return false, err
	}
	versions := domain.DecisionVersionsFor(current, last, after, kind, by, clock.Now())
	if len(versions) == 0 {
		return false, nil
	}
	if err := r.save(ctx, tx, after); err != nil {
		return true, err
	}
	for _, v := range versions {
		if err := r.appendVersion(ctx, tx, v); err != nil {
			return true, err // the number is taken, or the last attempt reports why not
		}
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit decision change: %w", err)
	}
	return false, nil
}

// decisionQuerier is what a read or write needs, inside a transaction or not.
type decisionQuerier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func (r DecisionRepository) save(ctx context.Context, q decisionQuerier, d domain.Decision) error {
	alts, err := json.Marshal(d.Alternatives)
	if err != nil {
		return fmt.Errorf("marshal decision alternatives: %w", err)
	}
	refuted, err := json.Marshal(d.RefutedBeliefs)
	if err != nil {
		return fmt.Errorf("marshal decision refuted_beliefs: %w", err)
	}
	if _, err := q.ExecContext(ctx, fmt.Sprintf(`
INSERT INTO %s (id, statement, plan, reasoning, risk_level, alternatives_json, outcome_id, chosen_at, created_by, created_at, scope_service, scope_env, scope_team, refuted_beliefs_json, failed_outcome_id, decided_by_kind, decided_by)
VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7, $8, $9, $10, $11, $12, $13, $14::jsonb, $15, $16, $17)
ON CONFLICT (id) DO UPDATE SET
  statement = EXCLUDED.statement,
  plan = EXCLUDED.plan,
  reasoning = EXCLUDED.reasoning,
  risk_level = EXCLUDED.risk_level,
  alternatives_json = EXCLUDED.alternatives_json,
  outcome_id = EXCLUDED.outcome_id,
  scope_service = EXCLUDED.scope_service,
  scope_env = EXCLUDED.scope_env,
  scope_team = EXCLUDED.scope_team,
  refuted_beliefs_json = EXCLUDED.refuted_beliefs_json,
  failed_outcome_id = EXCLUDED.failed_outcome_id,
  decided_by_kind = EXCLUDED.decided_by_kind,
  decided_by = EXCLUDED.decided_by`, qualify(r.ns, "decisions")),
		d.ID, d.Statement, d.Plan, d.Reasoning, string(d.RiskLevel), string(alts), d.OutcomeID,
		d.ChosenAt.UTC(), d.CreatedBy, d.CreatedAt.UTC(),
		d.Scope.Service, d.Scope.Env, d.Scope.Team, string(refuted), d.FailedOutcomeID,
		string(d.DecidedBy.Kind), d.DecidedBy.Name,
	); err != nil {
		return fmt.Errorf("save decision: %w", err)
	}
	return r.linkBeliefs(ctx, q, d.ID, d.Beliefs)
}

// latestVersion returns nil for a decision without versions. A state written in
// a later form comes back empty, so that it counts as one that does not account
// for the current state: an older mnemos has to be able to write.
func (r DecisionRepository) latestVersion(ctx context.Context, q decisionQuerier, id string) (*domain.DecisionVersion, error) {
	v, payload, err := scanDecisionVersion(q.QueryRowContext(ctx, fmt.Sprintf(`
SELECT decision_id, version, change, payload_json, by_kind, by_id, by_session, for_user, changed_at
FROM %s WHERE decision_id = $1 ORDER BY version DESC LIMIT 1`, qualify(r.ns, "decision_versions")), id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get latest decision version: %w", err)
	}
	if state, err := domain.DecodeDecisionState(payload); err == nil {
		v.State = state
	}
	return &v, nil
}

func (r DecisionRepository) appendVersion(ctx context.Context, q decisionQuerier, v domain.DecisionVersion) error {
	payload, err := domain.EncodeDecisionState(v.State)
	if err != nil {
		return err
	}
	if _, err := q.ExecContext(ctx, fmt.Sprintf(`
INSERT INTO %s (decision_id, version, change, payload_json, by_kind, by_id, by_session, for_user, changed_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, qualify(r.ns, "decision_versions")),
		v.DecisionID, v.Version, string(v.Change), payload,
		string(v.By.Kind), v.By.ID, v.By.Session, v.By.ForUser, sql.NullTime{Time: v.At.UTC(), Valid: !v.At.IsZero()},
	); err != nil {
		return fmt.Errorf("append decision version: %w", err)
	}
	return nil
}

// ListVersions returns every state the decision has had, oldest first. The last
// one is the current state, also when no stored version accounts for it.
// Both are read at one moment, so that a change in between does not look like
// one that no version accounts for.
func (r DecisionRepository) ListVersions(ctx context.Context, decisionID string) ([]domain.DecisionVersion, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin reading decision versions: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	current, err := r.get(ctx, tx, decisionID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("decision %s %w", decisionID, domain.ErrDecisionNotFound)
	}
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, fmt.Sprintf(`
SELECT decision_id, version, change, payload_json, by_kind, by_id, by_session, for_user, changed_at
FROM %s WHERE decision_id = $1 ORDER BY version`, qualify(r.ns, "decision_versions")), decisionID)
	if err != nil {
		return nil, fmt.Errorf("list decision versions: %w", err)
	}
	out, err := readDecisionVersions(rows)
	if err != nil {
		return nil, err
	}
	return domain.WithCurrentDecision(out, current), nil
}

// versionsPerRead keeps a read below the number of values a statement may have.
const versionsPerRead = 500

// ListStoredVersions returns the versions stored for each of the decisions.
func (r DecisionRepository) ListStoredVersions(ctx context.Context, decisionIDs []string) (map[string][]domain.DecisionVersion, error) {
	out := make(map[string][]domain.DecisionVersion, len(decisionIDs))
	for ids := range slices.Chunk(decisionIDs, versionsPerRead) {
		marks, args := make([]string, len(ids)), make([]any, len(ids))
		for i, id := range ids {
			marks[i], args[i] = fmt.Sprintf("$%d", i+1), id
		}
		rows, err := r.db.QueryContext(ctx, fmt.Sprintf(`
SELECT decision_id, version, change, payload_json, by_kind, by_id, by_session, for_user, changed_at
FROM %s WHERE decision_id IN (%s) ORDER BY decision_id, version`, qualify(r.ns, "decision_versions"), strings.Join(marks, ", ")), args...)
		if err != nil {
			return nil, fmt.Errorf("list decision versions: %w", err)
		}
		versions, err := readDecisionVersions(rows)
		if err != nil {
			return nil, err
		}
		for _, v := range versions {
			out[v.DecisionID] = append(out[v.DecisionID], v)
		}
	}
	return out, nil
}

// readDecisionVersions reads and closes rows.
func readDecisionVersions(rows *sql.Rows) ([]domain.DecisionVersion, error) {
	defer func() { _ = rows.Close() }()
	out := make([]domain.DecisionVersion, 0)
	for rows.Next() {
		v, payload, err := scanDecisionVersion(rows)
		if err != nil {
			return nil, fmt.Errorf("scan decision version: %w", err)
		}
		if err := v.ReadState(payload); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list decision versions: %w", err)
	}
	return out, nil
}

func scanDecisionVersion(row interface{ Scan(dest ...any) error }) (v domain.DecisionVersion, payload string, err error) {
	var at sql.NullTime
	if err := row.Scan(&v.DecisionID, &v.Version, &v.Change, &payload, &v.By.Kind, &v.By.ID, &v.By.Session, &v.By.ForUser, &at); err != nil {
		return domain.DecisionVersion{}, "", err
	}
	if at.Valid {
		v.At = at.Time.UTC()
	}
	return v, payload, nil
}

// GetByID returns the decision plus its beliefs.
func (r DecisionRepository) GetByID(ctx context.Context, id string) (domain.Decision, error) {
	d, err := r.get(ctx, r.db, id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Decision{}, fmt.Errorf("decision %s %w", id, domain.ErrDecisionNotFound)
	}
	return d, err
}

// get returns sql.ErrNoRows for an id that is not stored.
func (r DecisionRepository) get(ctx context.Context, q decisionQuerier, id string) (domain.Decision, error) {
	d, err := scanDecisionRow(q.QueryRowContext(ctx, fmt.Sprintf(`
SELECT id, statement, plan, reasoning, risk_level, alternatives_json::text, outcome_id, chosen_at, created_by, created_at, scope_service, scope_env, scope_team, refuted_beliefs_json::text, failed_outcome_id, decided_by_kind, decided_by
FROM %s WHERE id = $1`, qualify(r.ns, "decisions")), id))
	if err != nil {
		return domain.Decision{}, err
	}
	d.Beliefs, err = r.beliefs(ctx, q, id)
	return d, err
}

// ListAll returns every decision newest-first.
func (r DecisionRepository) ListAll(ctx context.Context) ([]domain.Decision, error) {
	rows, err := r.db.QueryContext(ctx, fmt.Sprintf(`
SELECT id, statement, plan, reasoning, risk_level, alternatives_json::text, outcome_id, chosen_at, created_by, created_at, scope_service, scope_env, scope_team, refuted_beliefs_json::text, failed_outcome_id, decided_by_kind, decided_by
FROM %s ORDER BY chosen_at DESC`, qualify(r.ns, "decisions")))
	if err != nil {
		return nil, fmt.Errorf("list all decisions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return r.collectDecisionRows(ctx, rows)
}

// ListByRiskLevel returns decisions filtered by risk level.
func (r DecisionRepository) ListByRiskLevel(ctx context.Context, level string) ([]domain.Decision, error) {
	rows, err := r.db.QueryContext(ctx, fmt.Sprintf(`
SELECT id, statement, plan, reasoning, risk_level, alternatives_json::text, outcome_id, chosen_at, created_by, created_at, scope_service, scope_env, scope_team, refuted_beliefs_json::text, failed_outcome_id, decided_by_kind, decided_by
FROM %s WHERE risk_level = $1 ORDER BY chosen_at DESC`, qualify(r.ns, "decisions")), level)
	if err != nil {
		return nil, fmt.Errorf("list decisions by risk_level: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return r.collectDecisionRows(ctx, rows)
}

// AttachOutcome sets the decision's outcome. The one it replaces stays in the
// versions. A decision that is not stored is an error.
func (r DecisionRepository) AttachOutcome(ctx context.Context, decisionID, outcomeID string, by domain.WrittenBy) error {
	return r.change(ctx, decisionID, domain.DecisionOutcomeAttached, by, func(current *domain.Decision) (domain.Decision, error) {
		if current == nil {
			return domain.Decision{}, fmt.Errorf("decision %s %w", decisionID, domain.ErrDecisionNotFound)
		}
		after := *current
		after.OutcomeID = outcomeID
		return after, nil
	})
}

// CountAll returns the total number of decisions stored.
func (r DecisionRepository) CountAll(ctx context.Context) (int64, error) {
	var n int64
	if err := r.db.QueryRowContext(ctx, fmt.Sprintf(
		`SELECT COUNT(*) FROM %s`, qualify(r.ns, "decisions"),
	)).Scan(&n); err != nil {
		return 0, fmt.Errorf("count decisions: %w", err)
	}
	return n, nil
}

// Delete removes a decision, everything that holds its text or names it, and
// adds the line that says so.
func (r DecisionRepository) Delete(ctx context.Context, id string, by domain.WrittenBy) (domain.DeletedText, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("begin deleting decision: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// Writers of this decision wait, so that none adds a version meanwhile.
	if err := r.lock(ctx, tx, id); err != nil {
		return "", err
	}
	for _, stmt := range []struct {
		what, sql string
		args      []any
	}{
		{"versions", fmt.Sprintf("DELETE FROM %s WHERE decision_id = $1", qualify(r.ns, "decision_versions")), []any{id}},
		{"references", fmt.Sprintf("DELETE FROM %s WHERE decision_id = $1", qualify(r.ns, "decision_refs")), []any{id}},
		{"reference history", fmt.Sprintf("DELETE FROM %s WHERE decision_id = $1", qualify(r.ns, "decision_ref_history")), []any{id}},
		{"links to beliefs", fmt.Sprintf("DELETE FROM %s WHERE decision_id = $1", qualify(r.ns, "decision_beliefs")), []any{id}},
		{"expected outcome", fmt.Sprintf("DELETE FROM %s WHERE claim_id = $1", qualify(r.ns, "claim_expectations")), []any{domain.DecisionExpectationKey(id)}},
		{"search vector", fmt.Sprintf("DELETE FROM %s WHERE entity_type = $1 AND entity_id = $2", qualify(r.ns, "embeddings")), []any{domain.RelEntityDecision, id}},
		{"associations", fmt.Sprintf("DELETE FROM %s WHERE (from_type = $1 AND from_id = $2) OR (to_type = $1 AND to_id = $2)", qualify(r.ns, "entity_relationships")), []any{domain.RelEntityDecision, id}},
		{"id in incidents", fmt.Sprintf("UPDATE %s SET decision_ids_json = decision_ids_json - $1::text WHERE decision_ids_json @> jsonb_build_array($1::text)", qualify(r.ns, "incidents")), []any{id}},
	} {
		if _, err := tx.ExecContext(ctx, stmt.sql, stmt.args...); err != nil {
			return "", fmt.Errorf("delete %s: %w", stmt.what, err)
		}
	}
	res, err := tx.ExecContext(ctx, fmt.Sprintf("DELETE FROM %s WHERE id = $1", qualify(r.ns, "decisions")), id)
	if err != nil {
		return "", fmt.Errorf("delete decision: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return "", fmt.Errorf("delete decision: %w", err)
	} else if n == 0 {
		return "", fmt.Errorf("decision %s %w", id, domain.ErrDecisionNotFound)
	}
	by = by.OrUnknown()
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("INSERT INTO %s (by_kind, by_id, by_session, for_user, deleted_at) VALUES ($1, $2, $3, $4, $5)", qualify(r.ns, "decision_deletions")), string(by.Kind), by.ID, by.Session, by.ForUser, clock.Now().UTC()); err != nil {
		return "", fmt.Errorf("record the deletion: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("commit deleting decision: %w", err)
	}
	return domain.DeletedTextUntilCleanup, nil
}

// ListDeletions returns the lines Delete wrote, oldest first.
func (r DecisionRepository) ListDeletions(ctx context.Context) ([]domain.DecisionDeletion, error) {
	rows, err := r.db.QueryContext(ctx, fmt.Sprintf("SELECT by_kind, by_id, by_session, for_user, deleted_at FROM %s ORDER BY id", qualify(r.ns, "decision_deletions")))
	if err != nil {
		return nil, fmt.Errorf("list decision deletions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]domain.DecisionDeletion, 0)
	for rows.Next() {
		var d domain.DecisionDeletion
		if err := rows.Scan(&d.By.Kind, &d.By.ID, &d.By.Session, &d.By.ForUser, &d.At); err != nil {
			return nil, fmt.Errorf("scan decision deletion: %w", err)
		}
		d.At = d.At.UTC()
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list decision deletions: %w", err)
	}
	return out, nil
}

// DeleteAll wipes decisions + decision_beliefs.
func (r DecisionRepository) DeleteAll(ctx context.Context) error {
	if _, err := r.db.ExecContext(ctx, fmt.Sprintf(
		`DELETE FROM %s`, qualify(r.ns, "decision_beliefs"),
	)); err != nil {
		return fmt.Errorf("delete all decision beliefs: %w", err)
	}
	if _, err := r.db.ExecContext(ctx, fmt.Sprintf(
		`DELETE FROM %s`, qualify(r.ns, "decisions"),
	)); err != nil {
		return fmt.Errorf("delete all decisions: %w", err)
	}
	return nil
}

// AppendBeliefs is idempotent on (decision_id, claim_id).
func (r DecisionRepository) AppendBeliefs(ctx context.Context, decisionID string, claimIDs []string) error {
	return r.linkBeliefs(ctx, r.db, decisionID, claimIDs)
}

func (r DecisionRepository) linkBeliefs(ctx context.Context, q decisionQuerier, decisionID string, claimIDs []string) error {
	for _, cid := range claimIDs {
		if _, err := q.ExecContext(ctx, fmt.Sprintf(`
INSERT INTO %s (decision_id, claim_id) VALUES ($1, $2)
ON CONFLICT (decision_id, claim_id) DO NOTHING`, qualify(r.ns, "decision_beliefs")), decisionID, cid); err != nil {
			return fmt.Errorf("append decision belief: %w", err)
		}
	}
	return nil
}

// ListBeliefs returns the claim ids that backed the decision.
func (r DecisionRepository) ListBeliefs(ctx context.Context, decisionID string) ([]string, error) {
	return r.beliefs(ctx, r.db, decisionID)
}

func (r DecisionRepository) beliefs(ctx context.Context, q decisionQuerier, decisionID string) ([]string, error) {
	rows, err := q.QueryContext(ctx, fmt.Sprintf(
		`SELECT claim_id FROM %s WHERE decision_id = $1 ORDER BY claim_id`,
		qualify(r.ns, "decision_beliefs"),
	), decisionID)
	if err != nil {
		return nil, fmt.Errorf("list decision beliefs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]string, 0)
	for rows.Next() {
		var cid string
		if err := rows.Scan(&cid); err != nil {
			return nil, err
		}
		out = append(out, cid)
	}
	return out, rows.Err()
}

func (r DecisionRepository) collectDecisionRows(ctx context.Context, rows *sql.Rows) ([]domain.Decision, error) {
	out := make([]domain.Decision, 0)
	for rows.Next() {
		d, err := scanDecisionRows(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		bs, err := r.ListBeliefs(ctx, out[i].ID)
		if err != nil {
			return nil, err
		}
		out[i].Beliefs = bs
	}
	return out, nil
}

func scanDecisionRow(row *sql.Row) (domain.Decision, error) {
	var d domain.Decision
	var risk, altsRaw, refutedRaw string
	if err := row.Scan(
		&d.ID, &d.Statement, &d.Plan, &d.Reasoning, &risk,
		&altsRaw, &d.OutcomeID, &d.ChosenAt, &d.CreatedBy, &d.CreatedAt,
		&d.Scope.Service, &d.Scope.Env, &d.Scope.Team,
		&refutedRaw, &d.FailedOutcomeID, &d.DecidedBy.Kind, &d.DecidedBy.Name,
	); err != nil {
		return domain.Decision{}, err
	}
	d.RiskLevel = domain.RiskLevel(risk)
	if err := unmarshalStrings(altsRaw, &d.Alternatives); err != nil {
		return domain.Decision{}, err
	}
	if err := unmarshalStrings(refutedRaw, &d.RefutedBeliefs); err != nil {
		return domain.Decision{}, err
	}
	return d, nil
}

func scanDecisionRows(rows *sql.Rows) (domain.Decision, error) {
	var d domain.Decision
	var risk, altsRaw, refutedRaw string
	if err := rows.Scan(
		&d.ID, &d.Statement, &d.Plan, &d.Reasoning, &risk,
		&altsRaw, &d.OutcomeID, &d.ChosenAt, &d.CreatedBy, &d.CreatedAt,
		&d.Scope.Service, &d.Scope.Env, &d.Scope.Team,
		&refutedRaw, &d.FailedOutcomeID, &d.DecidedBy.Kind, &d.DecidedBy.Name,
	); err != nil {
		return domain.Decision{}, err
	}
	d.RiskLevel = domain.RiskLevel(risk)
	if err := unmarshalStrings(altsRaw, &d.Alternatives); err != nil {
		return domain.Decision{}, err
	}
	if err := unmarshalStrings(refutedRaw, &d.RefutedBeliefs); err != nil {
		return domain.Decision{}, err
	}
	return d, nil
}

func unmarshalStrings(raw string, dst *[]string) error {
	if strings.TrimSpace(raw) == "" || raw == "null" {
		*dst = nil
		return nil
	}
	out := []string{}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return fmt.Errorf("unmarshal string slice: %w", err)
	}
	*dst = out
	return nil
}
