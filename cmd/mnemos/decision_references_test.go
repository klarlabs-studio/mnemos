package main

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"go.klarlabs.de/mnemos"
	"go.klarlabs.de/mnemos/client"
	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/govwrite"
	mnemosv1 "go.klarlabs.de/mnemos/proto/gen/mnemos/v1"
)

// referenceSurface is one way to work with references. Each returns the
// references of the decision as "kind=ref origin", or the ids it found.
type referenceSurface struct {
	record  func(refs ...string) (id string, err error)
	link    func(id string, refs ...string) error
	unlink  func(id, ref string) error
	read    func(id string) ([]string, error)
	find    func(ref string) ([]string, error)
	history func(id string) ([]string, error)
}

// A decision is recorded with a reference, linked to more, found by them and
// unlinked again, in the same way on every surface.
func TestDecisionReferences_SameOnEverySurface(t *testing.T) {
	f := newBindingFixture(t)
	ctx := t.Context()
	rest := f.client(t, domain.ScopeClaimsWrite)
	clientRefs := func(d *client.Decision, err error) ([]string, error) {
		if err != nil {
			return nil, err
		}
		var out []string
		for _, r := range d.References {
			if _, err := time.Parse(time.RFC3339, r.At); err != nil || r.By.Kind == "" {
				t.Errorf("a reference without who or when: %+v", r)
			}
			out = append(out, r.Kind+"="+r.Ref+" "+r.Origin)
		}
		return out, nil
	}
	clientIDs := func(ds []client.Decision, err error) ([]string, error) {
		var out []string
		for _, d := range ds {
			out = append(out, d.ID)
		}
		return out, err
	}
	number := 0
	surfaces := map[string]referenceSurface{
		"REST and client": {
			record: func(refs ...string) (string, error) {
				d, err := rest.RecordDecision(ctx, client.RecordDecisionRequest{Statement: "s", RiskLevel: "low", References: refs})
				if err != nil {
					return "", err
				}
				return d.ID, nil
			},
			link:   func(id string, refs ...string) error { _, err := rest.LinkDecision(ctx, id, refs...); return err },
			unlink: func(id, ref string) error { _, err := rest.UnlinkDecision(ctx, id, ref); return err },
			read:   func(id string) ([]string, error) { return clientRefs(rest.GetDecision(ctx, id)) },
			find: func(ref string) ([]string, error) {
				return clientIDs(rest.ListDecisionsByReference(ctx, ref, false, 0))
			},
			history: func(id string) ([]string, error) {
				changes, err := rest.GetDecisionReferenceHistory(ctx, id)
				var out []string
				for _, c := range changes {
					out = append(out, c.Change+" "+c.Kind+"="+c.Ref)
				}
				return out, err
			},
		},
		"MCP": {
			record: func(refs ...string) (string, error) {
				out, err := mcpRunRecordDecision(ctx, "", mcpRecordDecisionInput{Statement: "s", RiskLevel: "low", References: refs})
				return out.ID, err
			},
			link: func(id string, refs ...string) error {
				_, err := mcpChangeReferences(ctx, f.mem, id, func(w *govwrite.Writer) error { return govwrite.LinkByForm(ctx, w, id, refs) })
				return err
			},
			unlink: func(id, ref string) error {
				_, err := mcpChangeReferences(ctx, f.mem, id, func(w *govwrite.Writer) error { return govwrite.UnlinkByForm(ctx, w, id, ref) })
				return err
			},
			read: func(id string) ([]string, error) {
				got, err := mcpGetDecision(ctx, f.mem, mcpGetDecisionInput{ID: id})
				if err != nil {
					return nil, err
				}
				raw, err := json.Marshal(got)
				if err != nil {
					return nil, err
				}
				var d client.Decision
				return clientRefs(&d, json.Unmarshal(raw, &d))
			},
			find: func(ref string) ([]string, error) {
				got, err := mcpRunQueryDecisions(ctx, mcpQueryDecisionsInput{Reference: ref})
				var out []string
				for _, d := range got.Decisions {
					out = append(out, d.ID)
				}
				return out, err
			},
			history: func(id string) ([]string, error) {
				got, err := mcpDecisionHistory(ctx, mcpDecisionHistoryInput{ID: id})
				var out []string
				for _, c := range got.References {
					out = append(out, c.Change+" "+c.Kind+"="+c.Ref)
				}
				return out, err
			},
		},
		"gRPC": {
			record: func(refs ...string) (string, error) {
				number++
				d := &mnemosv1.Decision{Id: fmt.Sprintf("dc-grpc-%d", number), Statement: "s", RiskLevel: "low"}
				for _, r := range refs {
					kind, ref, _ := strings.Cut(r, "=")
					d.References = append(d.References, &mnemosv1.DecisionReference{Kind: kind, Ref: ref})
				}
				_, err := f.grpc.AppendDecisions(f.grpcCtx(t, domain.ScopeClaimsWrite), &mnemosv1.AppendDecisionsRequest{Decisions: []*mnemosv1.Decision{d}})
				return d.Id, err
			},
			link: func(id string, refs ...string) error {
				_, err := f.grpc.LinkDecision(f.grpcCtx(t, domain.ScopeClaimsWrite), &mnemosv1.LinkDecisionRequest{Id: id, References: refs})
				return err
			},
			unlink: func(id, ref string) error {
				_, err := f.grpc.UnlinkDecision(f.grpcCtx(t, domain.ScopeClaimsWrite), &mnemosv1.UnlinkDecisionRequest{Id: id, Reference: ref})
				return err
			},
			read: func(id string) ([]string, error) {
				d, err := f.grpc.GetDecision(f.grpcCtx(t, domain.ScopeClaimsWrite), &mnemosv1.GetDecisionRequest{Id: id})
				var out []string
				for _, r := range d.GetReferences() {
					if r.GetAt() == nil || r.GetBy().GetKind() == "" {
						t.Errorf("a reference without who or when: %v", r)
					}
					out = append(out, r.GetKind()+"="+r.GetRef()+" "+r.GetOrigin())
				}
				return out, err
			},
			find: func(ref string) ([]string, error) {
				got, err := f.grpc.ListDecisions(f.grpcCtx(t, domain.ScopeClaimsWrite), &mnemosv1.ListDecisionsRequest{Reference: ref})
				var out []string
				for _, d := range got.GetDecisions() {
					out = append(out, d.GetId())
				}
				return out, err
			},
			history: func(id string) ([]string, error) {
				got, err := f.grpc.GetDecisionHistory(f.grpcCtx(t, domain.ScopeClaimsWrite), &mnemosv1.GetDecisionHistoryRequest{Id: id})
				var out []string
				for _, c := range got.GetReferences() {
					out = append(out, c.GetChange()+" "+c.GetKind()+"="+c.GetRef())
				}
				return out, err
			},
		},
		"library": {
			record: func(refs ...string) (string, error) {
				d := mnemos.Decision{Statement: "s"}
				for _, r := range refs {
					kind, ref, _ := strings.Cut(r, "=")
					d.References = append(d.References, mnemos.DecisionReference{Kind: kind, Ref: ref})
				}
				return f.mem.RecordDecision(ctx, d)
			},
			link:   func(id string, refs ...string) error { return f.mem.LinkDecision(ctx, id, refs...) },
			unlink: func(id, ref string) error { return f.mem.UnlinkDecision(ctx, id, ref) },
			read: func(id string) ([]string, error) {
				d, err := f.mem.GetDecision(ctx, id)
				var out []string
				for _, r := range d.References {
					if r.At.IsZero() || r.By.Kind == "" {
						t.Errorf("a reference without who or when: %+v", r)
					}
					out = append(out, r.Kind+"="+r.Ref+" "+r.Origin)
				}
				return out, err
			},
			find: func(ref string) ([]string, error) {
				ds, err := f.mem.ListDecisionsByReference(ctx, ref, false, 0)
				var out []string
				for _, d := range ds {
					out = append(out, d.ID)
				}
				return out, err
			},
			history: func(id string) ([]string, error) {
				changes, err := f.mem.DecisionReferenceHistory(ctx, id)
				var out []string
				for _, c := range changes {
					out = append(out, c.Change+" "+c.Kind+"="+c.Ref)
				}
				return out, err
			},
		},
	}
	issue := 0
	for name, s := range surfaces {
		t.Run(name, func(t *testing.T) {
			issue++
			task := fmt.Sprintf("task=o/r#%d", issue)
			same := func(what string, got []string, err error, want ...string) {
				t.Helper()
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("%s: %q, %v; want %q", what, got, err, want)
				}
			}
			before, err := f.conn.Decisions.ListAll(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.record("task=#1"); err == nil || !strings.Contains(err.Error(), "owner/repo#number") {
				t.Errorf("recorded with a short form: %v", err)
			}
			if after, err := f.conn.Decisions.ListAll(ctx); err != nil || len(after) != len(before) {
				t.Errorf("a refused decision was recorded anyway: %d, then %d, %v", len(before), len(after), err)
			}

			if _, err := s.record("o/r#1"); err == nil {
				t.Error("recorded a reference without a kind")
			}
			id, err := s.record(task)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.link(id, "adr=o/r:docs/adr/1.md", task); err != nil {
				t.Fatal(err)
			}
			got, err := s.read(id)
			same("read", got, err, task+" given", "adr=o/r:docs/adr/1.md given")
			for _, ref := range []string{task, "O/R" + task[len("task=o/r"):]} {
				got, err = s.find(ref)
				same("find "+ref, got, err, id)
			}
			got, err = s.find("o/other#1")
			same("find nothing", got, err)
			if _, err := s.find("#1"); err == nil {
				t.Error("searched for a short form")
			}

			if err := s.link(id, "commit=o/r@abc", "task=o/r#99"); err == nil {
				t.Error("linked a short commit id")
			}
			if err := s.link("dc-none", task); err == nil || !strings.Contains(strings.ToLower(err.Error()), "dec") {
				t.Errorf("linked a decision that is not there: %v", err)
			}
			if err := s.unlink(id, "task=o/r#99"); err == nil {
				t.Error("unlinked what was not there; the refused call linked half")
			}
			if err := s.unlink(id, task); err != nil {
				t.Fatal(err)
			}
			got, err = s.read(id)
			same("after unlinking", got, err, "adr=o/r:docs/adr/1.md given")
			got, err = s.history(id)
			same("history", got, err, "given "+task, "given adr=o/r:docs/adr/1.md", "removed "+task)
		})
	}

	// Without write permission nothing can be linked or unlinked.
	reader := f.client(t)
	if _, err := reader.LinkDecision(ctx, "dc-grpc-3", "task=o/r#5"); err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("a reader linked on REST: %v", err)
	}
	if _, err := reader.UnlinkDecision(ctx, "dc-grpc-3", "adr=o/r:docs/adr/1.md"); err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("a reader unlinked on REST: %v", err)
	}
	if _, err := f.grpc.LinkDecision(f.grpcCtx(t), &mnemosv1.LinkDecisionRequest{Id: "dc-grpc-3", References: []string{"task=o/r#5"}}); status.Code(err) != codes.PermissionDenied {
		t.Errorf("a reader linked on gRPC: %v", err)
	}
	if _, err := f.grpc.UnlinkDecision(f.grpcCtx(t), &mnemosv1.UnlinkDecisionRequest{Id: "dc-grpc-3", Reference: "adr=o/r:docs/adr/1.md"}); status.Code(err) != codes.PermissionDenied {
		t.Errorf("a reader unlinked on gRPC: %v", err)
	}

	grpc := surfaces["gRPC"]
	for what, tt := range map[string]struct {
		err  error
		want codes.Code
	}{
		"a wrong form":        {grpc.link("dc-grpc-3", "task=1"), codes.InvalidArgument},
		"nothing to link":     {grpc.link("dc-grpc-3"), codes.InvalidArgument},
		"a missing decision":  {grpc.unlink("dc-none", "task=o/r#1"), codes.NotFound},
		"a missing reference": {grpc.unlink("dc-grpc-3", "task=o/r#77"), codes.NotFound},
	} {
		if status.Code(tt.err) != tt.want {
			t.Errorf("gRPC, %s: %v, want %v", what, tt.err, tt.want)
		}
	}
}

// A reference is no evidence: the beliefs behind a decision keep their trust.
func TestDecisionReferences_ChangeNoTrust(t *testing.T) {
	f := newBindingFixture(t)
	ctx := t.Context()
	f.seedBelief(t, "cl-1", "sqlite is enough")
	trust := func() []domain.Claim {
		t.Helper()
		claims, err := f.conn.Claims.ListAll(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return claims
	}
	id, err := f.mem.RecordDecision(ctx, mnemos.Decision{Statement: "use sqlite", Beliefs: []string{"cl-1"}})
	if err != nil {
		t.Fatal(err)
	}
	before := trust()
	if err := f.mem.LinkDecision(ctx, id, "task=o/r#1", "pull_request=o/r#2"); err != nil {
		t.Fatal(err)
	}
	if after := trust(); len(before) == 0 || !reflect.DeepEqual(before, after) {
		t.Errorf("a reference changed the beliefs:\n%+v\n%+v", before, after)
	}
}

func TestDecisionReferences_Commands(t *testing.T) {
	run := commandRunner(t)
	ok := func(args ...string) string {
		t.Helper()
		out, msg, code := run(args...)
		if code != 0 {
			t.Fatalf("mnemos %v: exit %d, %s", args, code, msg)
		}
		return out
	}
	ok("decision", "record", "--id", "dc-1", "--statement", "s", "--ref", "task=o/r#1", "--ref", "pull_request=O/R#2")
	ok("decision", "record", "--id", "dc-2", "--statement", "s")
	if out := ok("decision", "link", "dc-2", "adr=o/r:docs/x.md"); !strings.Contains(out, "docs/x.md") {
		t.Errorf("link shows %s", out)
	}
	for ref, want := range map[string]string{"o/r#2": "dc-1", "adr=o/r:docs/x.md": "dc-2", "o/r#9": ""} {
		out := ok("decision", "list", "--ref", ref)
		for _, id := range []string{"dc-1", "dc-2"} {
			if strings.Contains(out, id) != (id == want) {
				t.Errorf("list --ref %s: %s", ref, out)
			}
		}
	}
	if out := ok("decision", "unlink", "dc-1", "task=o/r#1"); strings.Contains(out, "o/r#1") {
		t.Errorf("still linked: %s", out)
	}
	if out := ok("decision", "history", "dc-1"); !strings.Contains(out, `"removed"`) {
		t.Errorf("the history lost the link: %s", out)
	}
	for _, args := range [][]string{
		{"record", "--statement", "s", "--ref", "#1"}, {"record", "--statement", "s", "--ref"},
		{"list", "--ref", "#1"}, {"list", "--ref"}, {"list", "--suggested"},
		{"link", "dc-1"}, {"link", "dc-1", "task=1"}, {"link", "dc-none", "task=o/r#1"},
		{"unlink", "dc-1"}, {"unlink", "dc-1", "task=o/r#1"},
	} {
		if out, msg, code := run(append([]string{"decision"}, args...)...); code != int(ExitUsage) {
			t.Errorf("mnemos decision %v: exit %d, %s %s; want a usage error", args, code, out, msg)
		}
	}
	if out := ok("decision", "list"); strings.Count(out, `"Statement"`) != 2 {
		t.Errorf("a refused command recorded something: %s", out)
	}
}
