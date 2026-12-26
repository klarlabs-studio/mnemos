package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"go.klarlabs.de/mnemos/internal/clock"
	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/store/sqlite/sqlcgen"
)

// DecisionRepository provides SQLite-backed storage for recorded
// decisions and their belief link rows.
type DecisionRepository struct {
	db *sql.DB
	q  *sqlcgen.Queries
}

// NewDecisionRepository returns a DecisionRepository backed by db.
func NewDecisionRepository(db *sql.DB) DecisionRepository {
	return DecisionRepository{db: db, q: sqlcgen.New(db)}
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
// one transaction. On SQLite the transaction holds the write lock from the read
// on (_txlock=immediate). A remote libSQL server gives no such lock: there the
// key of decision_versions stops the second of two writers, whose change starts
// again from what the first one left.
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

// tryChange reports whether another writer may have been faster, so that the
// change has to start again.
func (r DecisionRepository) tryChange(ctx context.Context, id string, kind domain.DecisionChange, by domain.WrittenBy, next func(current *domain.Decision) (domain.Decision, error)) (again bool, err error) {
	conn, err := r.overwriting(ctx)
	if err != nil {
		return false, err
	}
	defer conn.release()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin decision change: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	q := r.q.WithTx(tx)

	var current *domain.Decision
	switch d, err := getDecision(ctx, q, id); {
	case err == nil:
		current = &d
	case !errors.Is(err, sql.ErrNoRows):
		return false, err
	}
	after, err := next(current)
	if err != nil {
		return false, err
	}
	last, err := latestDecisionVersion(ctx, q, id)
	if err != nil {
		return false, err
	}
	versions := domain.DecisionVersionsFor(current, last, after, kind, by, clock.Now())
	if len(versions) == 0 {
		return false, nil
	}
	if err := saveDecision(ctx, q, after); err != nil {
		return true, err
	}
	for _, v := range versions {
		if err := appendDecisionVersion(ctx, q, v); err != nil {
			return true, err // the number is taken, or the last attempt reports why not
		}
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit decision change: %w", err)
	}
	return false, nil
}

func saveDecision(ctx context.Context, q *sqlcgen.Queries, d domain.Decision) error {
	alts, err := json.Marshal(d.Alternatives)
	if err != nil {
		return fmt.Errorf("marshal decision alternatives: %w", err)
	}
	refuted, err := json.Marshal(d.RefutedBeliefs)
	if err != nil {
		return fmt.Errorf("marshal decision refuted_beliefs: %w", err)
	}
	if err := q.SaveDecision(ctx, sqlcgen.SaveDecisionParams{
		ID:                 d.ID,
		Statement:          d.Statement,
		Plan:               d.Plan,
		Reasoning:          d.Reasoning,
		RiskLevel:          string(d.RiskLevel),
		AlternativesJson:   string(alts),
		OutcomeID:          d.OutcomeID,
		ChosenAt:           d.ChosenAt.UTC().Format(time.RFC3339Nano),
		CreatedBy:          d.CreatedBy,
		CreatedAt:          d.CreatedAt.UTC().Format(time.RFC3339Nano),
		ScopeService:       d.Scope.Service,
		ScopeEnv:           d.Scope.Env,
		ScopeTeam:          d.Scope.Team,
		RefutedBeliefsJson: string(refuted),
		FailedOutcomeID:    d.FailedOutcomeID,
		DecidedByKind:      string(d.DecidedBy.Kind),
		DecidedBy:          d.DecidedBy.Name,
	}); err != nil {
		return fmt.Errorf("save decision: %w", err)
	}
	return appendDecisionBeliefs(ctx, q, d.ID, d.Beliefs)
}

// GetByID returns the decision plus its belief claim ids.
func (r DecisionRepository) GetByID(ctx context.Context, id string) (domain.Decision, error) {
	d, err := getDecision(ctx, r.q, id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Decision{}, fmt.Errorf("decision %s %w", id, domain.ErrDecisionNotFound)
	}
	return d, err
}

// getDecision returns sql.ErrNoRows for an id that is not stored.
func getDecision(ctx context.Context, q *sqlcgen.Queries, id string) (domain.Decision, error) {
	row, err := q.GetDecisionByID(ctx, id)
	if err != nil {
		return domain.Decision{}, err
	}
	d, err := mapSQLDecision(row)
	if err != nil {
		return domain.Decision{}, err
	}
	d.Beliefs, err = listDecisionBeliefs(ctx, q, id)
	return d, err
}

// ListAll returns every decision newest-first by chosen_at.
func (r DecisionRepository) ListAll(ctx context.Context) ([]domain.Decision, error) {
	rows, err := r.q.ListAllDecisions(ctx)
	if err != nil {
		return nil, err
	}
	return r.hydrateDecisions(ctx, rows)
}

// ListByRiskLevel returns decisions matching the given risk level.
func (r DecisionRepository) ListByRiskLevel(ctx context.Context, level string) ([]domain.Decision, error) {
	rows, err := r.q.ListDecisionsByRiskLevel(ctx, level)
	if err != nil {
		return nil, err
	}
	return r.hydrateDecisions(ctx, rows)
}

// AttachOutcome sets the decision's outcome, so the audit path can replay
// belief -> action -> outcome with one repository fetch. The outcome it
// replaces stays in the versions. A decision that is not stored is an error.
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

// ListVersions returns every state the decision has had, oldest first. The last
// one is the current state, also when no stored version accounts for it.
// Both are read at one moment, so that a change in between does not look like
// one that no version accounts for.
func (r DecisionRepository) ListVersions(ctx context.Context, decisionID string) ([]domain.DecisionVersion, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin reading decision versions: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	q := r.q.WithTx(tx)
	current, err := getDecision(ctx, q, decisionID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("decision %s %w", decisionID, domain.ErrDecisionNotFound)
	}
	if err != nil {
		return nil, err
	}
	rows, err := q.ListDecisionVersions(ctx, decisionID)
	if err != nil {
		return nil, fmt.Errorf("list decision versions: %w", err)
	}
	out := make([]domain.DecisionVersion, 0, len(rows)+1)
	for _, row := range rows {
		v, err := readDecisionVersion(row)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return domain.WithCurrentDecision(out, current), nil
}

// versionsPerRead keeps a read below the number of values a statement may have.
const versionsPerRead = 500

// ListStoredVersions returns the versions stored for each of the decisions.
func (r DecisionRepository) ListStoredVersions(ctx context.Context, decisionIDs []string) (map[string][]domain.DecisionVersion, error) {
	out := make(map[string][]domain.DecisionVersion, len(decisionIDs))
	for ids := range slices.Chunk(decisionIDs, versionsPerRead) {
		rows, err := r.q.ListVersionsOfDecisions(ctx, ids)
		if err != nil {
			return nil, fmt.Errorf("list decision versions: %w", err)
		}
		for _, row := range rows {
			v, err := readDecisionVersion(row)
			if err != nil {
				return nil, err
			}
			out[v.DecisionID] = append(out[v.DecisionID], v)
		}
	}
	return out, nil
}

func readDecisionVersion(row sqlcgen.DecisionVersion) (domain.DecisionVersion, error) {
	v, err := mapDecisionVersion(row)
	if err != nil {
		return domain.DecisionVersion{}, err
	}
	return v, v.ReadState(row.PayloadJson)
}

// latestDecisionVersion returns nil for a decision without versions. A state
// written in a later form comes back empty, so that it counts as one that does
// not account for the current state: an older mnemos has to be able to write.
func latestDecisionVersion(ctx context.Context, q *sqlcgen.Queries, id string) (*domain.DecisionVersion, error) {
	row, err := q.GetLatestDecisionVersion(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get latest decision version: %w", err)
	}
	v, err := mapDecisionVersion(row)
	if err != nil {
		return nil, err
	}
	if state, err := domain.DecodeDecisionState(row.PayloadJson); err == nil {
		v.State = state
	}
	return &v, nil
}

func appendDecisionVersion(ctx context.Context, q *sqlcgen.Queries, v domain.DecisionVersion) error {
	payload, err := domain.EncodeDecisionState(v.State)
	if err != nil {
		return err
	}
	var at string
	if !v.At.IsZero() {
		at = v.At.UTC().Format(time.RFC3339Nano)
	}
	if err := q.AppendDecisionVersion(ctx, sqlcgen.AppendDecisionVersionParams{
		DecisionID: v.DecisionID, Version: int64(v.Version), Change: string(v.Change), PayloadJson: payload,
		ByKind: string(v.By.Kind), ByID: v.By.ID, BySession: v.By.Session, ForUser: v.By.ForUser, ChangedAt: at,
	}); err != nil {
		return fmt.Errorf("append decision version: %w", err)
	}
	return nil
}

func mapDecisionVersion(row sqlcgen.DecisionVersion) (domain.DecisionVersion, error) {
	v := domain.DecisionVersion{
		DecisionID: row.DecisionID, Version: int(row.Version), Change: domain.DecisionChange(row.Change),
		By: domain.WrittenBy{Kind: domain.WriterKind(row.ByKind), ID: row.ByID, Session: row.BySession, ForUser: row.ForUser},
	}
	if row.ChangedAt == "" {
		return v, nil
	}
	at, err := time.Parse(time.RFC3339Nano, row.ChangedAt)
	if err != nil {
		return domain.DecisionVersion{}, fmt.Errorf("parse decision version time: %w", err)
	}
	v.At = at
	return v, nil
}

// CountAll returns the total number of decisions stored.
func (r DecisionRepository) CountAll(ctx context.Context) (int64, error) {
	return r.q.CountDecisions(ctx)
}

// Delete removes a decision, everything that holds its text or names it, and
// adds the line that says so.
func (r DecisionRepository) Delete(ctx context.Context, id string, by domain.WrittenBy) (domain.DeletedText, error) {
	conn, err := r.overwriting(ctx)
	if err != nil {
		return "", err
	}
	defer conn.release()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("begin deleting decision: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, stmt := range []struct {
		what, sql string
		args      []any
	}{
		{"versions", "DELETE FROM decision_versions WHERE decision_id = ?", []any{id}},
		{"references", "DELETE FROM decision_refs WHERE decision_id = ?", []any{id}},
		{"reference history", "DELETE FROM decision_ref_history WHERE decision_id = ?", []any{id}},
		{"links to beliefs", "DELETE FROM decision_beliefs WHERE decision_id = ?", []any{id}},
		{"expected outcome", "DELETE FROM claim_expectations WHERE claim_id = ?", []any{domain.DecisionExpectationKey(id)}},
		{"search vector", "DELETE FROM embeddings WHERE entity_type = ? AND entity_id = ?", []any{domain.RelEntityDecision, id}},
		{"associations", "DELETE FROM entity_relationships WHERE (from_type = ? AND from_id = ?) OR (to_type = ? AND to_id = ?)", []any{domain.RelEntityDecision, id, domain.RelEntityDecision, id}},
		{"id in incidents", `UPDATE incidents SET decision_ids_json =
	(SELECT json_group_array(value) FROM (SELECT value FROM json_each(incidents.decision_ids_json) WHERE value <> ? ORDER BY key))
WHERE EXISTS (SELECT 1 FROM json_each(incidents.decision_ids_json) WHERE value = ?)`, []any{id, id}},
	} {
		if _, err := tx.ExecContext(ctx, stmt.sql, stmt.args...); err != nil {
			return "", fmt.Errorf("delete %s: %w", stmt.what, err)
		}
	}
	res, err := tx.ExecContext(ctx, "DELETE FROM decisions WHERE id = ?", id)
	if err != nil {
		return "", fmt.Errorf("delete decision: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return "", fmt.Errorf("delete decision: %w", err)
	} else if n == 0 {
		return "", fmt.Errorf("decision %s %w", id, domain.ErrDecisionNotFound)
	}
	by = by.OrUnknown()
	if _, err := tx.ExecContext(ctx, "INSERT INTO decision_deletions (by_kind, by_id, by_session, for_user, deleted_at) VALUES (?, ?, ?, ?, ?)", string(by.Kind), by.ID, by.Session, by.ForUser, clock.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return "", fmt.Errorf("record the deletion: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("commit deleting decision: %w", err)
	}
	return conn.emptyLog(ctx), nil
}

// ListDeletions returns the lines Delete wrote, oldest first.
func (r DecisionRepository) ListDeletions(ctx context.Context) ([]domain.DecisionDeletion, error) {
	rows, err := r.db.QueryContext(ctx, "SELECT by_kind, by_id, by_session, for_user, deleted_at FROM decision_deletions ORDER BY id")
	if err != nil {
		return nil, fmt.Errorf("list decision deletions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]domain.DecisionDeletion, 0)
	for rows.Next() {
		var d domain.DecisionDeletion
		var at string
		if err := rows.Scan(&d.By.Kind, &d.By.ID, &d.By.Session, &d.By.ForUser, &at); err != nil {
			return nil, fmt.Errorf("scan decision deletion: %w", err)
		}
		if d.At, err = time.Parse(time.RFC3339Nano, at); err != nil {
			return nil, fmt.Errorf("parse time of decision deletion: %w", err)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list decision deletions: %w", err)
	}
	return out, nil
}

// DeleteAll wipes decisions, their beliefs, versions and references. All are
// named although they would go with their decision: a libSQL connection does not
// enforce foreign keys.
func (r DecisionRepository) DeleteAll(ctx context.Context) error {
	if err := r.q.DeleteAllDecisionRefs(ctx); err != nil {
		return fmt.Errorf("delete all decision references: %w", err)
	}
	if err := r.q.DeleteAllDecisionRefHistory(ctx); err != nil {
		return fmt.Errorf("delete all reference histories: %w", err)
	}
	if err := r.q.DeleteAllDecisionVersions(ctx); err != nil {
		return fmt.Errorf("delete all decision versions: %w", err)
	}
	if err := r.q.DeleteAllDecisionBeliefs(ctx); err != nil {
		return fmt.Errorf("delete all decision beliefs: %w", err)
	}
	return r.q.DeleteAllDecisions(ctx)
}

// AppendBeliefs is idempotent on (decision_id, claim_id).
func (r DecisionRepository) AppendBeliefs(ctx context.Context, decisionID string, claimIDs []string) error {
	return appendDecisionBeliefs(ctx, r.q, decisionID, claimIDs)
}

func appendDecisionBeliefs(ctx context.Context, q *sqlcgen.Queries, decisionID string, claimIDs []string) error {
	for _, cid := range claimIDs {
		if err := q.AppendDecisionBelief(ctx, sqlcgen.AppendDecisionBeliefParams{
			DecisionID: decisionID,
			ClaimID:    cid,
		}); err != nil {
			return fmt.Errorf("append decision belief: %w", err)
		}
	}
	return nil
}

// ListBeliefs returns the claim ids that backed the decision.
func (r DecisionRepository) ListBeliefs(ctx context.Context, decisionID string) ([]string, error) {
	return listDecisionBeliefs(ctx, r.q, decisionID)
}

func listDecisionBeliefs(ctx context.Context, q *sqlcgen.Queries, decisionID string) ([]string, error) {
	rows, err := q.ListDecisionBeliefs(ctx, decisionID)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.ClaimID)
	}
	return out, nil
}

func (r DecisionRepository) hydrateDecisions(ctx context.Context, rows []sqlcgen.Decision) ([]domain.Decision, error) {
	out := make([]domain.Decision, 0, len(rows))
	for _, row := range rows {
		d, err := mapSQLDecision(row)
		if err != nil {
			return nil, err
		}
		bs, err := r.ListBeliefs(ctx, d.ID)
		if err != nil {
			return nil, err
		}
		d.Beliefs = bs
		out = append(out, d)
	}
	return out, nil
}

func mapSQLDecision(row sqlcgen.Decision) (domain.Decision, error) {
	chosen, err := time.Parse(time.RFC3339Nano, row.ChosenAt)
	if err != nil {
		return domain.Decision{}, fmt.Errorf("parse decision.chosen_at: %w", err)
	}
	createdAt, err := time.Parse(time.RFC3339Nano, row.CreatedAt)
	if err != nil {
		return domain.Decision{}, fmt.Errorf("parse decision.created_at: %w", err)
	}
	var alts []string
	if row.AlternativesJson != "" {
		if err := json.Unmarshal([]byte(row.AlternativesJson), &alts); err != nil {
			return domain.Decision{}, fmt.Errorf("unmarshal decision.alternatives_json: %w", err)
		}
	}
	var refuted []string
	src := row.RefutedBeliefsJson
	if src == "" {
		src = "[]"
	}
	if err := json.Unmarshal([]byte(src), &refuted); err != nil {
		return domain.Decision{}, fmt.Errorf("unmarshal decision.refuted_beliefs_json: %w", err)
	}
	return domain.Decision{
		ID:           row.ID,
		Statement:    row.Statement,
		Plan:         row.Plan,
		Reasoning:    row.Reasoning,
		RiskLevel:    domain.RiskLevel(row.RiskLevel),
		Alternatives: alts,
		OutcomeID:    row.OutcomeID,
		ChosenAt:     chosen,
		CreatedBy:    row.CreatedBy,
		CreatedAt:    createdAt,
		Scope: domain.Scope{
			Service: row.ScopeService,
			Env:     row.ScopeEnv,
			Team:    row.ScopeTeam,
		},
		RefutedBeliefs:  refuted,
		FailedOutcomeID: row.FailedOutcomeID,
		DecidedBy:       domain.DecidedBy{Kind: domain.WriterKind(row.DecidedByKind), Name: row.DecidedBy},
	}, nil
}
