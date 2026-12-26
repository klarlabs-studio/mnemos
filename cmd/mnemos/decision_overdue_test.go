package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/metadata"

	"go.klarlabs.de/mnemos/client"
	"go.klarlabs.de/mnemos/internal/auth"
	"go.klarlabs.de/mnemos/internal/domain"
	mnemosv1 "go.klarlabs.de/mnemos/proto/gen/mnemos/v1"
)

// Every surface answers the same: which decisions are overdue, and what was
// expected. A token limited to run A learns neither for a decision that also
// rests on a belief from run B.
func TestOverdueDecisions_SameOnEverySurface(t *testing.T) {
	f := newBindingFixture(t)
	f.seedBeliefInRun(t, "cl-run-a", "run-a", "run a latency is 50ms")
	f.seedBeliefInRun(t, "cl-run-b", "run-b", "run b latency is 80ms")
	ctx := context.Background()
	past, future := time.Now().UTC().Add(-time.Hour).Truncate(time.Second), time.Now().UTC().Add(time.Hour)
	for _, d := range []struct {
		id      string
		beliefs []string
		horizon time.Time
	}{
		{"dc-late-a", []string{"cl-run-a"}, past},
		{"dc-late-both", []string{"cl-run-a", "cl-run-b"}, past},
		{"dc-later", []string{"cl-run-a"}, future},
		{"dc-plain", nil, time.Time{}},
	} {
		if err := f.conn.Decisions.Append(ctx, domain.Decision{ID: d.id, Statement: d.id, RiskLevel: domain.RiskLevelLow, Beliefs: d.beliefs, ChosenAt: past}, domain.WrittenBy{}); err != nil {
			t.Fatal(err)
		}
		if err := f.conn.Decisions.AppendBeliefs(ctx, d.id, d.beliefs); err != nil {
			t.Fatal(err)
		}
		if d.horizon.IsZero() {
			continue
		}
		if err := f.conn.Expectations.Upsert(ctx, domain.Expectation{ClaimID: domain.DecisionExpectationKey(d.id), Predicted: 300, Tolerance: 50, Horizon: d.horizon, CreatedAt: past}); err != nil {
			t.Fatal(err)
		}
	}
	scopes, runs := []string{domain.ScopeClaimsWrite}, []string{"run-a"}
	limited, _, err := f.issuer.IssueAgentTokenWithScopesAndRuns("agt_run_a", scopes, runs, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	type surface struct {
		overdue  func(ctx context.Context) ([]string, error)
		expected func(ctx context.Context, id string) (predicted float64, horizon time.Time, shown bool, err error)
	}
	rest := func(c *client.Client) surface {
		return surface{
			overdue: func(ctx context.Context) ([]string, error) {
				ds, err := c.ListOverdueDecisions(ctx, 0)
				var ids []string
				for _, d := range ds {
					ids = append(ids, d.ID)
				}
				return ids, err
			},
			expected: func(ctx context.Context, id string) (float64, time.Time, bool, error) {
				d, err := c.GetDecision(ctx, id)
				if err != nil || d.Expectation == nil {
					return 0, time.Time{}, false, err
				}
				at, err := time.Parse(time.RFC3339, d.Expectation.Horizon)
				return d.Expectation.Predicted, at, true, err
			},
		}
	}
	mcp := surface{
		overdue: func(ctx context.Context) ([]string, error) {
			out, err := mcpRunQueryDecisions(ctx, mcpQueryDecisionsInput{Overdue: true})
			var ids []string
			for _, d := range out.Decisions {
				ids = append(ids, d.ID)
			}
			return ids, err
		},
		expected: func(ctx context.Context, id string) (float64, time.Time, bool, error) {
			d, err := mcpGetDecision(ctx, f.mem, mcpGetDecisionInput{ID: id})
			if err != nil || d.Expectation == nil {
				return 0, time.Time{}, false, err
			}
			at, err := time.Parse(time.RFC3339, d.Expectation.Horizon)
			return d.Expectation.Predicted, at, true, err
		},
	}
	grpc := surface{
		overdue: func(ctx context.Context) ([]string, error) {
			out, err := f.grpc.ListDecisions(ctx, &mnemosv1.ListDecisionsRequest{Overdue: true})
			var ids []string
			for _, d := range out.GetDecisions() {
				ids = append(ids, d.GetId())
			}
			return ids, err
		},
		expected: func(ctx context.Context, id string) (float64, time.Time, bool, error) {
			d, err := f.grpc.GetDecision(ctx, &mnemosv1.GetDecisionRequest{Id: id})
			e := d.GetExpectation()
			return e.GetPredicted(), e.GetHorizon().AsTime(), e != nil, err
		},
	}
	withToken := func(token string) context.Context {
		return metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+token)
	}

	for _, tt := range []struct {
		name    string
		ctx     context.Context
		on      surface
		limited bool
	}{
		{"REST", ctx, rest(f.client(t, scopes...)), false},
		{"MCP", ctx, mcp, false},
		{"gRPC", withToken(f.token(t, scopes...)), grpc, false},
		{"REST, run a only", ctx, rest(client.New(f.rest.URL, client.WithToken(limited))), true},
		{"MCP, run a only", withClaims(ctx, &auth.Claims{Runs: runs}), mcp, true},
		{"gRPC, run a only", withToken(limited), grpc, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			want := []string{"dc-late-a", "dc-late-both"}
			if tt.limited {
				want = want[:1]
			}
			got, err := tt.on.overdue(tt.ctx)
			slices.Sort(got)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("overdue = %v, %v; want %v", got, err, want)
			}
			for id, visible := range map[string]bool{"dc-late-a": true, "dc-late-both": !tt.limited, "dc-plain": false} {
				predicted, horizon, shown, err := tt.on.expected(tt.ctx, id)
				if err != nil || shown != visible {
					t.Errorf("%s: expected outcome shown = %v, %v; want %v", id, shown, err, visible)
				} else if shown && (predicted != 300 || !horizon.Equal(past)) {
					t.Errorf("%s: predicted %v by %v, want 300 by %v", id, predicted, horizon, past)
				}
			}
		})
	}
}

func TestOverdueDecisions_RESTRefusesAnUnclearValue(t *testing.T) {
	f := newBindingFixture(t)
	req, err := http.NewRequest(http.MethodGet, f.rest.URL+"/v1/decisions?overdue=maybe", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+f.token(t, domain.ScopeClaimsWrite))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("status %d, want 400", resp.StatusCode)
	}
}

func TestDecisionCommands_FromExpectationToObservedValue(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	run := func(args ...string) (string, int) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = home
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"), "HOME=" + home, "USERPROFILE=" + home,
			"MNEMOS_DB_URL=sqlite://" + filepath.Join(home, "brain.db"), "MNEMOS_LLM_PROVIDER=none",
			"MNEMOS_EMBED_PROVIDER=none", runCommandEnv + "=1",
		}
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return stderr.String(), exit.ExitCode()
		}
		if err != nil {
			t.Fatal(err)
		}
		return string(out), 0
	}
	must := func(args ...string) string {
		t.Helper()
		out, code := run(args...)
		if code != 0 {
			t.Fatalf("mnemos %v: exit %d: %s", args, code, out)
		}
		return out
	}

	must("process", "--text", "Checkout latency rose to 900 ms after the cache change.")
	var brain struct {
		Beliefs []struct {
			ID string `json:"id"`
		} `json:"beliefs"`
	}
	if err := json.Unmarshal([]byte(must("audit")), &brain); err != nil || len(brain.Beliefs) == 0 {
		t.Fatalf("beliefs from audit: %+v, %v", brain, err)
	}
	belief := brain.Beliefs[0].ID

	must("decision", "record", "--id", "dc-1", "--statement", "Raise the cache size", "--belief", belief,
		"--expect", "300", "--tolerance", "50", "--horizon", "2020-01-01")
	if out := must("decision", "list", "--overdue"); !strings.Contains(out, `"dc-1"`) {
		t.Errorf("overdue list lacks dc-1: %s", out)
	}
	must("decision", "observe", "dc-1", "310")
	if out := must("decision", "list", "--overdue"); strings.TrimSpace(out) != "[]" {
		t.Errorf("overdue after observing: %s, want none", out)
	}
	if out := must("decision", "show", "dc-1"); !strings.Contains(out, `"Observed": 310`) {
		t.Errorf("show lacks the observed value: %s", out)
	}

	for _, tt := range []struct {
		name string
		args []string
		want string
	}{
		{"horizon without a value", []string{"decision", "record", "--statement", "s", "--horizon", "2020-01-01"}, "--expect"},
		{"rests on nothing", []string{"decision", "record", "--statement", "s", "--expect", "3"}, "at least one belief"},
		{"not a number", []string{"decision", "record", "--statement", "s", "--expect", "many"}, "not a number"},
		{"nothing expected", []string{"decision", "observe", "dc-none", "4"}, "no expected outcome"},
	} {
		if msg, code := run(tt.args...); code != int(ExitUsage) || !strings.Contains(msg, tt.want) {
			t.Errorf("%s: exit %d, %q; want a usage error naming %q", tt.name, code, msg, tt.want)
		}
	}
	if out := must("decision", "list"); strings.Count(out, `"Statement"`) != 1 {
		t.Errorf("a refused decision was recorded: %s", out)
	}
}
