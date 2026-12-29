package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"go.klarlabs.de/mnemos/client"
	"go.klarlabs.de/mnemos/internal/decisionread"
	"go.klarlabs.de/mnemos/internal/domain"
	mnemosv1 "go.klarlabs.de/mnemos/proto/gen/mnemos/v1"
)

// readDecision is what each surface says about one decision, in one form.
type readDecision struct {
	DecidedBy, StatedBy, RecordedBy, RecordedAt, OutcomeBy, OutcomeAt, Service string
	Versions                                                                   int
}

func writerText(kind, id, session, forUser string) string {
	return strings.Join([]string{kind, id, session, forUser}, "|")
}

// One decision goes through its life: an agent records it, a person names who
// decided and where it applies, another agent attaches the outcome. Every
// surface tells the same story, and none hides what it does not know.
func TestDecisionHistory_SameOnEverySurface(t *testing.T) {
	f := newBindingFixture(t)
	ctx := t.Context()
	agent := domain.WrittenBy{Kind: domain.WriterAgent, ID: "claude-code", Session: "s-1", ForUser: "usr_1"}
	person := domain.WrittenBy{Kind: domain.WriterPerson, ID: "usr_1"}
	second := domain.WrittenBy{Kind: domain.WriterAgent, ID: "agt_2"}
	before := time.Now().UTC().Add(-time.Second)
	d := domain.Decision{ID: "dc-1", Statement: "use sqlite", RiskLevel: domain.RiskLevelLow, ChosenAt: before}
	if err := f.conn.Decisions.Append(ctx, d, agent); err != nil {
		t.Fatal(err)
	}
	d.DecidedBy, d.Scope = domain.DecidedBy{Kind: domain.WriterPerson, Name: "Felix"}, domain.Scope{Service: "api", Env: "prod", Team: "core"}
	if err := f.conn.Decisions.Append(ctx, d, person); err != nil {
		t.Fatal(err)
	}
	if err := f.conn.Decisions.AttachOutcome(ctx, d.ID, "oc-1", second); err != nil {
		t.Fatal(err)
	}
	if err := f.conn.Decisions.Append(ctx, domain.Decision{ID: "dc-plain", Statement: "nobody said", RiskLevel: domain.RiskLevelLow, ChosenAt: before}, domain.WrittenBy{}); err != nil {
		t.Fatal(err)
	}
	stored, err := f.conn.Decisions.ListVersions(ctx, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	at := func(i int) string { return stored[i].At.Format(time.RFC3339) }
	// dc-plain was recorded later, at times in the next second: its time is its own.
	plain, err := f.conn.Decisions.ListVersions(ctx, "dc-plain")
	if err != nil || len(plain) != 1 {
		t.Fatalf("dc-plain has %d versions, want 1: %v", len(plain), err)
	}
	want := map[string]readDecision{
		"dc-1": {
			DecidedBy: "person:Felix", StatedBy: writerText("person", "usr_1", "", ""),
			RecordedBy: writerText("agent", "claude-code", "s-1", "usr_1"), RecordedAt: at(0),
			OutcomeBy: writerText("agent", "agt_2", "", ""), OutcomeAt: at(2), Service: "api", Versions: 3,
		},
		"dc-plain": {DecidedBy: "unknown", RecordedBy: "unknown|||", RecordedAt: plain[0].At.Format(time.RFC3339), Versions: 1},
	}
	wantHistory := []string{
		"1 recorded " + at(0) + " agent|claude-code|s-1|usr_1: use sqlite, unknown,  ",
		"2 revised " + at(1) + " person|usr_1||: use sqlite, person:Felix, api ",
		"3 outcome_attached " + at(2) + " agent|agt_2||: use sqlite, person:Felix, api oc-1",
	}
	line := func(version int, change, when, by string, s *client.DecisionState) string {
		raw, err := json.Marshal(version)
		if err != nil || s == nil {
			t.Fatalf("version %d without a state: %v", version, err)
		}
		return string(raw) + " " + change + " " + when + " " + by + ": " + s.Statement + ", " + s.DecidedBy + ", " + s.Service + " " + s.OutcomeID
	}

	rest := f.client(t)
	fromClient := func(d client.Decision) readDecision {
		by := func(w *client.DecisionWriter) string {
			if w == nil {
				return ""
			}
			return writerText(w.Kind, w.ID, w.Session, w.ForUser)
		}
		return readDecision{d.DecidedBy, by(d.StatedBy), by(d.RecordedBy), d.RecordedAt, by(d.OutcomeBy), d.OutcomeAt, d.Service, d.Versions}
	}
	fromProto := func(d *mnemosv1.Decision) readDecision {
		by := func(w *mnemosv1.DecisionWriter) string {
			if w == nil {
				return ""
			}
			return writerText(w.GetKind(), w.GetId(), w.GetSession(), w.GetForUser())
		}
		out := readDecision{DecidedBy: d.GetDecidedBy(), StatedBy: by(d.GetDecidedByStatedBy()), RecordedBy: by(d.GetRecordedBy()),
			OutcomeBy: by(d.GetOutcomeBy()), Service: d.GetContext().GetService(), Versions: int(d.GetVersions())}
		if d.GetRecordedAt() != nil {
			out.RecordedAt = d.GetRecordedAt().AsTime().Format(time.RFC3339)
		}
		if d.GetOutcomeAt() != nil {
			out.OutcomeAt = d.GetOutcomeAt().AsTime().Format(time.RFC3339)
		}
		return out
	}
	// asJSON reads an answer the way another program does.
	asJSON := func(in, out any) {
		t.Helper()
		raw, err := json.Marshal(in)
		if err == nil {
			err = json.Unmarshal(raw, out)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	reads := map[string]func(id string) (readDecision, error){
		"REST": func(id string) (readDecision, error) {
			d, err := rest.GetDecision(ctx, id)
			return fromClient(*d), err
		},
		"REST list": func(id string) (readDecision, error) {
			ds, err := rest.ListDecisions(ctx, 0)
			for _, d := range ds {
				if d.ID == id {
					return fromClient(d), err
				}
			}
			return readDecision{}, err
		},
		"MCP get_decision": func(id string) (readDecision, error) {
			out, err := mcpGetDecision(ctx, f.mem, mcpGetDecisionInput{ID: id})
			var d client.Decision
			asJSON(out, &d)
			return fromClient(d), err
		},
		"MCP query_decisions, decision show": func(id string) (readDecision, error) {
			out, err := mcpRunQueryDecisions(ctx, mcpQueryDecisionsInput{})
			var ds []struct {
				ID, DecidedBy, RecordedAt, OutcomeAt string
				StatedBy, RecordedBy, OutcomeBy      *decisionread.Writer
				Scope                                struct{ Service string }
				Versions                             int
			}
			asJSON(out.Decisions, &ds)
			for _, d := range ds {
				if d.ID == id {
					short := func(at string) string {
						parsed, _ := time.Parse(time.RFC3339Nano, at)
						if parsed.IsZero() {
							return ""
						}
						return parsed.Format(time.RFC3339)
					}
					by := func(w *decisionread.Writer) string {
						if w == nil {
							return ""
						}
						return writerText(w.Kind, w.ID, w.Session, w.ForUser)
					}
					return readDecision{d.DecidedBy, by(d.StatedBy), by(d.RecordedBy), short(d.RecordedAt), by(d.OutcomeBy), short(d.OutcomeAt), d.Scope.Service, d.Versions}, err
				}
			}
			return readDecision{}, err
		},
		"gRPC": func(id string) (readDecision, error) {
			d, err := f.grpc.GetDecision(f.grpcCtx(t), &mnemosv1.GetDecisionRequest{Id: id})
			return fromProto(d), err
		},
		"gRPC list": func(id string) (readDecision, error) {
			out, err := f.grpc.ListDecisions(f.grpcCtx(t), &mnemosv1.ListDecisionsRequest{})
			for _, d := range out.GetDecisions() {
				if d.GetId() == id {
					return fromProto(d), err
				}
			}
			return readDecision{}, err
		},
	}
	for name, read := range reads {
		for id, want := range want {
			if got, err := read(id); err != nil || got != want {
				t.Errorf("%s, %s: %v\n got %+v\nwant %+v", name, id, err, got, want)
			}
		}
	}

	clientLines := func(versions []client.DecisionVersion) []string {
		var out []string
		for _, v := range versions {
			out = append(out, line(v.Version, v.Change, v.At, writerText(v.By.Kind, v.By.ID, v.By.Session, v.By.ForUser), v.State))
		}
		return out
	}
	histories := map[string]func(id string) ([]string, error){
		"REST": func(id string) ([]string, error) {
			versions, err := rest.GetDecisionHistory(ctx, id)
			return clientLines(versions), err
		},
		"MCP": func(id string) ([]string, error) {
			out, err := mcpDecisionHistory(ctx, mcpDecisionHistoryInput{ID: id})
			var versions []client.DecisionVersion
			asJSON(out.Versions, &versions)
			return clientLines(versions), err
		},
		"gRPC": func(id string) ([]string, error) {
			resp, err := f.grpc.GetDecisionHistory(f.grpcCtx(t), &mnemosv1.GetDecisionHistoryRequest{Id: id})
			var out []string
			for _, v := range resp.GetVersions() {
				by, s := v.GetBy(), v.GetState()
				out = append(out, line(int(v.GetVersion()), v.GetChange(), v.GetAt().AsTime().Format(time.RFC3339),
					writerText(by.GetKind(), by.GetId(), by.GetSession(), by.GetForUser()),
					&client.DecisionState{Statement: s.GetStatement(), DecidedBy: s.GetDecidedBy(), Service: s.GetContext().GetService(), OutcomeID: s.GetOutcomeId()}))
			}
			return out, err
		},
		"library": func(id string) ([]string, error) {
			versions, err := f.mem.DecisionHistory(ctx, id)
			var out []string
			for _, v := range versions {
				out = append(out, line(v.Version, v.Change, v.At.Format(time.RFC3339), writerText(v.By.Kind, v.By.ID, v.By.Session, v.By.ForUser),
					&client.DecisionState{Statement: v.State.Statement, DecidedBy: v.State.DecidedBy, Service: v.State.Service, OutcomeID: v.State.OutcomeID}))
			}
			return out, err
		},
	}
	for name, history := range histories {
		if got, err := history("dc-1"); err != nil || !reflect.DeepEqual(got, wantHistory) {
			t.Errorf("history on %s: %v\n got %q\nwant %q", name, err, got, wantHistory)
		}
	}

	// An id nobody recorded is not an empty history.
	if versions, err := rest.GetDecisionHistory(ctx, "dc-none"); versions != nil || err != nil {
		t.Errorf("client, missing: %v, %v", versions, err)
	}
	if _, err := mcpDecisionHistory(ctx, mcpDecisionHistoryInput{ID: "dc-none"}); err == nil || !strings.Contains(err.Error(), "no decision with id dc-none") {
		t.Errorf("MCP, missing: %v", err)
	}
	if _, err := f.grpc.GetDecisionHistory(f.grpcCtx(t), &mnemosv1.GetDecisionHistoryRequest{Id: "dc-none"}); status.Code(err) != codes.NotFound {
		t.Errorf("gRPC, missing: %v", err)
	}
	if _, err := f.mem.DecisionHistory(ctx, "dc-none"); !errors.Is(err, domain.ErrDecisionNotFound) {
		t.Errorf("library, missing: %v", err)
	}
	resp, err := http.Get(f.rest.URL + "/v1/decisions/dc-1/history") //nolint:gosec,noctx // the test's own server
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("history without a token: status %d, want 401", resp.StatusCode)
	}
}

// Who decided is what the recorder states: kept as stated, refused when it is
// unclear, and never filled in from who recorded it.
func TestDecidedBy_IsStatedNotGuessed(t *testing.T) {
	f := newBindingFixture(t)
	c := f.client(t, domain.ScopeClaimsWrite)
	grpcCtx := f.grpcCtx(t, domain.ScopeClaimsWrite)
	record := map[string]func(by string) (string, error){
		"REST": func(by string) (string, error) {
			d, err := c.RecordDecision(t.Context(), client.RecordDecisionRequest{Statement: "s", RiskLevel: "low", DecidedBy: by, Service: "api"})
			if err != nil {
				return "", err
			}
			return d.ID, nil
		},
		"MCP": func(by string) (string, error) {
			out, err := mcpRunRecordDecision(t.Context(), "usr_1", mcpRecordDecisionInput{Statement: "s", RiskLevel: "low", DecidedBy: by, Service: "api"})
			return out.ID, err
		},
		"gRPC": func(by string) (string, error) {
			id := "dc-grpc-" + strings.ReplaceAll(by, ":", "-")
			_, err := f.grpc.AppendDecisions(grpcCtx, &mnemosv1.AppendDecisionsRequest{Decisions: []*mnemosv1.Decision{{
				Id: id, Statement: "s", RiskLevel: "low", DecidedBy: by, Context: &mnemosv1.Context{Service: "api"},
			}}})
			return id, err
		},
	}
	for name, record := range record {
		for given, want := range map[string]string{"": "unknown", "unknown": "unknown", "person:Felix": "person:Felix", "agent:codex": "agent:codex"} {
			id, err := record(given)
			if err != nil {
				t.Fatalf("%s, %q: %v", name, given, err)
			}
			got, err := c.GetDecision(t.Context(), id)
			if err != nil || got.DecidedBy != want || got.Service != "api" || got.RecordedBy == nil {
				t.Errorf("%s, %q: %+v, %v", name, given, got, err)
			}
		}
		for _, unclear := range []string{"Felix", "team:core", "person:", "person:a\nb"} {
			if _, err := record(unclear); err == nil || !strings.Contains(err.Error(), "decided by") {
				t.Errorf("%s accepted %q or did not say why not: %v", name, unclear, err)
			}
		}
	}
}

func TestDecisionCommands_WhoAndHistory(t *testing.T) {
	run := commandRunner(t)
	for _, args := range [][]string{
		{"--id", "dc-1", "--statement", "use sqlite", "--service", "apy", "--env", "prod"},
		{"--id", "dc-1", "--statement", "use sqlite", "--decided-by", "person:Felix", "--service", "api", "--env", "prod", "--team", "core"},
	} {
		if _, msg, code := run(append([]string{"decision", "record", "--risk", "low"}, args...)...); code != 0 {
			t.Fatalf("%v: %s", args, msg)
		}
	}
	out, msg, code := run("decision", "history", "dc-1")
	var history decisionHistoryDTO
	if err := json.Unmarshal([]byte(out), &history); code != 0 || err != nil || len(history.Versions) != 2 {
		t.Fatalf("history: exit %d, %v: %s%s", code, err, out, msg)
	}
	first, last := history.Versions[0], history.Versions[1]
	if first.State.Service != "apy" || first.State.DecidedBy != "unknown" || first.By.Kind != "agent" || first.By.ID != "claude-code" {
		t.Errorf("the state before the correction: %+v by %+v", first.State, first.By)
	}
	if last.State.Service != "api" || last.State.Team != "core" || last.State.DecidedBy != "person:Felix" || last.At == "" {
		t.Errorf("the state after it: %+v", last)
	}
	out, msg, code = run("decision", "show", "dc-1")
	for _, part := range []string{`"DecidedBy": "person:Felix"`, `"Versions": 2`, `"ID": "claude-code"`} {
		if code != 0 || !strings.Contains(out, part) {
			t.Errorf("show lacks %s: exit %d: %s%s", part, code, out, msg)
		}
	}
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"decision", "history", "dc-none"}, "there is no decision dc-none"},
		{[]string{"decision", "history"}, "usage"},
		{[]string{"decision", "record", "--statement", "s", "--decided-by", "Felix"}, "person:<name> or agent:<name>"},
	} {
		if _, msg, code := run(tt.args...); code != int(ExitUsage) || !strings.Contains(msg, tt.want) {
			t.Errorf("%v: exit %d, %q; want a usage error with %q", tt.args, code, msg, tt.want)
		}
	}
}

// Nothing is deleted without a clear yes. Afterwards the decision is gone, and
// one line says that somebody deleted something, but not what.
func TestDecisionCommands_Delete(t *testing.T) {
	run := commandRunner(t)
	must := func(args ...string) string {
		t.Helper()
		out, msg, code := run(args...)
		if code != 0 {
			t.Fatalf("mnemos %v: exit %d: %s%s", args, code, out, msg)
		}
		return out
	}
	must("decision", "record", "--id", "dc-1", "--statement", "the password is hunter2", "--risk", "low", "--outcome", "oc-1")
	if _, msg, code := run("decision", "delete", "dc-1"); code != int(ExitUsage) || !strings.Contains(msg, "--yes") {
		t.Errorf("without a yes: exit %d, %q", code, msg)
	}
	must("decision", "show", "dc-1")

	out := must("decision", "delete", "dc-1", "--yes")
	for _, part := range []string{`"deleted": true`, `"outcome_id": "oc-1"`, "change a password", "no longer holds"} {
		if !strings.Contains(out, part) {
			t.Errorf("the answer lacks %s: %s", part, out)
		}
	}
	if strings.Contains(out, "hunter2") {
		t.Errorf("the answer repeats the text: %s", out)
	}
	if list := must("decision", "list"); strings.TrimSpace(list) != "[]" {
		t.Errorf("still listed: %s", list)
	}
	deletions := must("decision", "history", "--deletions")
	if !strings.Contains(deletions, `"kind": "agent"`) || !strings.Contains(deletions, `"id": "claude-code"`) || strings.Contains(deletions, "dc-1") {
		t.Errorf("deletions: %s", deletions)
	}
	if _, msg, code := run("decision", "delete", "dc-1", "--yes"); code != int(ExitUsage) || !strings.Contains(msg, "there is no decision dc-1") {
		t.Errorf("a second time: exit %d, %q", code, msg)
	}
}
