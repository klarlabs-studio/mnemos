package domain

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func fullDecision() Decision {
	at := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)
	return Decision{
		ID: "dc-1", Statement: "ship on friday", Plan: "p", Reasoning: "r", RiskLevel: RiskLevelHigh,
		Beliefs: []string{"cl-a", "cl-b"}, Alternatives: []string{"wait", "skip"}, OutcomeID: "oc-1",
		RefutedBeliefs: []string{"cl-b"}, FailedOutcomeID: "oc-1",
		Scope:     Scope{Service: "checkout", Env: "production", Team: "payments"},
		DecidedBy: DecidedBy{Kind: WriterPerson, Name: "Felix"},
		ChosenAt:  at, CreatedBy: "usr-1", CreatedAt: at.Add(time.Minute),
	}
}

func TestDecision_RecordedAgain(t *testing.T) {
	first := fullDecision()
	later := first.CreatedAt.Add(time.Hour)

	t.Run("empty fields keep outcome and scope", func(t *testing.T) {
		got := first.RecordedAgain(Decision{ID: "dc-1", Statement: "ship on monday", RiskLevel: RiskLevelLow, ChosenAt: later, CreatedBy: "usr-2", CreatedAt: later})
		want := first
		want.Statement, want.RiskLevel, want.Plan, want.Reasoning, want.Alternatives = "ship on monday", RiskLevelLow, "", "", nil
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got  %+v\nwant %+v", got, want)
		}
	})
	t.Run("given fields replace them", func(t *testing.T) {
		scope := Scope{Service: "search"}
		got := first.RecordedAgain(Decision{ID: "dc-1", Statement: "s", RiskLevel: RiskLevelLow, OutcomeID: "oc-2", Scope: scope, DecidedBy: DecidedBy{Kind: WriterAgent, Name: "codex"}, Beliefs: []string{"cl-c", "cl-a"}})
		if got.OutcomeID != "oc-2" || got.Scope != scope {
			t.Errorf("outcome %q, scope %+v", got.OutcomeID, got.Scope)
		}
		if got.DecidedBy.String() != "agent:codex" {
			t.Errorf("decided by %v", got.DecidedBy)
		}
		if want := []string{"cl-a", "cl-b", "cl-c"}; !reflect.DeepEqual(got.Beliefs, want) {
			t.Errorf("beliefs %v, want %v", got.Beliefs, want)
		}
	})
	t.Run("the same again says the same", func(t *testing.T) {
		again := first
		again.Beliefs = []string{"cl-b", "cl-a"}
		again.CreatedBy, again.CreatedAt, again.ChosenAt = "usr-2", later, later
		if got := first.RecordedAgain(again); !got.SameContent(first) {
			t.Errorf("counted as a change: %+v", got)
		}
	})
}

// Every field a person can change has to count as a change. The loop finds a
// field that is added to Decision and forgotten here.
func TestDecision_SameContentSeesEveryField(t *testing.T) {
	// Kept from the first record, so they never differ between versions.
	kept := map[string]bool{"ChosenAt": true, "CreatedBy": true, "CreatedAt": true}
	typ := reflect.TypeFor[Decision]()
	for i := range typ.NumField() {
		name := typ.Field(i).Name
		changed := fullDecision()
		reflect.ValueOf(&changed).Elem().Field(i).SetZero()
		if same := fullDecision().SameContent(changed); same != kept[name] {
			t.Errorf("%s emptied: SameContent = %v, want %v", name, same, kept[name])
		}
	}
}

func TestDecisionState_KeepsEveryField(t *testing.T) {
	want := fullDecision()
	for i := range reflect.TypeFor[Decision]().NumField() {
		if reflect.ValueOf(want).Field(i).IsZero() {
			t.Fatalf("the test's decision leaves %s empty", reflect.TypeFor[Decision]().Field(i).Name)
		}
	}
	raw, err := EncodeDecisionState(want)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeDecisionState(raw)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v, %v\nwant %+v", got, err, want)
	}
	if _, err := DecodeDecisionState(strings.Replace(raw, `"format":1`, `"format":2`, 1)); err == nil {
		t.Error("a later format was read as this one")
	}
}

func TestParseDecidedBy(t *testing.T) {
	for raw, want := range map[string]DecidedBy{
		"":                     {},
		"person:Felix":         {Kind: WriterPerson, Name: "Felix"},
		" agent : codex ":      {Kind: WriterAgent, Name: "codex"},
		"person:Ann: the lead": {Kind: WriterPerson, Name: "Ann: the lead"},
	} {
		if got, err := ParseDecidedBy(raw); err != nil || got != want {
			t.Errorf("%q: got %+v, %v", raw, got, err)
		}
	}
	for _, raw := range []string{"Felix", "person:", "person", ":Felix", "unknown:x", "configured_user:usr_1", "person:a\nb", "person:a\u0085b", "person:a\u2028b", "person:a\u202eb", "person:a\u200bb", "person:" + strings.Repeat("x", 201)} {
		if got, err := ParseDecidedBy(raw); err == nil {
			t.Errorf("%q was read as %+v", raw, got)
		}
	}
	if got := (DecidedBy{}).String(); got != "unknown" {
		t.Errorf("nobody is shown as %q", got)
	}
}

// The recorder is never taken for the one who decided (ADR 0052, section 3).
func TestDecision_DecidedByIsNeverFilledIn(t *testing.T) {
	d := Decision{ID: "dc-1", Statement: "s", RiskLevel: RiskLevelLow, CreatedBy: "usr-1", ChosenAt: time.Now()}
	versions := DecisionVersionsFor(nil, nil, d, DecisionRecorded, WrittenBy{Kind: WriterPerson, ID: "usr-1"}, time.Now())
	if len(versions) != 1 || !versions[0].State.DecidedBy.IsZero() {
		t.Errorf("got %+v", versions)
	}
}
