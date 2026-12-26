package store_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/store"
)

// A decision's service, environment and team must come back on every backend
// and through every read. Postgres and MySQL had the columns but neither wrote
// nor read them, so a decision recorded with a scope lost it without an error.
func TestDecisionScope_RoundTripAcrossBackends(t *testing.T) {
	backends := openBackends(t)
	libsqlConn, err := store.Open(context.Background(), "libsql://"+filepath.Join(t.TempDir(), "decisions.db"))
	if err != nil {
		t.Fatalf("open libsql: %v", err)
	}
	t.Cleanup(func() { _ = libsqlConn.Close() })
	backends = append(backends, backendConn{name: "libsql", conn: libsqlConn})

	ctx := context.Background()
	want := domain.Scope{Service: "checkout", Env: "production", Team: "payments"}
	for _, b := range backends {
		t.Run(b.name, func(t *testing.T) {
			scoped := domain.Decision{
				ID: "dc-scope-parity", Statement: "ship on friday", RiskLevel: domain.RiskLevelHigh,
				Scope: want, ChosenAt: time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC),
			}
			unscoped := scoped
			unscoped.ID, unscoped.Scope = "dc-scope-none", domain.Scope{}
			for _, d := range []domain.Decision{scoped, unscoped} {
				if err := b.conn.Decisions.Append(ctx, d, domain.WrittenBy{}); err != nil {
					t.Fatalf("append %s: %v", d.ID, err)
				}
			}

			reads := map[string]func(id string) (domain.Decision, error){
				"GetByID": func(id string) (domain.Decision, error) { return b.conn.Decisions.GetByID(ctx, id) },
				"ListAll": func(id string) (domain.Decision, error) {
					ds, err := b.conn.Decisions.ListAll(ctx)
					return decisionByID(ds, id), err
				},
				"ListByRiskLevel": func(id string) (domain.Decision, error) {
					ds, err := b.conn.Decisions.ListByRiskLevel(ctx, string(domain.RiskLevelHigh))
					return decisionByID(ds, id), err
				},
			}
			for name, read := range reads {
				for _, d := range []domain.Decision{scoped, unscoped} {
					got, err := read(d.ID)
					if err != nil {
						t.Fatalf("%s %s: %v", name, d.ID, err)
					}
					if got.ID != d.ID || got.Scope != d.Scope {
						t.Errorf("%s: %q has scope %+v, want %+v", name, got.ID, got.Scope, d.Scope)
					}
				}
			}
		})
	}
}

func decisionByID(ds []domain.Decision, id string) domain.Decision {
	for _, d := range ds {
		if d.ID == id {
			return d
		}
	}
	return domain.Decision{}
}
