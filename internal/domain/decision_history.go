package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// ErrDecisionNotFound is returned for an id no decision has.
var ErrDecisionNotFound = errors.New("not found")

// WriterKind says what mnemos knows about who wrote something (ADR 0052). It
// is a record and not a proof.
type WriterKind string

const (
	// WriterPerson is a token issued to a user, on REST or gRPC.
	WriterPerson WriterKind = "person"
	// WriterAgent is an agent's token, a call through MCP, or the CLI run by a
	// recognised agent.
	WriterAgent WriterKind = "agent"
	// WriterConfiguredUser is a user id from the settings: every agent started
	// from that shell has it too, so it does not show who was typing.
	WriterConfiguredUser WriterKind = "configured_user"
	// WriterUnknown is everything else.
	WriterUnknown WriterKind = "unknown"
)

// WrittenBy names who made a change, as far as mnemos can see. A caller cannot
// state it.
type WrittenBy struct {
	Kind WriterKind
	// ID is the user's or agent's id, empty when unknown.
	ID string
	// Session is the agent's session, where it is known.
	Session string
	// ForUser is the registered user whose token or setting an agent used.
	ForUser string
}

// OrUnknown returns by with an empty kind written out as unknown.
func (by WrittenBy) OrUnknown() WrittenBy {
	if by.Kind == "" {
		by.Kind = WriterUnknown
	}
	return by
}

// BreaksLine reports whether r can move or hide text next to it when a name is
// shown: control characters, line and paragraph separators, and format
// characters such as those that turn the writing direction around.
func BreaksLine(r rune) bool {
	return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
}

// DecidedBy names who made a decision, as stated. The zero value is unknown.
type DecidedBy struct {
	Kind WriterKind // person or agent, empty when unknown
	Name string
}

// IsZero reports whether nobody was named.
func (by DecidedBy) IsZero() bool { return by == DecidedBy{} }

// String returns the form ParseDecidedBy reads, or "unknown".
func (by DecidedBy) String() string {
	if by.IsZero() {
		return string(WriterUnknown)
	}
	return string(by.Kind) + ":" + by.Name
}

// maxDecidedByName is what every store can hold.
const maxDecidedByName = 200

// ParseDecidedBy reads "person:<name>" or "agent:<name>". Empty is unknown, and
// so is "unknown", the form reads return.
func ParseDecidedBy(raw string) (DecidedBy, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == string(WriterUnknown) {
		return DecidedBy{}, nil
	}
	kind, name, _ := strings.Cut(raw, ":")
	by := DecidedBy{Kind: WriterKind(strings.TrimSpace(kind)), Name: strings.TrimSpace(name)}
	if err := by.Validate(); err != nil {
		return DecidedBy{}, err
	}
	return by, nil
}

// Validate accepts a named person or agent, or nobody.
func (by DecidedBy) Validate() error {
	if by.IsZero() {
		return nil
	}
	if (by.Kind != WriterPerson && by.Kind != WriterAgent) || by.Name == "" {
		return errors.New("decided by must be person:<name> or agent:<name>")
	}
	if utf8.RuneCountInString(by.Name) > maxDecidedByName || strings.ContainsFunc(by.Name, BreaksLine) {
		return fmt.Errorf("the name in decided by must be one line of at most %d visible characters", maxDecidedByName)
	}
	return nil
}

// DecisionChange is what a version of a decision came from.
type DecisionChange string

const (
	// DecisionRecorded is the first record.
	DecisionRecorded DecisionChange = "recorded"
	// DecisionRevised is the decision recorded again with other content.
	DecisionRevised DecisionChange = "revised"
	// DecisionOutcomeAttached is an outcome attached or replaced.
	DecisionOutcomeAttached DecisionChange = "outcome_attached"
	// DecisionImported is a state that no version accounts for: the decision
	// is from before mnemos kept versions, or a mnemos that keeps none changed
	// it. It is saved when the decision next changes.
	DecisionImported DecisionChange = "imported"
)

// DecisionVersion is a decision as it was after one change.
type DecisionVersion struct {
	DecisionID string
	Version    int // 1, 2, 3 …
	Change     DecisionChange
	State      Decision
	By         WrittenBy
	// At is the writing process's clock, UTC.
	At time.Time
	// Unreadable is true when a later mnemos wrote the state in a form this one
	// does not know. State is then empty; who, when and what kind of change are
	// still known.
	Unreadable bool
}

// ReadState fills in the state from its stored form.
func (v *DecisionVersion) ReadState(raw string) error {
	state, err := DecodeDecisionState(raw)
	if errors.Is(err, errDecisionFormat) {
		v.Unreadable = true
		return nil
	}
	v.State = state
	return err
}

// DecisionDeletion says that a decision was deleted, by whom and when. It does
// not say which: neither id nor text is kept (ADR 0052, section 9).
type DecisionDeletion struct {
	By WrittenBy
	At time.Time
}

// DeletedText says where a store can still hold the text of a decision it has
// deleted.
type DeletedText string

const (
	// DeletedTextGone means the store overwrote it.
	DeletedTextGone DeletedText = ""
	// DeletedTextInLog means that another program was reading the database, so
	// its write-ahead log could not be emptied yet.
	DeletedTextInLog DeletedText = "write_ahead_log"
	// DeletedTextUntilCleanup means the database frees the space itself, later.
	DeletedTextUntilCleanup DeletedText = "until_database_cleanup"
)

// DecisionMark is who did something to a decision, and when. A zero At is
// unknown.
type DecisionMark struct {
	By WrittenBy
	At time.Time
}

// DecisionOrigin is what a decision's versions say about how its current state
// came about.
type DecisionOrigin struct {
	// Recorded is the first record.
	Recorded DecisionMark
	// Stated is who named the one who decided, nil when nobody is named.
	Stated *DecisionMark
	// Outcome is who attached the current outcome, nil without one.
	Outcome *DecisionMark
	// Versions counts the states the decision has had, the current one included.
	Versions int
}

// OriginOf reads the origin of current from its versions, oldest first.
//
// An imported version says that a state was found, not who made it. What it
// brings in has an unknown author, even when the decision's recorder is known.
// So has what changed around a version that cannot be read here.
func OriginOf(current Decision, versions []DecisionVersion) DecisionOrigin {
	unknown := DecisionMark{By: WrittenBy{Kind: WriterUnknown}}
	out := DecisionOrigin{Recorded: unknown, Versions: len(versions)}
	if len(versions) == 0 {
		return out
	}
	out.Recorded = DecisionMark{By: versions[0].By.OrUnknown(), At: versions[0].At}
	var before Decision
	follow := func(state Decision, mark DecisionMark) {
		if state.DecidedBy != before.DecidedBy {
			out.Stated = markUnless(state.DecidedBy.IsZero(), mark)
		}
		if state.OutcomeID != before.OutcomeID {
			out.Outcome = markUnless(state.OutcomeID == "", mark)
		}
		before = state
	}
	afterUnreadable := false
	for _, v := range versions {
		if v.Unreadable {
			afterUnreadable = true
			continue
		}
		mark := DecisionMark{By: v.By.OrUnknown(), At: v.At}
		if v.Change == DecisionImported || afterUnreadable {
			mark = unknown
		}
		follow(v.State, mark)
		afterUnreadable = false
	}
	if afterUnreadable {
		follow(current, unknown)
	}
	return out
}

func markUnless(gone bool, mark DecisionMark) *DecisionMark {
	if gone {
		return nil
	}
	return &mark
}

// RecordedAgain returns the decision that results from recording next under
// the id of d (ADR 0052, section 5). Every store follows it:
//
//   - statement, plan, reasoning, risk and alternatives are replaced;
//   - outcome, scope and decided by are replaced when given and kept when empty;
//   - beliefs are added, never removed;
//   - the time of the choice, the first recorder and the time of recording stay.
func (d Decision) RecordedAgain(next Decision) Decision {
	out := next
	out.ID, out.ChosenAt, out.CreatedBy, out.CreatedAt = d.ID, d.ChosenAt, d.CreatedBy, d.CreatedAt
	if next.OutcomeID == "" {
		out.OutcomeID = d.OutcomeID
	}
	if next.FailedOutcomeID == "" {
		out.FailedOutcomeID = d.FailedOutcomeID
	}
	if len(next.RefutedBeliefs) == 0 {
		out.RefutedBeliefs = d.RefutedBeliefs
	}
	if next.Scope.IsEmpty() {
		out.Scope = d.Scope
	}
	if next.DecidedBy.IsZero() {
		out.DecidedBy = d.DecidedBy
	}
	out.Beliefs = union(d.Beliefs, next.Beliefs)
	return out
}

// SameContent reports whether both decisions say the same. Beliefs are a set;
// the order of alternatives counts.
func (d Decision) SameContent(other Decision) bool {
	return d.ID == other.ID && d.Statement == other.Statement && d.Plan == other.Plan &&
		d.Reasoning == other.Reasoning && d.RiskLevel == other.RiskLevel &&
		d.OutcomeID == other.OutcomeID && d.FailedOutcomeID == other.FailedOutcomeID &&
		d.Scope == other.Scope && d.DecidedBy == other.DecidedBy &&
		slices.Equal(d.Alternatives, other.Alternatives) &&
		slices.Equal(union(d.Beliefs, nil), union(other.Beliefs, nil)) &&
		slices.Equal(union(d.RefutedBeliefs, nil), union(other.RefutedBeliefs, nil))
}

// DecisionVersionsFor returns the versions to store when a decision goes from
// current to after, in order. current is nil for a new decision, last is its
// latest stored version, nil without one. Nothing changed means none, and a
// current state that last does not account for is saved first.
func DecisionVersionsFor(current *Decision, last *DecisionVersion, after Decision, change DecisionChange, by WrittenBy, at time.Time) []DecisionVersion {
	if current == nil {
		return []DecisionVersion{{DecisionID: after.ID, Version: 1, Change: DecisionRecorded, State: after, By: by.OrUnknown(), At: at.UTC()}}
	}
	if current.SameContent(after) {
		return nil
	}
	var out []DecisionVersion
	if v, ok := unaccountedVersion(*current, last); ok {
		out = append(out, v)
		last = &v
	}
	return append(out, DecisionVersion{
		DecisionID: after.ID, Version: last.Version + 1, Change: change, State: after, By: by.OrUnknown(), At: at.UTC(),
	})
}

// WithCurrentDecision returns a decision's stored versions, oldest first, with
// its current state at the end when they do not account for it. After a version
// that cannot be read here, that is not known, and nothing is added.
func WithCurrentDecision(stored []DecisionVersion, current Decision) []DecisionVersion {
	var last *DecisionVersion
	if len(stored) > 0 {
		last = &stored[len(stored)-1]
		if last.Unreadable {
			return stored
		}
	}
	if v, ok := unaccountedVersion(current, last); ok {
		return append(slices.Clone(stored), v)
	}
	return stored
}

// unaccountedVersion returns the version that saves current, unless last is
// that state. Without a last version, the decision's own recorder and time are
// what is known. After one, neither the author nor the time of the change is.
func unaccountedVersion(current Decision, last *DecisionVersion) (DecisionVersion, bool) {
	v := DecisionVersion{DecisionID: current.ID, Version: 1, Change: DecisionImported, State: current, By: WrittenBy{Kind: WriterUnknown}}
	if last != nil {
		v.Version = last.Version + 1
		return v, !last.State.SameContent(current)
	}
	v.At = current.CreatedAt.UTC()
	if current.CreatedBy != SystemUser {
		v.By.ID = current.CreatedBy
	}
	return v, true
}

func union(a, b []string) []string {
	out := slices.Concat(a, b)
	slices.Sort(out)
	return slices.Compact(out)
}

// decisionPayloadFormat numbers the stored form of a version, so that a later
// form can be told from this one.
const decisionPayloadFormat = 1

type decisionPayload struct {
	Format          int       `json:"format"`
	ID              string    `json:"id"`
	Statement       string    `json:"statement"`
	Plan            string    `json:"plan,omitempty"`
	Reasoning       string    `json:"reasoning,omitempty"`
	RiskLevel       string    `json:"risk_level"`
	Beliefs         []string  `json:"beliefs,omitempty"`
	Alternatives    []string  `json:"alternatives,omitempty"`
	OutcomeID       string    `json:"outcome_id,omitempty"`
	RefutedBeliefs  []string  `json:"refuted_beliefs,omitempty"`
	FailedOutcomeID string    `json:"failed_outcome_id,omitempty"`
	Service         string    `json:"service,omitempty"`
	Env             string    `json:"env,omitempty"`
	Team            string    `json:"team,omitempty"`
	DecidedByKind   string    `json:"decided_by_kind,omitempty"`
	DecidedBy       string    `json:"decided_by,omitempty"`
	ChosenAt        time.Time `json:"chosen_at"`
	CreatedBy       string    `json:"created_by,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
}

// EncodeDecisionState returns the form in which a version keeps d.
func EncodeDecisionState(d Decision) (string, error) {
	raw, err := json.Marshal(decisionPayload{
		Format: decisionPayloadFormat, ID: d.ID, Statement: d.Statement, Plan: d.Plan, Reasoning: d.Reasoning,
		RiskLevel: string(d.RiskLevel), Beliefs: d.Beliefs, Alternatives: d.Alternatives, OutcomeID: d.OutcomeID,
		RefutedBeliefs: d.RefutedBeliefs, FailedOutcomeID: d.FailedOutcomeID,
		Service: d.Scope.Service, Env: d.Scope.Env, Team: d.Scope.Team,
		DecidedByKind: string(d.DecidedBy.Kind), DecidedBy: d.DecidedBy.Name,
		ChosenAt: d.ChosenAt.UTC(), CreatedBy: d.CreatedBy, CreatedAt: d.CreatedAt.UTC(),
	})
	if err != nil {
		return "", fmt.Errorf("encode decision %s: %w", d.ID, err)
	}
	return string(raw), nil
}

var errDecisionFormat = errors.New("unknown format")

// DecodeDecisionState reads what EncodeDecisionState wrote. A form from a later
// mnemos is an error: reading it as this one could leave fields out silently.
func DecodeDecisionState(raw string) (Decision, error) {
	var p decisionPayload
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return Decision{}, fmt.Errorf("decode decision version: %w", err)
	}
	if p.Format != decisionPayloadFormat {
		return Decision{}, fmt.Errorf("%w: decision version has format %d, this mnemos reads %d", errDecisionFormat, p.Format, decisionPayloadFormat)
	}
	return Decision{
		ID: p.ID, Statement: p.Statement, Plan: p.Plan, Reasoning: p.Reasoning, RiskLevel: RiskLevel(p.RiskLevel),
		Beliefs: p.Beliefs, Alternatives: p.Alternatives, OutcomeID: p.OutcomeID,
		RefutedBeliefs: p.RefutedBeliefs, FailedOutcomeID: p.FailedOutcomeID,
		Scope:     Scope{Service: p.Service, Env: p.Env, Team: p.Team},
		DecidedBy: DecidedBy{Kind: WriterKind(p.DecidedByKind), Name: p.DecidedBy},
		ChosenAt:  p.ChosenAt, CreatedBy: p.CreatedBy, CreatedAt: p.CreatedAt,
	}, nil
}
