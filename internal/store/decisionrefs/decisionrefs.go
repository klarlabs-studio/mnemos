// Package decisionrefs stores the references of decisions (ADR 0051) for every
// SQL store. The stores differ in how they name tables, arguments and times, not
// in what a reference means, so the rules are written once.
package decisionrefs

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

// Beginner starts a transaction.
type Beginner interface {
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
}

// DB is what the repository needs of a database handle.
type DB interface {
	Beginner
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// Dialect is what the SQL stores do differently.
type Dialect struct {
	// Table returns the full name of a table.
	Table func(name string) string
	// Arg returns the placeholder of the n-th argument, counted from 1.
	Arg func(n int) string
	// ForUpdate makes a read lock its row, empty where writers already wait for
	// each other.
	ForUpdate string
	// Change is the name of the history's column "change", quoted where it is a
	// reserved word.
	Change string
	// Writer returns the connection to change references on and what to call
	// afterwards. Nil means any connection.
	Writer func(ctx context.Context) (Beginner, func(), error)
	// Time returns the stored form of a time.
	Time func(at time.Time) any
}

// Repository implements ports.DecisionReferenceRepository.
type Repository struct {
	db DB
	d  Dialect
}

// New returns a repository on db.
func New(db DB, d Dialect) Repository { return Repository{db: db, d: d} }

// idsPerRead keeps a read below the number of values a statement may have.
const idsPerRead = 500

// Add links references to a decision by the rules of [domain.AddReferences].
func (r Repository) Add(ctx context.Context, decisionID string, refs []domain.Reference, origin domain.ReferenceOrigin, by domain.WrittenBy) error {
	return r.change(ctx, decisionID, func(tx *sql.Tx, stored []domain.DecisionReference) error {
		save, history, err := domain.AddReferences(stored, refs, origin, by, clock.Now())
		if err != nil {
			return err
		}
		for _, ref := range save {
			// An accepted suggestion is written anew, with who accepted it.
			if err := r.remove(ctx, tx, decisionID, ref.Reference); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, r.insert("decision_refs", "decision_id", "kind", "ref", "origin", "by_kind", "by_id", "by_session", "for_user", "created_at"),
				decisionID, string(ref.Kind), ref.Ref, string(ref.Origin), string(ref.By.Kind), ref.By.ID, ref.By.Session, ref.By.ForUser, r.d.Time(ref.At)); err != nil {
				return fmt.Errorf("add reference: %w", err)
			}
		}
		return r.appendHistory(ctx, tx, decisionID, history)
	})
}

// Remove takes a reference away. The history keeps that it was there.
func (r Repository) Remove(ctx context.Context, decisionID string, ref domain.Reference, by domain.WrittenBy) error {
	return r.change(ctx, decisionID, func(tx *sql.Tx, stored []domain.DecisionReference) error {
		if !slices.ContainsFunc(stored, func(s domain.DecisionReference) bool { return s.Reference == ref }) {
			return fmt.Errorf("%w: decision %s has no %s", domain.ErrReferenceNotFound, decisionID, ref)
		}
		if err := r.remove(ctx, tx, decisionID, ref); err != nil {
			return err
		}
		return r.appendHistory(ctx, tx, decisionID, []domain.DecisionReferenceChange{
			{Reference: ref, Change: domain.ReferenceWasRemoved, By: by.OrUnknown(), At: clock.Now().UTC()},
		})
	})
}

// change runs do with a decision's references in one transaction. Writers of one
// decision wait for each other, so that none exceeds the limit unseen.
func (r Repository) change(ctx context.Context, decisionID string, do func(tx *sql.Tx, stored []domain.DecisionReference) error) error {
	var writer Beginner = r.db
	if r.d.Writer != nil {
		w, release, err := r.d.Writer(ctx)
		if err != nil {
			return err
		}
		defer release()
		writer = w
	}
	tx, err := writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin changing references: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var id string
	err = tx.QueryRowContext(ctx, fmt.Sprintf("SELECT id FROM %s WHERE id = %s%s", r.d.Table("decisions"), r.d.Arg(1), r.d.ForUpdate), decisionID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("decision %s %w", decisionID, domain.ErrDecisionNotFound)
	}
	if err != nil {
		return fmt.Errorf("find decision: %w", err)
	}
	stored, err := r.read(ctx, tx, []string{decisionID})
	if err != nil {
		return err
	}
	if err := do(tx, stored[decisionID]); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit references: %w", err)
	}
	return nil
}

// List returns the references of each decision, oldest first.
func (r Repository) List(ctx context.Context, decisionIDs []string) (map[string][]domain.DecisionReference, error) {
	out := make(map[string][]domain.DecisionReference, len(decisionIDs))
	for ids := range slices.Chunk(decisionIDs, idsPerRead) {
		found, err := r.read(ctx, r.db, ids)
		if err != nil {
			return nil, err
		}
		for id, refs := range found {
			out[id] = refs
		}
	}
	return out, nil
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func (r Repository) read(ctx context.Context, q querier, ids []string) (map[string][]domain.DecisionReference, error) {
	marks, args := r.args(ids)
	out := map[string][]domain.DecisionReference{}
	err := each(ctx, q, "decision references", fmt.Sprintf(
		"SELECT decision_id, kind, ref, origin, by_kind, by_id, by_session, for_user, created_at FROM %s WHERE decision_id IN (%s) ORDER BY decision_id, created_at, kind, ref",
		r.d.Table("decision_refs"), marks), args, func(rows *sql.Rows) error {
		var id string
		var ref domain.DecisionReference
		if err := rows.Scan(&id, &ref.Kind, &ref.Ref, &ref.Origin, &ref.By.Kind, &ref.By.ID, &ref.By.Session, &ref.By.ForUser, (*storedTime)(&ref.At)); err != nil {
			return err
		}
		out[id] = append(out[id], ref)
		return nil
	})
	// By the time, not by its stored text: "05Z" sorts after "05.1Z".
	for _, refs := range out {
		slices.SortStableFunc(refs, func(a, b domain.DecisionReference) int { return a.At.Compare(b.At) })
	}
	return out, err
}

// History returns every change to a decision's references, oldest first.
func (r Repository) History(ctx context.Context, decisionID string) ([]domain.DecisionReferenceChange, error) {
	out := make([]domain.DecisionReferenceChange, 0)
	err := each(ctx, r.db, "reference history", fmt.Sprintf(
		"SELECT kind, ref, %s, by_kind, by_id, by_session, for_user, changed_at FROM %s WHERE decision_id = %s ORDER BY id",
		r.d.Change, r.d.Table("decision_ref_history"), r.d.Arg(1)), []any{decisionID}, func(rows *sql.Rows) error {
		var c domain.DecisionReferenceChange
		if err := rows.Scan(&c.Kind, &c.Ref, &c.Change, &c.By.Kind, &c.By.ID, &c.By.Session, &c.By.ForUser, (*storedTime)(&c.At)); err != nil {
			return err
		}
		out = append(out, c)
		return nil
	})
	return out, err
}

// DecisionsWith returns the ids of the decisions that carry any of refs. A
// suggestion counts only when suggested is true.
func (r Repository) DecisionsWith(ctx context.Context, refs []domain.Reference, suggested bool) ([]string, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	var where []string
	var args []any
	for _, ref := range refs {
		where = append(where, fmt.Sprintf("(kind = %s AND ref = %s)", r.d.Arg(len(args)+1), r.d.Arg(len(args)+2)))
		args = append(args, string(ref.Kind), ref.Ref)
	}
	query := fmt.Sprintf("SELECT DISTINCT decision_id FROM %s WHERE (%s)", r.d.Table("decision_refs"), strings.Join(where, " OR "))
	if !suggested {
		query += " AND origin = " + r.d.Arg(len(args)+1)
		args = append(args, string(domain.ReferenceGiven))
	}
	var out []string
	err := each(ctx, r.db, "decisions by reference", query+" ORDER BY decision_id", args, func(rows *sql.Rows) error {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		out = append(out, id)
		return nil
	})
	return out, err
}

func (r Repository) remove(ctx context.Context, tx *sql.Tx, decisionID string, ref domain.Reference) error {
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("DELETE FROM %s WHERE decision_id = %s AND kind = %s AND ref = %s",
		r.d.Table("decision_refs"), r.d.Arg(1), r.d.Arg(2), r.d.Arg(3)), decisionID, string(ref.Kind), ref.Ref); err != nil {
		return fmt.Errorf("remove reference: %w", err)
	}
	return nil
}

func (r Repository) appendHistory(ctx context.Context, tx *sql.Tx, decisionID string, changes []domain.DecisionReferenceChange) error {
	for _, c := range changes {
		if _, err := tx.ExecContext(ctx, r.insert("decision_ref_history", "decision_id", "kind", "ref", r.d.Change, "by_kind", "by_id", "by_session", "for_user", "changed_at"),
			decisionID, string(c.Kind), c.Ref, string(c.Change), string(c.By.Kind), c.By.ID, c.By.Session, c.By.ForUser, r.d.Time(c.At)); err != nil {
			return fmt.Errorf("add to reference history: %w", err)
		}
	}
	return nil
}

func (r Repository) insert(table string, columns ...string) string {
	marks, _ := r.args(columns)
	return fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", r.d.Table(table), strings.Join(columns, ", "), marks)
}

// args returns the placeholders for values, and the values as arguments.
func (r Repository) args(values []string) (string, []any) {
	marks, args := make([]string, len(values)), make([]any, len(values))
	for i, v := range values {
		marks[i], args[i] = r.d.Arg(i+1), v
	}
	return strings.Join(marks, ", "), args
}

func each(ctx context.Context, q querier, what, query string, args []any, scan func(rows *sql.Rows) error) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("list %s: %w", what, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return fmt.Errorf("scan %s: %w", what, err)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("list %s: %w", what, err)
	}
	return nil
}

// storedTime reads a time from a time column or from RFC 3339 text.
type storedTime time.Time

// Scan implements sql.Scanner.
func (t *storedTime) Scan(value any) error {
	var text string
	switch v := value.(type) {
	case time.Time:
		*t = storedTime(v.UTC())
		return nil
	case string:
		text = v
	case []byte:
		text = string(v)
	default:
		return fmt.Errorf("a time stored as %T", value)
	}
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return err
	}
	*t = storedTime(at.UTC())
	return nil
}
