package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
)

// journalDefaultLimit caps an unbounded journal read.
const journalDefaultLimit = 100

// JournalRepository is the SQLite-backed append-only cognitive journal (ADR 0018).
type JournalRepository struct {
	db *sql.DB
}

// NewJournalRepository returns a JournalRepository backed by db.
func NewJournalRepository(db *sql.DB) JournalRepository {
	return JournalRepository{db: db}
}

// Append persists journal entries. Idempotent on id (ON CONFLICT DO NOTHING).
func (r JournalRepository) Append(ctx context.Context, entries []domain.JournalEntry) error {
	for _, e := range entries {
		if err := e.Validate(); err != nil {
			return fmt.Errorf("invalid journal entry: %w", err)
		}
		data := e.Data
		if data == "" {
			data = "{}"
		}
		if _, err := r.db.ExecContext(ctx,
			`INSERT INTO cognitive_journal (id, at, run_id, kind, subject_id, data)
			 VALUES (?, ?, ?, ?, ?, ?)
			 ON CONFLICT(id) DO NOTHING`,
			e.ID, e.At.UTC().Format(time.RFC3339Nano), e.RunID, e.Kind, e.SubjectID, data); err != nil {
			return fmt.Errorf("append journal entry %s: %w", e.ID, err)
		}
	}
	return nil
}

// List returns the most recent entries of the given kind (empty = any), newest first.
func (r JournalRepository) List(ctx context.Context, kind string, limit int) ([]domain.JournalEntry, error) {
	if limit <= 0 {
		limit = journalDefaultLimit
	}
	var (
		rows *sql.Rows
		err  error
	)
	if kind == "" {
		rows, err = r.db.QueryContext(ctx,
			`SELECT id, at, run_id, kind, subject_id, data FROM cognitive_journal ORDER BY at DESC, id DESC LIMIT ?`, limit)
	} else {
		rows, err = r.db.QueryContext(ctx,
			`SELECT id, at, run_id, kind, subject_id, data FROM cognitive_journal WHERE kind = ? ORDER BY at DESC, id DESC LIMIT ?`, kind, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("list journal: %w", err)
	}
	defer closeRows(rows)
	return scanJournalRows(rows)
}

// ListKindPage implements ports.JournalKindPager: entries of kind, newest
// first, skipping offset of them.
func (r JournalRepository) ListKindPage(ctx context.Context, kind string, offset, limit int) ([]domain.JournalEntry, error) {
	if limit <= 0 {
		limit = journalDefaultLimit
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, at, run_id, kind, subject_id, data FROM cognitive_journal WHERE kind = ? ORDER BY at DESC, id DESC LIMIT ? OFFSET ?`,
		kind, limit, max(offset, 0))
	if err != nil {
		return nil, fmt.Errorf("page journal: %w", err)
	}
	defer closeRows(rows)
	return scanJournalRows(rows)
}

// ListBySubject returns the most recent entries for one subject id, newest first.
func (r JournalRepository) ListBySubject(ctx context.Context, subjectID string, limit int) ([]domain.JournalEntry, error) {
	if limit <= 0 {
		limit = journalDefaultLimit
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, at, run_id, kind, subject_id, data FROM cognitive_journal WHERE subject_id = ? ORDER BY at DESC, id DESC LIMIT ?`, subjectID, limit)
	if err != nil {
		return nil, fmt.Errorf("list journal by subject: %w", err)
	}
	defer closeRows(rows)
	return scanJournalRows(rows)
}

// ListBySubjects implements ports.JournalSubjectsLister.
func (r JournalRepository) ListBySubjects(ctx context.Context, subjectIDs, kinds []string) ([]domain.JournalEntry, error) {
	if len(subjectIDs) == 0 || len(kinds) == 0 {
		return []domain.JournalEntry{}, nil
	}
	args := append(anyArgs(subjectIDs), anyArgs(kinds)...)
	rows, err := r.db.QueryContext(ctx, `SELECT id, at, run_id, kind, subject_id, data FROM cognitive_journal
		WHERE subject_id IN (`+placeholders(len(subjectIDs))+`) AND kind IN (`+placeholders(len(kinds))+`)
		ORDER BY at ASC, id ASC`, args...)
	if err != nil {
		return nil, fmt.Errorf("list journal by subjects: %w", err)
	}
	defer closeRows(rows)
	return scanJournalRows(rows)
}

func scanJournalRows(rows *sql.Rows) ([]domain.JournalEntry, error) {
	out := make([]domain.JournalEntry, 0)
	for rows.Next() {
		var id, atStr, runID, kind, subjectID, data string
		if err := rows.Scan(&id, &atStr, &runID, &kind, &subjectID, &data); err != nil {
			return nil, fmt.Errorf("scan journal row: %w", err)
		}
		at, err := time.Parse(time.RFC3339Nano, atStr)
		if err != nil {
			return nil, fmt.Errorf("parse journal.at: %w", err)
		}
		out = append(out, domain.JournalEntry{ID: id, At: at, RunID: runID, Kind: kind, SubjectID: subjectID, Data: data})
	}
	return out, rows.Err()
}
