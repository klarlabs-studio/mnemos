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

func TestOriginOf(t *testing.T) {
	at := func(hour int) time.Time { return time.Date(2026, 12, 26, hour, 0, 0, 0, time.UTC) }
	agent, person := WrittenBy{Kind: WriterAgent, ID: "claude-code"}, WrittenBy{Kind: WriterPerson, ID: "usr_1"}
	unknown := DecisionMark{By: WrittenBy{Kind: WriterUnknown}}
	felix := DecidedBy{Kind: WriterPerson, Name: "Felix"}
	version := func(change DecisionChange, by WrittenBy, hour int, state Decision) DecisionVersion {
		return DecisionVersion{Change: change, By: by, At: at(hour), State: state}
	}
	plain, named := Decision{Statement: "a"}, Decision{Statement: "a", DecidedBy: felix}
	done, redone := named, named
	done.OutcomeID, redone.OutcomeID = "oc_1", "oc_2"
	unreadable := DecisionVersion{Change: DecisionRevised, By: person, At: at(4), Unreadable: true}
	tests := []struct {
		name     string
		versions []DecisionVersion
		current  Decision
		want     DecisionOrigin
	}{
		{name: "nothing known", want: DecisionOrigin{Recorded: unknown}},
		{
			name:     "one record with everything",
			versions: []DecisionVersion{version(DecisionRecorded, agent, 1, done)}, current: done,
			want: DecisionOrigin{Recorded: DecisionMark{agent, at(1)}, Stated: &DecisionMark{agent, at(1)}, Outcome: &DecisionMark{agent, at(1)}, Versions: 1},
		},
		{
			name: "each by somebody else, and later text changes neither",
			versions: []DecisionVersion{
				version(DecisionRecorded, agent, 1, plain), version(DecisionRevised, person, 2, named),
				version(DecisionOutcomeAttached, agent, 3, done), version(DecisionRevised, person, 4, Decision{Statement: "b", DecidedBy: felix, OutcomeID: "oc_1"}),
			},
			want: DecisionOrigin{Recorded: DecisionMark{agent, at(1)}, Stated: &DecisionMark{person, at(2)}, Outcome: &DecisionMark{agent, at(3)}, Versions: 4},
		},
		{
			name: "an outcome replaced",
			versions: []DecisionVersion{
				version(DecisionRecorded, agent, 1, done), version(DecisionOutcomeAttached, person, 2, redone),
			},
			want: DecisionOrigin{Recorded: DecisionMark{agent, at(1)}, Stated: &DecisionMark{agent, at(1)}, Outcome: &DecisionMark{person, at(2)}, Versions: 2},
		},
		{
			name: "from before versions were kept: the recorder did not necessarily attach the outcome",
			versions: []DecisionVersion{
				version(DecisionImported, WrittenBy{Kind: WriterUnknown, ID: "usr_1"}, 1, done),
			},
			want: DecisionOrigin{Recorded: DecisionMark{WrittenBy{Kind: WriterUnknown, ID: "usr_1"}, at(1)}, Stated: &unknown, Outcome: &unknown, Versions: 1},
		},
		{
			name: "an outcome changed by a mnemos that keeps no versions",
			versions: []DecisionVersion{
				version(DecisionRecorded, agent, 1, done), {Change: DecisionImported, State: redone},
			},
			want: DecisionOrigin{Recorded: DecisionMark{agent, at(1)}, Stated: &DecisionMark{agent, at(1)}, Outcome: &unknown, Versions: 2},
		},
		{
			name:     "the last version is from a later mnemos",
			versions: []DecisionVersion{version(DecisionRecorded, agent, 1, named), unreadable}, current: done,
			want: DecisionOrigin{Recorded: DecisionMark{agent, at(1)}, Stated: &DecisionMark{agent, at(1)}, Outcome: &unknown, Versions: 2},
		},
		{
			name: "a version in between is from a later mnemos",
			versions: []DecisionVersion{
				version(DecisionRecorded, agent, 1, named), unreadable, version(DecisionRevised, person, 5, done),
			},
			want: DecisionOrigin{Recorded: DecisionMark{agent, at(1)}, Stated: &DecisionMark{agent, at(1)}, Outcome: &unknown, Versions: 3},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := OriginOf(tt.current, tt.versions); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %+v (stated %+v, outcome %+v)\nwant %+v (stated %+v, outcome %+v)", got, got.Stated, got.Outcome, tt.want, tt.want.Stated, tt.want.Outcome)
			}
		})
	}
}

// A later mnemos may keep more than this one can read. That must not stop this
// one from showing the rest, nor make it claim a change nobody made.
func TestReadState_AFormFromALaterMnemos(t *testing.T) {
	v := DecisionVersion{DecisionID: "dc", Version: 1, Change: DecisionRecorded}
	if err := v.ReadState(`{"format":99,"id":"dc","statement":"x"}`); err != nil || !v.Unreadable || v.State.ID != "" {
		t.Fatalf("%+v, %v", v, err)
	}
	if got := WithCurrentDecision([]DecisionVersion{v}, Decision{ID: "dc", Statement: "y"}); len(got) != 1 {
		t.Errorf("%d versions, want the stored one only", len(got))
	}
	if err := (&DecisionVersion{}).ReadState("not json"); err == nil {
		t.Error("a damaged state passed as one from a later mnemos")
	}
}
