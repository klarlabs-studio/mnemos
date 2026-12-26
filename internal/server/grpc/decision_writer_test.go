package grpc_test

import (
	"context"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
	mnemosv1 "go.klarlabs.de/mnemos/proto/gen/mnemos/v1"
)

// Who wrote a decision comes from the token, never from the request (ADR 0052).
func TestDecisionWriter(t *testing.T) {
	client, conn, issuer := startAuthServer(t)
	person, _, err := issuer.IssueUserToken(domain.User{ID: "usr_1", Status: domain.UserStatusActive}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	agent, _, err := issuer.IssueAgentTokenWithScopes("agt_1", []string{domain.ScopeWildcard}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for id, tc := range map[string]struct {
		token string
		want  domain.WrittenBy
	}{
		"dc_person": {person, domain.WrittenBy{Kind: domain.WriterPerson, ID: "usr_1"}},
		"dc_agent":  {agent, domain.WrittenBy{Kind: domain.WriterAgent, ID: "agt_1"}},
	} {
		_, err := client.AppendDecisions(bearerCtx(t, tc.token), &mnemosv1.AppendDecisionsRequest{
			Decisions: []*mnemosv1.Decision{{Id: id, Statement: "use sqlite", RiskLevel: "low"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		versions, err := conn.Decisions.ListVersions(context.Background(), id)
		if err != nil || len(versions) != 1 {
			t.Fatalf("%s: %d versions, %v", id, len(versions), err)
		}
		if got := versions[0].By; got != tc.want {
			t.Errorf("%s: got %+v, want %+v", id, got, tc.want)
		}
	}
}

// Without a token nobody is known, whatever the request says.
func TestDecisionWriter_WithoutAToken(t *testing.T) {
	client, conn, cleanup := startTestServerWithConn(t)
	defer cleanup()
	if _, err := client.AppendDecisions(context.Background(), &mnemosv1.AppendDecisionsRequest{
		Decisions: []*mnemosv1.Decision{{Id: "dc_1", Statement: "use sqlite", RiskLevel: "low"}},
	}); err != nil {
		t.Fatal(err)
	}
	versions, err := conn.Decisions.ListVersions(context.Background(), "dc_1")
	if err != nil || len(versions) != 1 {
		t.Fatalf("%d versions, %v", len(versions), err)
	}
	if got, want := versions[0].By, (domain.WrittenBy{Kind: domain.WriterUnknown}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}
