package postgres

import (
	"strconv"
	"time"

	"go.klarlabs.de/mnemos/internal/store/decisionrefs"
)

func newDecisionReferenceRepository(db pgQuerier, ns string) decisionrefs.Repository {
	return decisionrefs.New(db, decisionrefs.Dialect{
		Table:     func(name string) string { return qualify(ns, name) },
		Arg:       func(n int) string { return "$" + strconv.Itoa(n) },
		ForUpdate: " FOR UPDATE",
		Change:    "change",
		Time:      func(at time.Time) any { return at.UTC() },
	})
}
