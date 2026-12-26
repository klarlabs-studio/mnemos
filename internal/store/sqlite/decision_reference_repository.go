package sqlite

import (
	"context"
	"database/sql"
	"time"

	"go.klarlabs.de/mnemos/internal/store/decisionrefs"
)

// NewDecisionReferenceRepository returns a [ports.DecisionReferenceRepository]
// on a SQLite or libSQL handle. SQLite's transactions hold the write lock from
// their start (_txlock=immediate); on libSQL a second writer is refused.
func NewDecisionReferenceRepository(db *sql.DB) decisionrefs.Repository {
	return decisionrefs.New(db, decisionrefs.Dialect{
		Table:  func(name string) string { return name },
		Arg:    func(int) string { return "?" },
		Change: "change",
		// A reference can name a private project, so deleting its decision must
		// leave no copy of it in the file either.
		Writer: func(ctx context.Context) (decisionrefs.Beginner, func(), error) {
			conn, err := NewDecisionRepository(db).overwriting(ctx)
			return conn, conn.release, err
		},
		Time: func(at time.Time) any { return at.UTC().Format(time.RFC3339Nano) },
	})
}
