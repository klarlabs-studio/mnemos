package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.klarlabs.de/mnemos/internal/attribution"
	"go.klarlabs.de/mnemos/internal/domain"
)

// An export or a push without the decisions says so, instead of looking
// complete.
func TestWarnDecisionsLeftOut(t *testing.T) {
	_, conn := openTestStore(t)
	ctx := context.Background()
	var out strings.Builder
	if err := warnDecisionsLeftOut(ctx, conn, &out, "this export"); err != nil || out.Len() != 0 {
		t.Fatalf("a brain without decisions: %q, %v", out.String(), err)
	}
	if err := conn.Decisions.Append(ctx, domain.Decision{
		ID: "dc_1", Statement: "use sqlite", RiskLevel: domain.RiskLevelLow, ChosenAt: time.Now(),
	}, domain.WrittenBy{}); err != nil {
		t.Fatal(err)
	}
	if err := warnDecisionsLeftOut(ctx, conn, &out, "this export"); err != nil {
		t.Fatal(err)
	}
	if want := "1 decision(s) and their history are not part of this export"; !strings.Contains(out.String(), want) {
		t.Errorf("got %q, want %q in it", out.String(), want)
	}
}

// A request that passes without a token has no known writer.
func TestREST_WithoutATokenNobodyIsKnown(t *testing.T) {
	var got domain.WrittenBy
	handler := jwtAuthMiddleware(nil, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = attribution.From(r.Context(), "usr_9")
	}), false, true /* publicReads */, false)
	for _, target := range []string{"/health", "/v1/decisions"} {
		got = domain.WrittenBy{ID: "not called"}
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, target, nil))
		if want := (domain.WrittenBy{Kind: domain.WriterUnknown}); got != want {
			t.Errorf("%s: got %+v, want %+v", target, got, want)
		}
	}
}
