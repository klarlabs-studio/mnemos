package mysql

import (
	"database/sql"
	"time"

	"go.klarlabs.de/mnemos/internal/store/decisionrefs"
)

func newDecisionReferenceRepository(db *sql.DB) decisionrefs.Repository {
	return decisionrefs.New(db, decisionrefs.Dialect{
		Table:     func(name string) string { return name },
		Arg:       func(int) string { return "?" },
		ForUpdate: " FOR UPDATE",
		Change:    "`change`",
		Time:      func(at time.Time) any { return at.UTC() },
	})
}
