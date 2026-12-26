// Package mnemos exposes a small, framework-neutral Go API for the
// Mnemos evidence layer. It is intended to be consumed by agent runtimes
// (Claude Code, Codex, Hermes, Nomi, OpenClaw, NanoClaw, and similar),
// programmatic systems, and tests.
//
// # Three modes
//
// Mnemos supports three modes, selected at construction time:
//
//   - Passive  — no language model required. Rule-based claim extraction
//     and token-overlap query ranking. Works with zero environment
//     configuration. Use [WithPassiveMode].
//   - Shared   — the agent runtime hands Mnemos its model provider so
//     enrichment shares the same key, model, and budget. Use
//     [WithSharedProvider].
//   - Enhanced — Mnemos uses its own dedicated provider configuration,
//     typically a different (smaller/cheaper) model for background
//     enrichment. Use [WithEnhancedMode].
//
// # Zero-config
//
// The default constructor does the right thing without any options:
//
//	mem, err := mnemos.New()
//	if err != nil { panic(err) }
//	defer mem.Close()
//
// This boots Mnemos in [WithPassiveMode] against the default storage
// (XDG-resolved SQLite at ~/.local/share/mnemos/mnemos.db) with an
// embedded Chronos for temporal queries.
//
// # Storage backends
//
// Mnemos talks to its storage layer through a URL-scheme registry. The
// providers a binary supports are determined by blank-imports in the
// consuming program:
//
//	import (
//	    _ "go.klarlabs.de/mnemos/memory"
//	    _ "go.klarlabs.de/mnemos/sqlite"
//	    _ "go.klarlabs.de/mnemos/postgres"
//	)
//
// Without at least one provider blank-imported, [New] cannot open the
// default storage and will return an error. For most callers, importing
// the sqlite provider is sufficient.
package mnemos

import (
	"context"
	"errors"
	"time"

	"go.klarlabs.de/mnemos/internal/govwrite"
)

// RememberedClaim reports where a remembered claim landed.
type RememberedClaim struct {
	// ID is the claim that holds the belief: the new claim, or the one the
	// brain already held when the write restated it.
	ID string
	// Known is true when the brain already held the belief, so the write
	// linked its evidence to the existing claim instead of adding one.
	Known bool
}

// ClaimItem is a pre-built claim an agent runtime can hand to Mnemos
// directly, bypassing the extraction pipeline. Use this when the
// agent has already derived structured assertions (with its own model,
// from parsed structured data, or through any other path) and wants
// Mnemos to persist them as-is.
//
// This is the third of Mnemos's three input modes:
//
//  1. [Item] + [Memory.Remember] → rule-based extraction (passive mode)
//     or LLM-driven extraction (shared / enhanced mode).
//  2. Same Item path with WithSharedProvider / WithEnhancedMode →
//     extraction uses the configured language model.
//  3. ClaimItem + [Memory.RememberClaim] → no extraction at all;
//     Mnemos stores the supplied claim verbatim and (optionally) links
//     it to source events the caller has already persisted via
//     [Memory.RememberEvent].
type ClaimItem struct {
	// Text is the claim content. Required.
	Text string

	// Type classifies the claim. Mnemos recognises "fact",
	// "hypothesis", "decision", and "test_result" natively. Defaults
	// to "fact" when empty.
	Type string

	// Confidence is the agent's confidence in [0, 1]. Defaults to 1.0
	// when zero (the agent is asserting the claim with full
	// confidence). Mnemos will recompute the trust score from this
	// confidence × corroboration × freshness at query time.
	Confidence float64

	// EventIDs links the claim back to source events. REQUIRED: claims
	// require evidence, so [Memory.RememberClaim] rejects a ClaimItem
	// whose EventIDs is empty (or contains only blank ids) before any
	// write runs. Each id must already exist in the event store (use
	// [Memory.RememberEvent] to add them first).
	EventIDs []string

	// ValidFrom is when the claim's content first became true. Zero
	// value means "valid since before the system started tracking";
	// for fresh claims, set this to time.Now() or the time the agent
	// observed the fact.
	ValidFrom time.Time

	// ValidUntil is when the claim stopped being true (a successor
	// claim took its place). Zero value means "currently valid".
	ValidUntil time.Time

	// RunID groups related claims together for scoped recall.
	// Optional; matches the RunID used on the linked events when
	// present.
	RunID string

	// Lifecycle is the promotion state of the claim: a proposal the
	// system surfaced ([ClaimLifecycleCandidate]), a fact a human has
	// endorsed as durable organisational knowledge
	// ([ClaimLifecyclePromoted]), or one retired by a successor
	// ([ClaimLifecycleSuperseded]). Empty means the distinction does not
	// apply — an ordinary claim that was never routed through a
	// candidate→promoted review. Query with [AnswerOptions.Lifecycle] to
	// recall only promoted knowledge.
	Lifecycle ClaimLifecycle

	// CreatedBy attributes the claim to a specific author (agent/worker id),
	// overriding the store-wide actor ([WithActor]) for this write. Empty falls
	// back to the store actor. Per-author attribution is what powers independence-
	// aware corroboration, per-source calibration, and the who-knows-what directory
	// in a multi-worker store — set it to the worker that produced the claim.
	CreatedBy string

	// Global, when true, tags the claim to always float up to the personal
	// central brain via `mnemos float-back`, regardless of trust or generality.
	// It is recorded as the reserved confidence-component key
	// [go.klarlabs.de/mnemos/internal/consolidate.FloatGlobalComponent]
	// ("float:global"). Ordinary claims leave this false.
	Global bool

	// Salience is an explicit unified salience / stakes weight (ADR 0013 §4) for
	// the claim, in [0,1] — how much it MATTERS if acting on it goes wrong,
	// independent of how corroborated or fresh it is. It is recorded as the reserved
	// confidence-component key
	// [go.klarlabs.de/mnemos/internal/domain.SalienceComponentKey] ("salience") and
	// biases both retrieval (`query --salient`) and consolidation replay priority.
	// HasSalience distinguishes an intentional 0.0 (trivial) from "unset"; when
	// false the claim carries no salience component and reads as neutral (0.5).
	Salience    float64
	HasSalience bool
}

// ClaimLifecycle is the human-promotion state of a claim. It is
// orthogonal to [Claim] validity (valid-time) and to the internal claim
// status: a claim can be currently valid yet still only a candidate
// awaiting review. Empty means the claim was never routed through a
// candidate→promoted review and the distinction does not apply.
type ClaimLifecycle string

const (
	// ClaimLifecycleCandidate is a claim the system proposed as worth
	// promoting to durable knowledge, pending human review.
	ClaimLifecycleCandidate ClaimLifecycle = "candidate"

	// ClaimLifecyclePromoted is a claim a human endorsed as durable
	// organisational knowledge.
	ClaimLifecyclePromoted ClaimLifecycle = "promoted"

	// ClaimLifecycleSuperseded is a promoted claim retired by a
	// successor; kept for history. It is not excluded from recall by
	// default — filter it out with [Query.Lifecycle] (or invalidate it
	// via ValidUntil) when a query should see only current knowledge.
	ClaimLifecycleSuperseded ClaimLifecycle = "superseded"
)

// Decision is an agent decision audit record: the belief -> plan -> outcome
// chain behind an action, recorded via [Memory.RecordDecision] and read back
// via [Memory.GetDecision] / [Memory.ListDecisions]. It is the durable "why
// did we do this / were we wrong?" trail.
type Decision struct {
	// ID is assigned by RecordDecision when left empty.
	ID string
	// Statement is the decision made (required).
	Statement string
	// Plan is the intended course of action.
	Plan string
	// Reasoning explains why this decision was chosen.
	Reasoning string
	// RiskLevel is one of "low", "medium", "high", "critical". Empty
	// defaults to "medium" at write time.
	RiskLevel string
	// Beliefs are the claim ids that were load-bearing inputs.
	Beliefs []string
	// Alternatives are the human-readable options considered but not chosen.
	Alternatives []string
	// OutcomeID links to an observed outcome once known (optional).
	OutcomeID string
	// Expectation, when set on write, records the outcome the decision is
	// expected to produce, resting on Beliefs (ADR 0049). It requires at least
	// one belief. Reads return it with what arrived since.
	Expectation *ExpectedOutcome
	// Service, Env and Team say where the decision applies (optional).
	Service, Env, Team string
	// ChosenAt is when the decision was made; defaults to now when zero.
	ChosenAt time.Time
	// CreatedBy / CreatedAt are stamped by the store (read-only on write).
	CreatedBy string
	CreatedAt time.Time
	// DecidedBy is who made the decision, as its recorder states it:
	// "person:<name>" or "agent:<name>". Leave it empty when you do not know;
	// reads then return "unknown". Mnemos never fills it from the recorder
	// (ADR 0052).
	DecidedBy string
	// Origin is who recorded and settled the decision. Reads set it.
	Origin DecisionOrigin
	// References are the task, pull request, commit or ADR the decision belongs
	// to (ADR 0051), at most 32. On write, Kind and Ref are read and added to
	// those already there; [Memory.UnlinkDecision] takes one away.
	References []DecisionReference
}

// DecisionReference is one piece of work a decision belongs to. Mnemos stores it
// and never opens it, and it changes no trust.
type DecisionReference struct {
	// Kind is "task", "pull_request", "commit" or "adr".
	Kind string
	// Ref is the exact form: owner/repo#number for a task or pull request,
	// owner/repo@<full SHA> for a commit, owner/repo:path for an ADR.
	Ref string
	// Origin is "given", or "suggested" when Mnemos found it in the text and
	// nobody has confirmed it. Reads set it, and By and At.
	Origin string
	By     DecisionWriter
	At     time.Time
}

// DecisionReferenceChange is one change to a decision's references.
type DecisionReferenceChange struct {
	// Change is "given", "suggested", "accepted" or "removed".
	Change    string
	Kind, Ref string
	By        DecisionWriter
	At        time.Time
}

// DecisionOrigin is what a decision's versions say about how it came about
// (ADR 0052). A zero time is unknown.
type DecisionOrigin struct {
	RecordedBy DecisionWriter
	RecordedAt time.Time
	// StatedBy is who stated DecidedBy, nil when nobody is named.
	StatedBy *DecisionWriter
	// OutcomeBy is who attached the outcome, nil without one.
	OutcomeBy *DecisionWriter
	OutcomeAt time.Time
	// Versions counts the states the decision has had, this one included.
	Versions int
}

// DecisionWriter is who made a change, as far as Mnemos could see. It is a
// record and not a proof.
type DecisionWriter struct {
	// Kind is "person", "agent", "configured_user" (a user id from the
	// settings, which does not show who was typing) or "unknown".
	Kind string
	ID   string
	// Session is the agent's session, where it is known.
	Session string
	// ForUser is the user whose token or setting an agent used.
	ForUser string
}

// DecisionVersion is a decision as it was after one change.
type DecisionVersion struct {
	Version int // 1, 2, 3 …
	// Change is "recorded", "revised", "outcome_attached" or "imported": a
	// state that a mnemos without versions left.
	Change string
	By     DecisionWriter
	// At is zero when nobody knows.
	At time.Time
	// State is the decision after the change, without Origin and Expectation.
	// It is nil when a later Mnemos wrote it in a form this one cannot read.
	State *Decision
}

// Item is a single piece of knowledge to remember. Type and Content are
// the only required fields; everything else is optional.
type Item struct {
	// Type classifies the knowledge. Mnemos recognises "fact",
	// "hypothesis", and "decision" natively; other strings are stored
	// verbatim and can be filtered on later.
	Type string

	// Content is the human-readable text Mnemos stores and later
	// retrieves. The extraction pipeline may derive multiple claims
	// from a single Item when the content contains several assertions.
	Content string

	// Metadata is free-form key/value context attached to the source
	// event. Searchable; not used for ranking by default.
	//
	// The key "session_id" names the agent session the content came from
	// and is stored on the episode under that same key, which is what
	// session-aware processing reads: one session is one evidence origin,
	// so replaying it adds no evidence, and contradictions within one
	// session are not flagged. Every other key is stored prefixed with
	// "input_".
	Metadata map[string]string

	// Source is an optional human-readable label for where the
	// knowledge came from (a file path, a URL, a person's name). Stored
	// as a Mnemos Input so downstream queries can group by origin.
	Source string

	// RunID groups related items together for scoped recall. Optional;
	// when empty, the item is associated with the implicit default run.
	RunID string

	// At is when the content was said or written: a conversation's session
	// date, a document's date. When set, relative time expressions in the
	// beliefs extracted from it ("yesterday", "last Friday", "two days ago",
	// "last month") are resolved against At, and the resolved date is
	// written into the belief after the expression ("yesterday
	// (2 July 2023)"). Optional; zero means the time is unknown, and beliefs
	// keep their wording as extracted.
	At time.Time
}

// Query describes what to recall.
type Query struct {
	// Text is the natural-language question or keyword.
	Text string

	// RunID, when set, narrows the answer to items remembered under
	// that run. Empty means "across all runs".
	RunID string

	// Hops controls graph expansion. 0 (the default) returns directly
	// retrieved claims. 1 follows one supports/contradicts edge and
	// brings the connected claims in. Higher values expand further, up to
	// 5; a larger value is rejected, as it is on the CLI, MCP and REST.
	Hops int

	// Limit caps the number of [Result]s returned. 0 means "use the
	// engine default" (typically 10).
	Limit int

	// AsOf, when set, returns the answer as it would have been at that
	// instant in time. This is the VALID-TIME axis: only claims that were
	// in force in the world at that instant are returned. Zero value
	// disables the filter (the common case).
	AsOf time.Time

	// RecordedAsOf, when set, returns the answer as the store KNEW it at
	// that instant. This is the TRANSACTION-TIME axis (the second axis of
	// the bitemporal model): claims recorded after RecordedAsOf are
	// excluded, so a query can ask "what did the agent believe at time T
	// about facts from period P" by pairing RecordedAsOf (when believed)
	// with AsOf (valid time of the facts). Zero value disables the filter
	// (the common case — "use the latest knowledge").
	//
	// The answer is reconstructed, not filtered (ADR 0036): events ingested
	// and relationships created after RecordedAsOf are invisible, and each
	// belief's status, valid time and archive state are rewound to their
	// recorded values at that instant. Trust is the current value. A
	// time-travel read applies no retrieval write-backs.
	RecordedAsOf time.Time

	// IncludeHistory makes the engine also return superseded claim
	// versions for the items that match. False by default.
	IncludeHistory bool

	// Lifecycle, when set, restricts the answer to claims in that
	// human-promotion state — most usefully [ClaimLifecyclePromoted] to
	// recall only durable, human-endorsed organisational knowledge. Empty
	// (the default) disables the filter: ordinary claims that were never
	// routed through a candidate→promoted review still appear.
	Lifecycle ClaimLifecycle

	// AgentConsumer requests automatic contradiction resolution: the
	// trust-scoring engine picks a winner, the loser is demoted, and
	// Answer.AutoResolved is set. False (the default) surfaces contradictions
	// with a human-readable explanation instead.
	//
	// It also gates ADR 0016 competitive inhibition, which suppresses a beaten
	// loser's retrievability — inhibition acts on a decided loser, so without
	// an adjudicating consumer there is nothing for it to act on. This field
	// did not exist, which made inhibition unreachable from the embedded
	// library entirely: the path every consuming product takes.
	AgentConsumer bool

	// Excerpts asks for each result's source excerpt (ADR 0031): the lines of
	// the evidence the belief was extracted from that best match it, so a
	// reader sees the original wording — dates, names, numbers — that the
	// belief may have dropped. False (the default) leaves [Result.Excerpt]
	// empty and costs nothing.
	Excerpts bool
}

// PassageQuery asks [Memory.Passages] for stored passages.
type PassageQuery struct {
	// Text is the query, in natural language. Required.
	Text string
	// Limit caps how many passages return; zero means 10.
	Limit int
	// RunID, when set, restricts the passages to that run's episodes.
	RunID string
}

// Passage is a run of consecutive lines from one stored episode (a turn and
// its reply), returned by [Memory.Passages].
type Passage struct {
	// EpisodeID is the episode the passage was cut from.
	EpisodeID string
	// Text is the passage verbatim, lines joined by newlines.
	Text string
	// At is when the episode happened.
	At time.Time
	// Metadata is the episode's metadata, such as a session id.
	Metadata map[string]string
	// Score is the passage's BM25 score against the query; higher is better.
	Score float64
}

// Claim is the stable, read-only projection of a stored claim returned by
// [Memory.Get] and [Memory.Scan]. It mirrors the spec's Claim shape:
// Statement is the asserted fact, ValidFrom/ValidUntil are the valid-time
// bounds (when the fact was true in the world), and RecordedAt is the
// transaction time (when mnemos stored the claim). Unlike the write-side
// [ClaimItem], it carries the assigned ID and derived TrustScore.
type Claim struct {
	// ID is the stable identifier of the claim.
	ID string

	// Statement is the asserted fact in natural language.
	Statement string

	// Type classifies the claim ("fact", "hypothesis", "decision",
	// "test_result", or a custom string).
	Type string

	// Confidence is the [0, 1] confidence recorded with the claim.
	Confidence float64

	// TrustScore is the [0, 1] composite score (confidence ×
	// corroboration × freshness) computed by mnemos. Zero when the claim
	// has not been scored.
	TrustScore float64

	// ValidFrom is when the claim's content became true in the world.
	ValidFrom time.Time

	// ValidUntil is when the claim stopped being true (a successor
	// superseded it). Nil means "still valid".
	ValidUntil *time.Time

	// RecordedAt is the transaction time: when mnemos stored the claim.
	RecordedAt time.Time

	// Lifecycle is the human-promotion state of the claim
	// (candidate/promoted/superseded), or empty when the claim was never
	// routed through a candidate→promoted review. See [ClaimLifecycle].
	Lifecycle ClaimLifecycle
}

// ScanQuery selects claims by valid-time range for [Memory.Scan]. A claim
// is returned when its valid-time interval [ValidFrom, ValidUntil) overlaps
// the requested window. Both bounds are optional: a zero ValidFrom means
// "no lower bound", a zero ValidUntil means "no upper bound".
type ScanQuery struct {
	// ValidFrom bounds the window below (inclusive). Zero means no lower
	// bound.
	ValidFrom time.Time

	// ValidUntil bounds the window above (exclusive). Zero means no upper
	// bound.
	ValidUntil time.Time

	// Limit caps the number of claims returned, up to [ScanMaxResults].
	// 0 means [ScanMaxResults] — it used to mean "no limit", which over a
	// delivery adapter made a full corpus dump a one-line request.
	Limit int
}

// Result is one item Mnemos returned for a [Query].
type Result struct {
	// ClaimID is the stable identifier of the underlying claim.
	ClaimID string

	// Text is the claim's content.
	Text string

	// Type is the claim's classification ("fact", "hypothesis",
	// "decision", or a custom string).
	Type string

	// Confidence is the [0, 1] confidence score the extractor assigned
	// when the claim was created.
	Confidence float64

	// TrustScore is the belief's canonical [0, 1] trust (ADR 0026):
	// confidence × corroboration × freshness, plus outcome credit. It is the
	// same value Get, the API and brain health report for this belief.
	//
	// It is computed when the belief is written and again whenever evidence
	// is linked to it, so it is never a placeholder: a zero is a measured
	// zero (no confidence, or evidence decayed to nothing), not "not yet
	// scored". It is not the belief's Confidence, which is the asserted
	// value trust starts from; trust discounts it for thin or stale evidence.
	TrustScore float64

	// Credibility is recall's [0, 1] ranking signal: trust combined with
	// source authority, citations, execution liveness and test results.
	// It explains why a result ranked where it did; it is not trust.
	Credibility float64

	// HopDistance is how many supports/contradicts edges Mnemos walked
	// from the directly-retrieved set to reach this claim. 0 means
	// the claim was a direct hit; 1+ means it was reached via graph
	// expansion (see [Query.Hops]).
	HopDistance int

	// Provenance is a human-readable origin label: "local" for claims
	// sourced from this project's events, or a registry URL for claims
	// imported via federation. Empty when unknown.
	Provenance string

	// Excerpt is the part of the belief's evidence that best matches it, at
	// most a few hundred characters: the source line and up to one neighbour
	// on each side. Set only when [Query.Excerpts] is true; empty when the
	// evidence shares no word with the belief.
	Excerpt string
}

// RecallSufficiencyFloor is the confidence at or above which a recall is
// considered strong enough to answer on: below it (or with no claims) the
// memory is too thin and the caller should gather more evidence or abstain
// rather than confabulate. It is the same number as the floor Mnemos uses
// internally to gate its own corrective-retrieval pass. Sufficiency applies it
// to the best-supported recalled belief judged alone, which tops out at 0.54,
// so a credible, fresh, uncontradicted belief clears it and a weakly evidenced
// one does not, however many other beliefs recall returns.
const RecallSufficiencyFloor = 0.35

// Sufficiency is Mnemos's "feeling of knowing" for a recall — a deterministic
// (no-LLM) read on whether the memory backing an answer is strong enough to
// rely on. It lets an agent runtime abstain, hedge, or go seek first-hand
// evidence when its memory is thin, instead of stating a weakly-supported
// conclusion as established fact.
type Sufficiency struct {
	// Confidence is the answer confidence in [0, 1] of the best-supported
	// recalled belief, judged on its own evidence: a weighted blend of its
	// credibility and freshness, less a penalty for every contradiction in the
	// answer. Other recalled beliefs add nothing to it — they are other
	// assertions, not evidence for this one — so recalling more cannot make an
	// answer sufficient, and a single well-supported belief can. Distinct from
	// any claim's own Confidence (the extractor's or caller's assertion),
	// which it never reads directly.
	//
	// What it does not measure: whether the belief answers the question.
	// Recall returns beliefs that share the question's content words (or its
	// meaning, with an embedder); a well-supported belief about the right
	// subject but the wrong attribute can still grade sufficient. Read the
	// returned beliefs before relying on them.
	Confidence float64

	// ClaimCount is the number of claims the recall returned.
	ClaimCount int

	// Sufficient reports whether the recall clears the bar: Confidence at or
	// above [RecallSufficiencyFloor] with at least one claim, i.e. at least
	// one recalled belief is strong enough to answer on by itself. When false, the
	// caller is holding thin memory and should seek evidence or abstain.
	Sufficient bool

	// Floor is the threshold applied ([RecallSufficiencyFloor]), surfaced so
	// callers can render the margin without hard-coding the constant.
	Floor float64
}

// Effort-budgeting constants govern [Memory.RecallWithEffort]. The escalation is
// deliberately bounded: at most one extra pass, at most a few more hops and a
// bounded breadth increase, so a high-stakes query works harder but can never run
// away.
const (
	// EffortEscalationThreshold is the budget at or above which RecallWithEffort
	// spends a second, wider+deeper pass. Below it the first pass stands.
	EffortEscalationThreshold = 0.3

	// EffortMaxExtraHops is the most additional graph-expansion hops the escalated
	// pass may add on top of the caller's requested hops.
	EffortMaxExtraHops = 2

	// EffortMaxExtraBreadth is the most additional claims the escalated pass may
	// request on top of the first pass's breadth.
	EffortMaxExtraBreadth = 10
)

// Spreading-activation constants govern [Memory.RecallWithContext].
const (
	// ActivationHops is how far activation spreads from the context over the
	// epistemic graph (supports/contradicts edges) — 1–2 in the literature.
	ActivationHops = 2

	// ActivationDecay is the per-hop decay of activation: a claim one hop from the
	// context contributes ActivationDecay, two hops ActivationDecay², and so on.
	ActivationDecay = 0.5

	// ActivationBoost is the most positions a fully-activated (hop-0) query result
	// is promoted. The re-rank preserves the base order and only lifts results that
	// connect to the current train of thought — a gentle bias, not a reshuffle.
	ActivationBoost = 3.0
)

// EffortReport records what one [Memory.RecallWithEffort] call spent, so callers
// (and tests) can see the budget decision without inferring it.
type EffortReport struct {
	// Budget is the Expected-Value-of-Control budget computed from the first
	// pass: stakes × (1 − first-pass confidence). See [EffortBudget].
	Budget float64

	// Passes is the number of retrieval passes actually run: 1 when the budget
	// did not warrant escalation, 2 when it did.
	Passes int

	// Hops and Breadth are the graph depth and claim breadth of the ADOPTED
	// result — the escalated pass's when it was kept, else the first pass's.
	Hops    int
	Breadth int
}

// EffortBudget is the Expected-Value-of-Control budget in [0, 1] for grounding an
// answer harder: how much extra retrieval effort is warranted given the stakes and
// the confidence already achieved. It is simply stakes × (1 − confidence) —
// high stakes AND low confidence warrant investment; low stakes OR high confidence
// do not. Both inputs are clamped to [0, 1]. Pure and deterministic.
func EffortBudget(stakes, confidence float64) float64 {
	s := clampUnit(stakes)
	c := clampUnit(confidence)
	return s * (1 - c)
}

func clampUnit(x float64) float64 {
	if x < 0 {
		return 0
	}
	if x > 1 {
		return 1
	}
	return x
}

// ErrExpectationsUnsupported is returned by the expectation methods on a backend
// with no expectation store.
var ErrExpectationsUnsupported = govwrite.ErrExpectationsUnsupported

// ErrExpectationNotFound is returned by [Memory.RecordObservation] when the
// claim carries no expectation to resolve. Test with errors.Is.
var ErrExpectationNotFound = govwrite.ErrExpectationNotFound

// Reconciliation is the result of closing one structured expectation against its
// observed value — the prediction-error event.
type Reconciliation struct {
	// ClaimID is the claim whose expectation was reconciled.
	ClaimID string
	// Predicted / Observed are the expected and arrived values.
	Predicted float64
	Observed  float64
	// Surprise is the precision-weighted prediction error: |predicted − observed|
	// divided by the tolerance (or the scale of the prediction when tolerance is 0).
	// 0 is a perfect prediction; ≥ 1 means the miss exceeded the tolerance.
	Surprise float64
	// Confirmed is true when the observation fell within tolerance (a validates
	// verdict); false means a refutation.
	Confirmed bool
	// DecisionID is set when the expectation was tied to a decision
	// ([Decision.Expectation], ADR 0049); ClaimID is then the store key, not
	// a claim.
	DecisionID string
	// AttributedTo are the beliefs the decision rested on: where its surprise
	// is attributed.
	AttributedTo []string
	// Revisions are what the surprise did to those beliefs in this pass.
	Revisions []BeliefRevision
	// Rechecked marks a decision expectation reconciled in an earlier pass
	// whose surprise was revised again in this one, because contrary evidence
	// arrived since.
	Rechecked bool
}

// BeliefRevision is one change surprise-triggered revision (ADR 0049) made to
// a belief a surprised decision rested on.
type BeliefRevision struct {
	ClaimID string
	// Kind is "flag" (active → contested: no evidence yet says which rested-on
	// belief was wrong), "supersede" (valid time ended: a newer belief
	// contradicts it) or "clear" (contested → active: another belief explained
	// the surprise).
	Kind string
	// By is the superseding belief, for "supersede".
	By string
}

// ExpectedOutcome is the outcome an agent expects from acting on a decision
// (ADR 0049): a numeric value, predicted within a tolerance, by a horizon. It
// rests on the decision's Beliefs, so when the observed outcome
// ([Memory.RecordDecisionObservation]) falls outside the tolerance, the
// surprise is attributed to them and revises them on the next
// [Memory.ReconcileExpectations].
type ExpectedOutcome struct {
	Predicted float64
	// Tolerance is the accepted |observed − predicted|; negative is taken as
	// its magnitude. Zero confirms only an exact match.
	Tolerance float64
	// Horizon is when the outcome should be judged; zero means none.
	Horizon time.Time
	// Observed is the value that arrived, nil before that. Set on reads only;
	// record it with [Memory.RecordDecisionObservation].
	Observed *float64
	// Overdue is true when Horizon has passed and the decision has neither an
	// observed value nor an outcome. Set on reads only.
	Overdue bool
}

// WorkingMemoryBlockLimit is the default character cap on a single working-memory
// block. The cap IS the attention budget: [Memory.SetBlock] rejects an over-limit
// value and [Memory.AppendBlock] evicts the oldest lines to stay within it.
const WorkingMemoryBlockLimit = 2000

// ErrBlocksUnsupported is returned by the working-memory block methods on a
// backend that has no block store (the repository is nil).
var ErrBlocksUnsupported = errors.New("mnemos: working-memory blocks not supported on this backend")

// ErrBlockTooLarge is returned by [Memory.SetBlock] when the value exceeds
// [WorkingMemoryBlockLimit]. AppendBlock never returns it — it evicts instead.
var ErrBlockTooLarge = errors.New("mnemos: working-memory block exceeds size limit")

// Conflict is one edge of the "contested frontier": a recalled claim that a
// currently-valid claim contradicts. Surfaced by [Memory.RecallWithConflicts] so
// a recall carries its own live counter-evidence — retrieval-as-reasoning that
// never hides a dispute it knows about.
type Conflict struct {
	// ClaimID / ClaimText identify the recalled claim that is contested.
	ClaimID   string
	ClaimText string
	// ContradictingID / ContradictingText / ContradictingTrust identify the
	// currently-valid claim that contradicts it, and how trusted that challenger is.
	ContradictingID    string
	ContradictingText  string
	ContradictingTrust float64
}

// Block is one of an agent's working-memory blocks — a bounded, labeled, mutable
// piece of "core memory" the agent keeps always-loaded (persona, open threads,
// current focus), distinct from the queried claim archive.
type Block struct {
	// Owner is the agent the block belongs to.
	Owner string
	// Label is the block's name (e.g. "persona", "open_threads", "working_context").
	Label string
	// Value is the block's text, bounded by [WorkingMemoryBlockLimit].
	Value string
	// UpdatedAt is the last-write timestamp.
	UpdatedAt time.Time
}

// Event is a temporal entry to remember. Unlike an [Item], an Event is
// always anchored to a wall-clock time and is intended for the timeline
// (incident timelines, audit trails, deployment history, decision logs).
//
// Events are stored both as Mnemos events (immutable knowledge) and fed
// to the bundled Chronos engine for temporal pattern detection.
type Event struct {
	// ID, when non-empty, sets the stable identifier; otherwise Mnemos
	// generates a UUID.
	ID string

	// At is the wall-clock time the event occurred. Required.
	At time.Time

	// Type classifies the event. Examples: "deployment", "incident",
	// "decision", "release", "alert". Used by [TimelineQuery.Types]
	// for filtering.
	Type string

	// Content is the human-readable description.
	Content string

	// Metadata is free-form key/value context.
	Metadata map[string]string

	// Features are optional numeric observations attached to this event, fed to
	// the bundled Chronos engine so it can detect patterns on real VALUES (a
	// latency, a duration, an error rate) rather than mere event presence. Empty
	// means "presence only" — mnemos forwards a single 1.0 so cadence is still
	// tracked. When set, these values ARE the temporal series Chronos analyses.
	Features []float64

	// RunID groups related events. Optional; empty means default run.
	RunID string
}

// TimelineQuery selects a slice of [Event]s from the timeline.
type TimelineQuery struct {
	// From bounds the range below. Zero means "no lower bound".
	From time.Time

	// To bounds the range above. Zero means "no upper bound".
	To time.Time

	// Types, when non-empty, restricts the result to events whose
	// [Event.Type] is in the list.
	Types []string

	// RunID, when set, narrows the timeline to a single run.
	RunID string

	// Limit caps the result size. 0 means "use the engine default".
	Limit int
}

// Signal is a temporal pattern the bundled Chronos engine detected over the
// events a run (scope) accumulated — the "what is changing / unusual?" reading
// that complements Recall's "what do we know?". Events forwarded to Chronos on
// [Memory.RememberEvent] feed the detectors; [Memory.Signals] surfaces the
// result. Zero signals is the common, healthy case (nothing notable changed).
type Signal struct {
	// Pattern names the kind of change detected: "trend", "spike", "drop",
	// "stall", "anomaly", "seasonality", "recurrence", and others Chronos
	// emits. Consumers should tolerate unknown values (Chronos may add kinds).
	Pattern string

	// RunID is the run whose event series the pattern was detected in — the
	// scope passed to [Memory.Signals] (empty = the default run).
	RunID string

	// Strength is the intensity of the pattern as observed, in [0, 1] (e.g. a
	// normalised slope for a trend, peak-to-baseline for a spike).
	Strength float64

	// Confidence is how sure the detector is the pattern is real given the
	// evidence, in [0, 1].
	Confidence float64

	// Class is a coarse qualitative grade a narrator uses to phrase the signal
	// ("possible", "clear", ...). Empty when the detector did not classify.
	Class string

	// DetectedAt is when Chronos inferred the pattern.
	DetectedAt time.Time

	// WindowStart / WindowEnd bound the period of observation the signal
	// references. Zero when the detector did not surface a window.
	WindowStart time.Time
	WindowEnd   time.Time
}

// ConsolidateOptions tunes a [Memory.Consolidate] pass.
type ConsolidateOptions struct {
	// DedupeThreshold is the cosine-similarity floor for treating two claims as
	// near-duplicates and collapsing them into one canonical claim (gist
	// extraction) — evidence from the duplicates is repointed to the survivor,
	// so nothing is lost. In (0, 1]; a sensible default (~0.92) is used when <= 0.
	DedupeThreshold float64

	// DedupeScanBudget bounds the wall-clock time of the near-duplicate scan,
	// which compares claims pairwise and so grows with the square of the brain.
	// When it runs out, the pass merges the duplicates found so far and reports
	// [ConsolidateResult.DedupeTruncated]; later passes cover the rest as the
	// merges shrink the pool. 0 uses a default (5 minutes); a negative value
	// scans everything however long that takes.
	DedupeScanBudget time.Duration

	// ForgetBelowTrust actively forgets claims whose recomputed trust score is
	// strictly below this floor — the brain's offline pruning: a memory that has
	// decayed (low confidence × corroboration × freshness) and is no longer
	// reinforced stops surfacing. Forgetting is reduced retrievability, NOT
	// erasure: the claim is ARCHIVED (Claims.Archive, ADR 0034) and its history
	// is kept. Valid time and status are NOT touched — a swept claim stays
	// `active` and valid, and a write that restates or corroborates it brings it
	// back. PROMOTED (human-endorsed)
	// claims are NEVER forgotten, regardless of trust. 0 (the default) disables
	// forgetting — dedupe only.
	//
	// Automatic forgetting and deprecation are two DIFFERENT mechanisms, and this
	// comment said "marked deprecated" for long enough to mislead an ADR's gap
	// analysis and to cause a real measurement bug in the evaluation harness,
	// whose census counted Status and so read a pass reporting `forgotten: 4` as
	// zero movement. ADR 0034 separates three retirements:
	//
	//	archived (archived_at)  automatic sweeps (here, ForgetRefuted): not surfaced
	//	ended (valid_to)        the world changed: supersedes, TTL, explicit valid_to
	//	Status → deprecated     deliberate acts (MCP forget, memory_deprecate,
	//	                        contradiction losers, prune --narration, tombstones)
	//
	// They are not equally hard to escape, which matters when reasoning about
	// recall: default recall drops archived and ended claims; `--include-history`
	// sees both, and `--at` sees an archived claim (it was still valid) but not
	// an ended one, whereas excludeDeprecated has no bypass at all
	// (internal/query/admission.go). An archived claim is the SOFTEST retirement.
	ForgetBelowTrust float64

	// ForgetRefuted actively forgets claims that an observed outcome later REFUTED
	// (a refutes edge, minted when a decision's failing outcome is attached) — the
	// prediction-error loop closing on itself: a belief reality contradicted should
	// stop surfacing, not linger at whatever trust it had. Like ForgetBelowTrust it
	// archives (valid time and history kept), never erases; PROMOTED claims
	// are exempt (a refuted human belief surfaces as a Hypercorrection for review
	// instead). Off by default. Independent of ForgetBelowTrust — a claim can be
	// refuted while still nominally trusted.
	ForgetRefuted bool

	// Synthesize, when true, re-derives the skill layer (lessons from
	// actions-with-outcomes, then playbooks from lessons) during the sleep pass —
	// the auto-trigger arrow of the skill loop, so skills stay current without a
	// manual CLI run. Idempotent; a no-op without the action/lesson/playbook layer.
	// Runs before ReinforcePlaybooks so freshly-derived playbooks tune in the same
	// pass.
	Synthesize bool

	// ReinforceValidated, when true, freshens claims whose latest outcome verdict
	// CONFIRMED them — routing the confirmation half of prediction-error into the
	// freshness knob so borne-out beliefs resist forgetting (the flashbulb effect).
	// The mirror of ForgetRefuted; together they route the surprise signal both ways.
	ReinforceValidated bool

	// AssignCredit, when true, runs credit assignment (ADR 0014): it propagates the
	// signed prediction error of each resolved Expectation back to the beliefs that
	// informed the Decision it predicted — validated predictions credit their
	// beliefs, refuted ones blame them — as a bounded, decayed, ATTRIBUTED trust
	// delta layered on the evidence-based base. This is the capstone learning loop:
	// trust comes to reflect not only "is this corroborated?" but "did acting on it
	// work out?". Deterministic and idempotent (re-running never double-credits);
	// every change records its driving decision/prediction in confidence_components.
	// A no-op on stores without decisions/expectations or a credit-persisting claim
	// repository. Off by default.
	AssignCredit bool

	// AssignSalience, when true, derives the unified salience / stakes weight (ADR
	// 0013 §4) for beliefs that informed a Decision, from the decision's risk level
	// and its linked outcome's severity — higher risk/severity ⇒ higher salience.
	// The value lands in the belief's confidence_components under the reserved
	// [go.klarlabs.de/mnemos/internal/domain.SalienceComponentKey] (no schema
	// change — the same map credit assignment reuses), and biases both retrieval
	// (`query --salient`) and consolidation replay priority. It is combined with any
	// existing salience by max ("highest stakes wins"), so an explicit override
	// (`claim record --salience` / `claim salience set`) is never lowered and
	// re-running is idempotent. Deterministic, no LLM; a no-op on stores without
	// decisions or a component-persisting claim repository. Off by default.
	AssignSalience bool

	// ReplayTopK, when > 0, rehearses the K most important currently-valid claims
	// during the sleep pass — prioritized experience replay (ADR 0015 §3). Claims
	// are ranked by salience × recency × surprise (high-stakes AND high-prediction-
	// error memories replay first) and the top K have their freshness bumped (a
	// re-verification). Coupled to forgetting: when ForgetBelowTrust is also set, the
	// replay set is protected from the same pass's trust-decay pruning — the
	// rehearse↔prune cycle that gives CLS its interference protection, so
	// consolidating new knowledge cannot sweep away a high-priority memory rehearsed
	// alongside it. 0 disables.
	ReplayTopK int

	// Plastic, when true, engages the two ADR-0015 adaptive-learning-rate controls on
	// the credit-assignment stage (so it only matters together with AssignCredit):
	// per-belief METAPLASTICITY (a long-stable, often-verified belief resists credit
	// churn but stays breakable by strong disconfirmation) and the global
	// NEUROMODULATORY gain (recent prediction-error volatility raises the effective
	// learning rate, a settled series lowers it). Both are bounded so trust still
	// moves at most ±CreditCap; the gain's strength is tuned by
	// MNEMOS_PLASTICITY_SENSITIVITY (0 disables just the neuromodulation half). Off by
	// default — with it off, credit assignment behaves exactly as before. See
	// [go.klarlabs.de/mnemos/internal/credit.SumForModulated].
	Plastic bool

	// DecayAssociations, when true, pulls every over-base association edge's Hebbian
	// strength (ADR 0015 §4/§5) back toward the base 1.0 during the sleep pass — the
	// consolidation complement to the `query --hebbian` co-activation write-back. An
	// edge co-activated but since unused drifts back to neutral, so strength tracks
	// RECENT use rather than a lifetime tally; a base edge is untouched and none is
	// deleted (mnemos edges are meaningful typed relationships, not prunable noise).
	// Off by default; a no-op on backends that don't persist edge strength.
	DecayAssociations bool

	// DecayInhibition, when true, pulls every claim's competitive-inhibition weight
	// (ADR 0016) back toward 0 during the sleep pass, so a retrieval-induced
	// suppression is TEMPORARY — it must be renewed by repeated winning to persist, and
	// a formerly-suppressed contradiction loser recovers its retrievability over a few
	// consolidations. Trust is never touched. Off by default; a no-op on backends that
	// don't persist confidence_components.
	DecayInhibition bool

	// Journal, when true, records what this consolidation pass did to the append-only
	// cognitive journal (ADR 0018): one pass-level entry (the full ConsolidateResult +
	// a PredictiveError snapshot — the free-energy-over-time curve) and, if credit ran,
	// one belief_trust entry per belief whose trust credit moved (before/after/delta).
	// A side record for research + constant tuning — it never changes what the pass
	// computes; with it off the write path is unchanged. A journaled pass is
	// intentionally non-idempotent (each pass appends). No-op on backends without a
	// journal. Off by default.
	Journal bool

	// ReinforcePlaybooks bends each playbook's confidence toward the observed
	// success rate of the outcomes recorded against the actions its lessons were
	// derived from — the skill-learning half of the sleep pass. Synthesize writes
	// a playbook's confidence from its lessons once; this closes the loop so real
	// outcomes reinforce or decay it over time (a playbook whose underlying
	// actions keep failing decays; one whose actions keep succeeding is
	// reinforced), turning the skill store from write-only into self-tuning. A
	// deterministic, no-LLM blend (see [ReinforcementRetention]). Off by default;
	// a no-op on backends without the skill layer or with too few outcomes.
	ReinforcePlaybooks bool

	// DryRun plans the pass without mutating — it reports what WOULD be merged
	// and forgotten so an operator (or a scheduler) can preview before applying.
	DryRun bool
}

// ConsolidateResult reports what one [Memory.Consolidate] pass did.
type ConsolidateResult struct {
	// ClaimsScanned is the number of embedded claims considered.
	ClaimsScanned int
	// DuplicateGroups is the number of near-duplicate groups found.
	DuplicateGroups int
	// DedupeTruncated is true when the dedupe scan hit its time budget
	// ([ConsolidateOptions.DedupeScanBudget]) before comparing every claim, so
	// some duplicates may remain for a later pass.
	DedupeTruncated bool
	// Merged is the number of duplicate claims collapsed into their canonical
	// (the gist) — 0 on a dry run.
	Merged int
	// TrustRefreshed is the number of claims whose trust score was recomputed
	// after the merge (evidence counts changed, so freshness/corroboration shift).
	TrustRefreshed int
	// Forgotten is the number of stale, low-trust, non-promoted claims archived
	// (excluded from default recall, valid time and history kept) — 0 unless
	// ForgetBelowTrust was set, and 0 on a dry run.
	Forgotten int
	// Refuted is the number of non-promoted claims archived because an observed
	// outcome refuted them — 0 unless ForgetRefuted was set, and 0 on a dry run.
	Refuted int
	// Validated is the number of claims freshened because their latest outcome
	// verdict confirmed them — 0 unless ReinforceValidated was set, and 0 on a dry run.
	Validated int
	// Credited is the number of beliefs whose trust was nudged by credit assignment
	// (ADR 0014) because a decision they informed had its prediction resolved — 0
	// unless AssignCredit was set, and 0 on a dry run.
	Credited int
	// SalienceTagged is the number of beliefs whose salience / stakes weight (ADR
	// 0013 §4) was derived and written from a decision's risk level or outcome
	// severity — 0 unless AssignSalience was set, and 0 on a dry run.
	SalienceTagged int
	// PlaybooksReinforced is the number of playbooks whose confidence was moved by
	// observed outcomes — 0 unless ReinforcePlaybooks was set, and 0 on a dry run.
	PlaybooksReinforced int
	// Replayed is the number of high-priority claims rehearsed (freshness bumped) —
	// 0 unless ReplayTopK was set, and 0 on a dry run.
	Replayed int
	// ReplayProtected is how many of the replayed claims were consequently shielded
	// from this pass's trust-decay forgetting (ADR 0015 §3 rehearse↔prune coupling) —
	// 0 unless both ReplayTopK and ForgetBelowTrust were set.
	ReplayProtected int
	// PlasticityGain is the global neuromodulatory gain applied to credit this pass
	// (ADR 0015 §2): 1.0 is neutral, > 1 a more-plastic (volatile) regime, < 1 a more
	// conservative one. 0 when Plastic was off (credit ran at the nominal rate).
	PlasticityGain float64
	// AssociationsDecayed is the number of over-base association edges pulled back
	// toward the base 1.0 (ADR 0015 §5) — 0 unless DecayAssociations was set, 0 on a
	// dry run, and 0 on a backend that doesn't persist edge strength.
	AssociationsDecayed int
	// InhibitionDecayed is the number of claims whose competitive-inhibition weight
	// (ADR 0016) was pulled back toward 0 — 0 unless DecayInhibition was set, 0 on a dry
	// run, and 0 on a backend that doesn't persist confidence_components.
	InhibitionDecayed int
	// LessonsSynthesized / PlaybooksSynthesized count the skills (re-)derived — 0
	// unless Synthesize was set, and 0 on a dry run.
	LessonsSynthesized   int
	PlaybooksSynthesized int
}

// SynthesizeResult reports what one [Memory.Synthesize] pass derived.
type SynthesizeResult struct {
	// LessonsDerived is the number of lessons emitted or refreshed from
	// actions-with-outcomes.
	LessonsDerived int
	// PlaybooksDerived is the number of playbooks emitted or refreshed from lessons.
	PlaybooksDerived int
}

// Hypercorrection is one metacognitive alert: a currently-valid contradiction of
// a well-established claim. Named for the hypercorrection effect — high-confidence
// errors, once caught, are corrected most strongly — it flags exactly those
// high-stakes moments where new evidence challenges an entrenched belief.
type Hypercorrection struct {
	// ContradictedClaimID / ContradictedText identify the ESTABLISHED claim being
	// challenged (the higher-trust or promoted side of the contradiction).
	ContradictedClaimID string
	ContradictedText    string
	// ContradictedTrust is that claim's trust score at detection time, and
	// ContradictedPromoted reports whether it is human-endorsed knowledge. Together
	// they rank the alert: promoted + high-trust conflicts surface first.
	ContradictedTrust    float64
	ContradictedPromoted bool
	// ChallengingClaimID / ChallengingText identify the newer claim that
	// contradicts it — the evidence prompting a re-examination.
	ChallengingClaimID string
	ChallengingText    string
	// DetectedAt is when the contradicts edge was recorded.
	DetectedAt time.Time
}

// Calibration reports how well stated confidence matches reality, computed only
// from claims that an observed outcome later validated or refuted.
type Calibration struct {
	// Samples is the number of outcome-adjudicated claims the curve is built from.
	// Small early on — the calibration is only as trustworthy as this count.
	Samples int
	// Buckets partitions those claims by stated confidence (deciles), low→high,
	// omitting empty ranges.
	Buckets []CalibrationBucket
	// ECE is the Expected Calibration Error: the sample-weighted mean gap between
	// a bucket's accuracy and its mean stated confidence. 0 = perfectly
	// calibrated; larger means confidence is a less reliable signal.
	ECE float64
	// Brier is the mean squared error of confidence against the {0,1} outcome
	// (0 best, 1 worst) — a single-number scoring of the confidence estimates.
	Brier float64
	// Sources breaks calibration down by the claim author (CreatedBy),
	// most-adjudicated first. It answers "which source is over- or under-confident?"
	// — so a chronically over-confident source can be discounted without a human
	// touching config. Empty when no claims carry a distinct author.
	Sources []SourceCalibration
}

// SourceCalibration is one author's track record: how their stated confidence has
// matched reality, over the claims of theirs an outcome later adjudicated.
type SourceCalibration struct {
	// Source is the claim author (CreatedBy) — e.g. a worker id.
	Source string
	// Samples is how many of this source's claims have an outcome verdict.
	Samples int
	// MeanConfidence / Accuracy are what this source predicted vs what happened.
	MeanConfidence float64
	Accuracy       float64
	// Gap is MeanConfidence − Accuracy: positive = over-confident (says 0.9, right
	// less often), negative = under-confident. The single number to route on.
	Gap float64
	// Brier is this source's mean squared error (0 best, 1 worst).
	Brier float64
}

// CalibrationBucket is one stated-confidence band and how claims in it fared.
type CalibrationBucket struct {
	// Lower/Upper is the confidence range [Lower, Upper) the bucket covers.
	Lower float64
	Upper float64
	// Count is the number of adjudicated claims whose stated confidence fell here.
	Count int
	// MeanConfidence is their mean stated confidence (what was predicted).
	MeanConfidence float64
	// Accuracy is the fraction that were actually borne out (what happened).
	Accuracy float64
}

// PredictiveErrorLevel is the prediction error at one level of the memory hierarchy
// (ADR 0017). Error is in [0,1] (higher = the model is more wrong at this level);
// Samples is how many data points back the estimate — 0 means the level has no signal
// yet and is excluded from the aggregate, so absence of evidence never reads as low error.
type PredictiveErrorLevel struct {
	// Level names the hierarchy tier: "outcome", "schema", "dissonance", "calibration".
	Level string `json:"level"`
	// Error is the normalized prediction error at this level, [0,1].
	Error float64 `json:"error"`
	// Samples is the number of data points the error is computed from.
	Samples int `json:"samples"`
	// Basis is a one-line human explanation of what was measured.
	Basis string `json:"basis"`
}

// PredictiveError is the hierarchical prediction-error surface (ADR 0017): per-level
// error plus a single aggregate (the free-energy proxy) and the hotspot level. It is
// the observable form of the objective predictive coding minimizes — it measures, it
// does not (yet) minimize.
type PredictiveError struct {
	// Levels is the per-level breakdown, in hierarchy order.
	Levels []PredictiveErrorLevel `json:"levels"`
	// Total is the mean error over the levels that HAVE data (Samples>0); 0 when no
	// level has any signal. The single "how wrong is the whole model right now" number.
	Total float64 `json:"total"`
	// Hotspot is the highest-error level with data — where the model is most wrong;
	// empty when no level has data.
	Hotspot string `json:"hotspot"`
	// LevelsMeasured is how many levels had data and entered Total. Zero means
	// Total is unmeasured, not perfect: 0.0 is the best value free energy can
	// take, so a caller grading Total must check this first.
	LevelsMeasured int `json:"levels_measured"`
	// Attributed is the outcome surprise attributed to each belief a decision
	// rested on (ADR 0049), largest first: where the outcome level's error
	// points. Empty when no observed prediction rests on any belief.
	Attributed []AttributedSurprise `json:"attributed,omitempty"`
}

// AttributedSurprise is the outcome prediction error attributed to one belief:
// the decisions that rested on it whose observed outcome was predicted.
type AttributedSurprise struct {
	ClaimID string `json:"claim_id"`
	// Surprise is the largest surprise among those predictions, in tolerance
	// units (1 = the edge of the confirmed band).
	Surprise float64 `json:"surprise"`
	// Predictions is how many observed predictions rest on the belief.
	Predictions int `json:"predictions"`
	// Refuted is how many of them fell outside their tolerance.
	Refuted int `json:"refuted"`
}

// HealthStatus is a brain-health verdict (ADR 0019), worst-wins across all vitals and
// pathologies.
type HealthStatus string

const (
	// HealthOK — the brain is healthy on this axis.
	HealthOK HealthStatus = "healthy"
	// HealthDegraded — a vital or pathology crossed its warning threshold.
	HealthDegraded HealthStatus = "degraded"
	// HealthUnhealthy — a vital or pathology crossed its critical threshold.
	HealthUnhealthy HealthStatus = "unhealthy"

	// HealthUnknown marks a vital with NO DATA behind it, distinct from one
	// measured and found fine.
	//
	// Reporting "healthy" for an unmeasured signal is the failure mode this
	// codebase has hit repeatedly: a skipped CI step reads as a passed one, and
	// `doctor` reporting a reachable LLM read as a working one while extraction
	// silently fell back for months. Calibration was the instance here — 0.0000
	// over ZERO adjudicated beliefs, rendered green.
	//
	// It does not roll up into the overall verdict (see worseHealth): "we did not
	// measure this" is not evidence of a problem, only the absence of evidence of
	// one. The distinction has to be visible in the row rather than buried in its
	// detail string, because the status is what anyone actually scans.
	HealthUnknown HealthStatus = "unknown"
)

// Vital is one brain-health vital sign (ADR 0019): a measured value plus its own
// OK/WARN/CRIT verdict. The impl knows each vital's direction and thresholds.
type Vital struct {
	// Name identifies the vital ("free_energy", "calibration", "dissonance",
	// "low_trust", "staleness").
	Name string `json:"name"`
	// Value is the measured quantity (see Detail for units).
	Value float64 `json:"value"`
	// Status is this vital's verdict against its thresholds.
	Status HealthStatus `json:"status"`
	// Detail is a one-line human explanation.
	Detail string `json:"detail"`
}

// Pathology is a structural-integrity finding (ADR 0019): a class of corruption/backlog
// with a count. Count 0 means the check passed.
type Pathology struct {
	// Kind identifies the pathology ("orphan_claims", "dangling_edges",
	// "stale_expectations").
	Kind string `json:"kind"`
	// Count is how many instances were found.
	Count int `json:"count"`
	// Status is the severity given the count.
	Status HealthStatus `json:"status"`
	// Detail is a one-line human explanation.
	Detail string `json:"detail"`
}

// VitalEstimate describes a vital estimated from a sample: the vital's value
// is the sample rate, and the population rate lies within ±Margin95 of it with
// 95% confidence (Wilson interval, finite-population corrected).
type VitalEstimate struct {
	SampleSize int     `json:"sample_size"`
	Population int     `json:"population"`
	Margin95   float64 `json:"margin_95"`
}

// BrainHealth is the unified brain-health report (ADR 0019): a single verdict rolling up
// the cognitive vitals and structural-integrity checks. Strictly read-only.
type BrainHealth struct {
	// Status is the overall verdict — the worst of every vital and pathology.
	Status HealthStatus `json:"status"`
	// Vitals are the cognitive vital signs (free-energy, calibration, dissonance,
	// low-trust, staleness).
	Vitals []Vital `json:"vitals"`
	// Pathologies are the structural-integrity findings (orphans, dangling edges,
	// stale-expectation backlog).
	Pathologies []Pathology `json:"pathologies"`
	// Mode is HealthModeExact when every vital was computed over every belief,
	// HealthModeSampled when the per-belief rate vitals were estimated.
	Mode string `json:"mode"`
	// Estimates holds, for each sampled vital by name, how it was estimated.
	// Empty in exact mode. Counts (beliefs, orphans, dangling edges,
	// contradictions) are never estimated.
	Estimates map[string]VitalEstimate `json:"estimates,omitempty"`
	// At is when the report was computed.
	At time.Time `json:"at"`
	// ModelVersion names the health model the report was graded under: the
	// vitals' definitions and thresholds ([HealthModelVersion]). A journal
	// series of snapshots can then tell a change of rules from a change of the
	// brain (#389). Empty in snapshots written before it existed.
	ModelVersion string `json:"model_version,omitempty"`
}

// SignalQuery selects which temporal signals [Memory.Signals] returns.
type SignalQuery struct {
	// RunID selects the run (Chronos scope) to read signals for. Empty means
	// the default run — the scope unscoped events (the common case) land in.
	RunID string

	// MinConfidence drops signals below the threshold; 0 keeps all.
	MinConfidence float64

	// Limit caps the number of signals returned. 0 means no cap.
	Limit int
}

// Memory is the public API of the Mnemos evidence layer. Implementations
// are returned by [New].
//
// # Concurrency
//
// A single Memory is safe for concurrent use. Multiple goroutines may
// call Remember, RememberClaim, RememberEvent, Recall, and Timeline at
// the same time; each write runs as its own governed kernel session with
// its own evidence chain, so concurrent writes never corrupt one
// another's audit trail. [Memory.LastWriteSession] reflects whichever
// write finished last — when several writes race, the one that completes
// last wins the slot, so callers that must correlate a specific write
// should read LastWriteSession immediately after that write returns
// rather than relying on it across concurrent calls. The cumulative
// token budget (see [WithTokenBudget]) is accounted atomically across
// concurrent writers.
type Memory interface {
	// Remember stores an item of knowledge. Extraction runs the item
	// through the configured pipeline (rule-based in passive mode,
	// LLM-augmented when a [TextGenerator] is configured) and persists
	// any derived claims with full evidence links back to the source
	// event.
	Remember(ctx context.Context, item Item) error

	// RememberClaim stores a pre-built claim directly, without running
	// extraction. Use this when an agent runtime has already derived a
	// structured assertion (with its own model, parsed structured data,
	// etc.) and wants Mnemos to persist it verbatim. Linked source
	// events (referenced via [ClaimItem.EventIDs]) must already exist
	// in the event store — add them with [Memory.RememberEvent] first
	// when they're new.
	//
	// Claims require evidence: a ClaimItem with no (non-blank) EventIDs
	// is rejected before any write runs, and nothing is persisted.
	//
	// Returns the id of the claim that holds the belief, so the caller can
	// reference it in future relationship edges or evidence links: the new
	// claim's id, or — when the brain already held the belief — the existing
	// claim's id (see [Memory.RememberClaimDetailed]).
	RememberClaim(ctx context.Context, claim ClaimItem) (string, error)

	// RememberClaimWithEvidence is a convenience over RememberEvent +
	// RememberClaim for the common case where evidence is a set of plain
	// strings (source references — commit shas, urls, metric ids) rather
	// than pre-stored event ids. It records one "observation" event per
	// non-blank evidence string at validFrom, then stores a "fact" claim
	// linking them, and returns the claim id. The fail-closed rule still
	// holds: at least one non-blank evidence string is required, else it
	// returns an error and persists nothing. validFrom defaults to now
	// when zero.
	RememberClaimWithEvidence(ctx context.Context, text string, evidence []string, validFrom time.Time) (string, error)

	// RememberClaimDetailed is [Memory.RememberClaim] reporting whether the
	// brain already held the belief. A claim whose text (normalised), scope
	// and audience match a live belief is a restatement: its evidence links to
	// the held belief, no second claim is written, and the held belief's id is
	// returned with Known set. Evidence from an origin the belief already has
	// (the same capture session, or the same content) is not linked again, so
	// repetition never raises trust. The restatement's other fields
	// (confidence, type, lifecycle, salience) do not overwrite the held
	// belief. A claim with ValidUntil set is history and is always stored as
	// its own row.
	RememberClaimDetailed(ctx context.Context, claim ClaimItem) (RememberedClaim, error)

	// RememberClaimWithEvidenceDetailed is [Memory.RememberClaimWithEvidence]
	// reporting whether the brain already held the belief, with the folding
	// rules of [Memory.RememberClaimDetailed].
	RememberClaimWithEvidenceDetailed(ctx context.Context, text string, evidence []string, validFrom time.Time) (RememberedClaim, error)

	// SetClaimLifecycle transitions an existing claim's promotion state
	// ([ClaimLifecycleCandidate] / [ClaimLifecyclePromoted] /
	// [ClaimLifecycleSuperseded], or empty). It is the in-place counterpart
	// to setting [ClaimItem.Lifecycle] on write: the verb a human-gated
	// promotion flow uses to move a candidate to promoted, or to supersede a
	// promoted claim. Runs through the governed write path like every other
	// mutation. Returns an error when claimID does not exist or when the
	// lifecycle value is not recognised (empty is allowed). mnemos enforces
	// no transition ordering — it records the state the caller asserts.
	SetClaimLifecycle(ctx context.Context, claimID string, lifecycle ClaimLifecycle) error

	// RetractEvent withdraws a stored event as evidence (ADR 0037) and
	// returns the impact report. The event row is immutable and stays; the
	// retraction is recorded once, append-only, with reason and the
	// Memory's actor. A claim with no other live evidence is deprecated; a
	// claim with other evidence loses the link and is rescored; relationships,
	// decisions and outcome edges touching a retracted claim are listed, never
	// rewritten. Retracting an already retracted event writes nothing and
	// returns the stored record with AlreadyRetracted set. Returns an error
	// wrapping [ErrEventNotFound] when eventID does not exist. It is the same
	// operation as `mnemos retract-event`, the retract_episode MCP tool, REST
	// POST /v1/episodes/{id}/retract and the gRPC RetractEpisode RPC.
	RetractEvent(ctx context.Context, eventID, reason string) (EventRetraction, error)

	// UnretractEvent clears an event's retraction (ADR 0037 §8): the event
	// counts as evidence again. Nothing is deleted; the un-retraction is
	// recorded next to the retraction with reason and the Memory's actor.
	// Claims the retraction deprecated return to their earlier status unless
	// something else changed them since (those are reported as skipped, with
	// the reason); claims it rescored get the event back as evidence and are
	// rescored. Repeating it writes nothing and returns the stored record with
	// AlreadyUnretracted set. Returns an error wrapping [ErrEventNotFound]
	// when eventID does not exist and [ErrNotRetracted] when it was never
	// retracted. It is the same operation as `mnemos unretract-event`, the
	// unretract_episode MCP tool, REST POST /v1/episodes/{id}/unretract and
	// the gRPC UnretractEpisode RPC.
	UnretractEvent(ctx context.Context, eventID, reason string) (EventUnretraction, error)

	// EventDependencies lists eventID's source dependencies (ADR 0038): the
	// events it cites, copies or derives from, the events that depend on it,
	// and its citations that named no stored event yet. includeRemoved also
	// returns dependencies removed by hand, with who removed them and when.
	// Returns an error wrapping [ErrEventNotFound] when eventID does not
	// exist. It is the same read as `mnemos dependencies`, the
	// episode_dependencies MCP tool, REST GET /v1/episodes/{id}/dependencies
	// and the gRPC ListEpisodeDependencies RPC.
	EventDependencies(ctx context.Context, eventID string, includeRemoved bool) (EventDependencies, error)

	// DeclareEventDependency records by hand that eventID depends on
	// dependsOn (kind is cites, copies or derived_from; note is an optional
	// justification of at most 512 characters), with the Memory's actor, and
	// rescores the claims eventID evidences: a dependent event is not counted
	// as an independent source. It never retracts anything; the result says
	// whether dependsOn is retracted, in which case retracting it again would
	// now reach eventID's claims. Declaring a pair whose dependency was
	// removed revives it. Returns an error wrapping [ErrEventNotFound] when
	// either event does not exist, [ErrDependencyExists] when the pair already
	// has a live dependency and [ErrInvalidDependency] for a bad kind, note or
	// pair. It is the same operation as `mnemos dependencies --declare`, the
	// declare_episode_dependency MCP tool, REST POST
	// /v1/episodes/{id}/dependencies and the gRPC DeclareEpisodeDependency RPC.
	DeclareEventDependency(ctx context.Context, eventID, dependsOn, kind, note string) (EventDependencyChange, error)

	// RemoveEventDependency marks eventID's dependency on dependsOn removed,
	// with the Memory's actor and reason (optional, at most 512 characters),
	// and rescores the claims eventID evidences. The row is kept, so
	// detecting the same citation again does not bring it back; only
	// DeclareEventDependency does, and a revival keeps this removal in the
	// pair's edit history. It never un-retracts anything. Returns an error
	// wrapping [ErrDependencyNotFound] when the pair has no live dependency,
	// and [ErrInvalidDependency] for an over-long reason. It is the same operation as `mnemos dependencies
	// --remove`, the remove_episode_dependency MCP tool, REST DELETE
	// /v1/episodes/{id}/dependencies/{depends_on} and the gRPC
	// RemoveEpisodeDependency RPC.
	RemoveEventDependency(ctx context.Context, eventID, dependsOn, reason string) (EventDependencyChange, error)

	// DeprecateClaim marks a claim deprecated, recording reason (or a default)
	// and the Memory's actor on the status transition; the claim, its evidence
	// and its history stay readable. It is the memory_deprecate / forget MCP
	// tools, REST POST /v1/beliefs/{id}/deprecate and the gRPC DeprecateBelief
	// RPC. Errors wrap [ErrClaimNotFound] or [ErrInvalidArgument].
	DeprecateClaim(ctx context.Context, claimID, reason string) (ClaimStatusChange, error)

	// RestoreClaim brings a retired claim back: the undo of DeprecateClaim
	// (and of MCP forget) and of a closed valid time. A deprecated claim
	// returns to the status it held before; a closed valid time is opened
	// again; both are recorded with reason. A claim that is already live is
	// returned unchanged. When another live claim already holds the same
	// belief (it was learned again), nothing is written and HeldBy names it.
	// It is the restore MCP tool, REST POST /v1/beliefs/{id}/restore and the
	// gRPC RestoreBelief RPC. Errors wrap [ErrClaimNotFound], or
	// [ErrInvalidArgument] for a merged claim, whose belief lives on in the
	// claim it was merged into.
	RestoreClaim(ctx context.Context, claimID, reason string) (ClaimRestoration, error)

	// UpdateClaim rewrites a claim's text, and its confidence when confidence
	// > 0, recording reason on the change. It is the update MCP tool, REST
	// POST /v1/beliefs/{id}/update and the gRPC UpdateBelief RPC.
	UpdateClaim(ctx context.Context, claimID, text string, confidence float64, reason string) (ClaimRevision, error)

	// ResolveContradiction settles two contradicting claims: the winner
	// becomes resolved, the loser deprecated, both transitions carrying
	// reason. It is the memory_resolve_dissonance MCP tool, REST POST
	// /v1/beliefs/{id}/resolve and the gRPC ResolveDissonance RPC.
	ResolveContradiction(ctx context.Context, winnerID, loserID, reason string) error

	// EscalateClaim records that the caller cannot settle a claim alone and
	// asks for a human decision. It returns the escalation and writes nothing.
	// It is the memory_escalate MCP tool, REST POST /v1/beliefs/{id}/escalate
	// and the gRPC EscalateBelief RPC.
	EscalateClaim(ctx context.Context, claimID, reason string) (ClaimEscalation, error)

	// VerifyClaim re-verifies a claim against fresh evidence: last_verified
	// and verify_count move, last_confirmed is stamped, and trust follows. It
	// returns the verification instant. It is the memory_promote MCP tool,
	// REST POST /v1/beliefs/{id}/verify and the gRPC VerifyBelief RPC.
	VerifyClaim(ctx context.Context, claimID string) (time.Time, error)

	// RecordFeedback records whether a recalled claim was useful. A helpful
	// vote resets the negative streak; an unhelpful one extends it, decays
	// confidence, and contests an active claim at the threshold
	// (MNEMOS_FEEDBACK_DECAY, MNEMOS_FEEDBACK_CONTEST_THRESHOLD). It is the
	// record_feedback MCP tool, REST POST /v1/beliefs/{id}/feedback and the
	// gRPC RecordBeliefFeedback RPC.
	RecordFeedback(ctx context.Context, claimID string, helpful bool, note string) (FeedbackResult, error)

	// ClaimProvenance explains how a claim's trust score was computed. It is
	// REST GET /v1/beliefs/{id}/provenance, the belief_provenance MCP tool
	// and the gRPC BeliefProvenance RPC.
	ClaimProvenance(ctx context.Context, claimID string) (ClaimProvenance, error)

	// ClaimHistory returns a claim's version chain newest first (empty for a
	// claim with no recorded versions). It is REST GET
	// /v1/beliefs/{id}/history, the belief_history MCP tool and the gRPC
	// BeliefHistory RPC.
	ClaimHistory(ctx context.Context, claimID string) ([]ClaimVersion, error)

	// RecordDecision persists an agent decision (belief -> plan -> outcome
	// audit record) through the governed write path and returns its id.
	// Statement is required; RiskLevel defaults to "medium" when empty.
	RecordDecision(ctx context.Context, d Decision) (string, error)

	// GetDecision returns the decision with the given id, or a not-found error.
	GetDecision(ctx context.Context, id string) (Decision, error)

	// DecisionHistory returns every state the decision has had, oldest first and
	// the current one last, with who made each change and when (ADR 0052). An
	// unknown id is a not-found error.
	DecisionHistory(ctx context.Context, id string) ([]DecisionVersion, error)

	// LinkDecision links a stored decision to references in the form
	// "kind=ref", such as "pull_request=owner/repo#12". Nothing is linked when
	// one of them is refused; one that is already there changes nothing.
	LinkDecision(ctx context.Context, id string, refs ...string) error

	// UnlinkDecision takes a reference away. [Memory.DecisionReferenceHistory]
	// keeps that it was there.
	UnlinkDecision(ctx context.Context, id, ref string) error

	// DecisionReferenceHistory returns every change to a decision's references,
	// oldest first.
	DecisionReferenceHistory(ctx context.Context, id string) ([]DecisionReferenceChange, error)

	// ListDecisionsByReference returns the decisions linked to ref: "kind=ref",
	// or "owner/repo#number" for a task or a pull request. A suggestion that
	// nobody confirmed counts only when suggested is true.
	ListDecisionsByReference(ctx context.Context, ref string, suggested bool, limit int) ([]Decision, error)

	// ListDecisions returns recorded decisions (capped at limit; 0 = no cap) —
	// the read side of the decision audit trail.
	ListDecisions(ctx context.Context, limit int) ([]Decision, error)

	// ListOverdueDecisions returns the decisions whose expected outcome should
	// be known by now and is not: the horizon has passed, and there is neither
	// an observed value nor an outcome (capped at limit; 0 = no cap). Returns
	// [ErrExpectationsUnsupported] on a backend without expectations, because
	// an empty list would say that nothing is overdue.
	ListOverdueDecisions(ctx context.Context, limit int) ([]Decision, error)

	// ListActions returns recorded actions, optionally by subject and/or run.
	// Wraps [ErrSkillsUnsupported] on a backend without the action layer.
	// Same records as REST GET /v1/actions, gRPC ListActions and the
	// list_actions MCP tool (internal/skills).
	ListActions(ctx context.Context, q ActionQuery) ([]Action, error)

	// ListOutcomes returns recorded outcomes, optionally for one action.
	// Same records as REST GET /v1/outcomes, gRPC ListOutcomes and the
	// list_outcomes MCP tool.
	ListOutcomes(ctx context.Context, q OutcomeQuery) ([]Outcome, error)

	// ListLessons returns this store's lessons ("schemas" on the wire),
	// optionally by service and/or trigger. Same records as REST GET
	// /v1/tenant-schemas, gRPC ListSchemas and the query_schemas MCP tool.
	ListLessons(ctx context.Context, q LessonQuery) ([]Lesson, error)

	// ListPlaybooks returns this store's playbooks ("reflexes" on the wire),
	// optionally by trigger and/or service. Same records as REST GET
	// /v1/reflexes, gRPC ListReflexes and the query_reflex MCP tool.
	ListPlaybooks(ctx context.Context, q PlaybookQuery) ([]Playbook, error)

	// ListGlobalSchemas returns the schemas promoted to the shared global
	// tier (ADR 0011/0012), optionally by status. Wraps
	// [ErrSkillsUnsupported] on a backend without the promoted-schema store.
	// Same records as REST GET /v1/schemas, gRPC ListGlobalSchemas and the
	// list_global_schemas MCP tool.
	ListGlobalSchemas(ctx context.Context, q GlobalSchemaQuery) ([]GlobalSchema, error)

	// OpenIncident records an incident through the governed write path and
	// returns it as stored. Wraps [ErrInvalidIncident] for a blank title or
	// unknown severity. Every backend stores incidents. Same operation as REST POST /v1/incidents, gRPC
	// OpenIncident and the open_incident MCP tool (internal/incident).
	OpenIncident(ctx context.Context, item IncidentItem) (Incident, error)

	// ListIncidents returns incidents, optionally by severity and/or status.
	ListIncidents(ctx context.Context, q IncidentQuery) ([]Incident, error)

	// GetIncident returns one incident; wraps [ErrIncidentNotFound] for an
	// unknown id.
	GetIncident(ctx context.Context, id string) (Incident, error)

	// ResolveIncident marks an incident resolved through the governed write
	// path and returns it as stored; wraps [ErrIncidentNotFound] (writing
	// nothing) for an unknown id.
	ResolveIncident(ctx context.Context, id string) (Incident, error)

	// WhyWereWeWrong is the post-incident analysis: the incident, its
	// root-cause claim's provenance, and the decisions linked to it. Wraps
	// [ErrIncidentNotFound] for an unknown id.
	WhyWereWeWrong(ctx context.Context, incidentID string) (IncidentAnalysis, error)

	// Recall answers a query against the stored knowledge. The result
	// is ranked by trust score (or token overlap in passive mode when
	// no embeddings are configured) and may include claims reached by
	// graph expansion when [Query.Hops] > 0.
	Recall(ctx context.Context, q Query) ([]Result, error)

	// Passages returns the stored episode passages that best match a query,
	// ranked by BM25: the original wording, not beliefs extracted from it.
	// It complements Recall when a belief dropped the detail a question
	// asks for, or ranked past a reader's budget.
	Passages(ctx context.Context, q PassageQuery) ([]Passage, error)

	// ContextBlock renders a run's memory state as an agent-ready block —
	// top beliefs by trust, open contradictions and a footer with counts —
	// for dropping into a system prompt. The layout is the one REST
	// /v1/context and the memory_context MCP tool return.
	ContextBlock(ctx context.Context, q ContextBlockQuery) (string, error)

	// RecallWithSufficiency is Recall plus a "feeling of knowing": a
	// deterministic verdict on whether the memory Mnemos holds is strong
	// enough to answer confidently, or whether the caller should seek more
	// evidence (or abstain) rather than confabulate. The [Sufficiency]
	// carries the confidence of the best-supported recalled belief judged
	// alone, the claim count, and the Sufficient flag (that confidence at or
	// above [RecallSufficiencyFloor] with at least one claim). The []Result is
	// identical to what Recall returns.
	RecallWithSufficiency(ctx context.Context, q Query) ([]Result, Sufficiency, error)

	// RecallWithEffort recalls under an Expected-Value-of-Control budget: it
	// runs a first pass, then invests MORE retrieval breadth and depth only
	// when the caller's stakes and the uncertainty of that first pass justify
	// it (budget = stakes × (1 − confidence), see [EffortBudget]). A low-stakes
	// query stays cheap even when memory is thin; a high-stakes one widens and
	// deepens until it is grounded or the bounded ceiling is hit. stakes is a
	// [0, 1] signal the caller supplies from how much it matters that this
	// answer is right (e.g. mapped from the pending action's blast radius). The
	// escalation is a single bounded pass and non-regressive — it never returns
	// a weaker answer than the first. The [EffortReport] says what was spent.
	RecallWithEffort(ctx context.Context, q Query, stakes float64) ([]Result, Sufficiency, EffortReport, error)

	// RecallWithContext ranks a query's results with spreading activation from the
	// caller's current context (typically its working memory). The context is
	// expanded up to [ActivationHops] over the epistemic (supports/contradicts)
	// graph, and each query result connected to that context is promoted by a
	// decaying activation term — biasing retrieval toward the current train of
	// thought (coherence). An empty context, or a result set too small to reorder,
	// is exactly Recall. Deterministic and best-effort: if the spread fails, the
	// plain recall order is returned.
	RecallWithContext(ctx context.Context, q Query, context string) ([]Result, error)

	// Recombinations is the REM-like recombination detector: it finds pairs of
	// high-salience, currently-valid claims that are topically related yet NOT
	// directly connected in the epistemic graph — novel juxtapositions the waking
	// graph never made — ranked by similarity. Deterministic detection; naming the
	// emergent schema/hypothesis is left to a human or an LLM (proposals, never
	// auto-promoted).
	//
	// BOUNDED: the pair scan is capped at the most salient
	// [RecombineMaxCandidates] claims and limit at [MaxCognitiveResults]; see
	// [BoundedCognition] to learn whether an answer was truncated.
	Recombinations(ctx context.Context, limit int) ([]Recombination, error)

	// ClassifyClaim routes a candidate claim by fit to established knowledge: if the
	// store already holds sufficient knowledge on the topic it is assimilation
	// (cheap to learn, against an existing schema), otherwise novel accommodation.
	// The assimilation-vs-accommodation routing signal. Deterministic.
	ClassifyClaim(ctx context.Context, text string) (Assimilation, error)

	// Expect attaches a structured forward prediction to a claim: the value is
	// expected to be `predicted` within `tolerance` by `horizon`. One expectation
	// per claim (re-calling replaces it). Returns [ErrExpectationsUnsupported] on a
	// backend without the expectation store.
	Expect(ctx context.Context, claimID string, predicted, tolerance float64, horizon time.Time) error

	// RecordObservation reports the value that actually arrived for a claim's
	// expectation, so the next reconciliation can close it. Errors if the claim has
	// no expectation.
	RecordObservation(ctx context.Context, claimID string, observed float64) error

	// RecordDecisionObservation reports the outcome value observed for a
	// decision recorded with an [ExpectedOutcome], so the next reconciliation
	// can close it. Returns [ErrExpectationNotFound] when the decision has no
	// expectation.
	RecordDecisionObservation(ctx context.Context, decisionID string, observed float64) error

	// ReconcileExpectations closes every open expectation that has an observation:
	// it computes a surprise scalar (precision-weighted |predicted − observed|),
	// emits a validates (within tolerance) or refutes (beyond) verdict edge — so the
	// existing surprise routing (reinforce / forget) picks it up — marks the
	// expectation resolved, and returns the reconciliations. This is the mechanism
	// that mints prediction-error as a first-class signal. Deterministic.
	//
	// A decision's expectation (ADR 0049) is verdicted on the decision, and its
	// surprise revises the beliefs the decision rested on: a belief a newer
	// belief contradicts is superseded by it; otherwise every rested-on belief
	// is flagged contested until evidence decides. A confirmed decision, and a
	// belief that was only recalled, are never revised.
	ReconcileExpectations(ctx context.Context) ([]Reconciliation, error)

	// KnowledgeGaps is the curiosity / knowledge-gap detector: it scans the store
	// for its weak spots — unresolved hypotheses (predicted, never validated or
	// refuted) and contested claims (multiple live contradictions) — and ranks them
	// by expected information gain (salience × uncertainty × staleness), returning
	// the top ones as an agenda of "what to seek next". Turns memory from reactive
	// to agenda-setting: mnemos proposes, the agent disposes. Deterministic.
	//
	// BOUNDED: limit is capped at [MaxCognitiveResults]; see [BoundedCognition]
	// to learn whether an answer was truncated.
	KnowledgeGaps(ctx context.Context, limit int) ([]Gap, error)

	// RecordAction records an operational action an agent took (a deploy, a
	// rollback, a post, an investigation) — the raw material [Memory.Synthesize]
	// clusters into lessons. Returns the action id (generated when empty). A no-op-
	// safe [ErrActionsUnsupported] only on a backend without the action layer.
	RecordAction(ctx context.Context, item ActionItem) (string, error)

	// RecordActionOutcome records the observed result of a recorded action
	// (success / failure / partial), so the skill loop can learn which actions work.
	RecordActionOutcome(ctx context.Context, item OutcomeItem) error

	// Synthesize derives the skill layer from experience: it clusters the store's
	// actions-with-outcomes into lessons, then groups lessons into playbooks. Both
	// steps are idempotent (upsert by cluster), so it is safe to run on a schedule —
	// the auto-trigger that turns the skill loop from CLI-only into self-maintaining
	// (also invokable inline via [ConsolidateOptions.Synthesize]). A no-op on
	// backends without the action / lesson / playbook layer.
	Synthesize(ctx context.Context) (SynthesizeResult, error)

	// WhoKnows is the transactive "who-knows-what" directory: it ranks the workers
	// whose memory is most relevant to a query by affinity (how strongly their
	// claims cover the topic) × reliability (the mean trust of those claims), so a
	// knowledge gap routes to the right expert-memory instead of a flat search.
	// Unattributed claims are ignored; empty when no attributed claim matches.
	//
	// BOUNDED: limit is capped at [MaxCognitiveResults]; see [BoundedCognition]
	// to learn whether an answer was truncated.
	WhoKnows(ctx context.Context, query string, limit int) ([]Expert, error)

	// AnalogousClaims finds claims whose surrounding typed subgraph is structurally
	// similar to the one around claimID — retrieval by relational SHAPE
	// (Weisfeiler-Lehman fingerprinting over the epistemic graph), not content. It
	// surfaces past situations with the same causal skeleton even when the claims,
	// services, or metrics differ — "we've seen this shape before", something a
	// pure-vector store cannot do. One representative per neighbourhood, strongest
	// structural similarity first; empty when the anchor has no local structure.
	//
	// BOUNDED: the epistemic graph is loaded once (two store round trips whatever
	// the corpus size) and fingerprinting stops after [AnalogNodeBudget] node
	// visits; limit is capped at [MaxCognitiveResults]. See [BoundedCognition] to
	// learn whether an answer was truncated.
	AnalogousClaims(ctx context.Context, claimID string, limit int) ([]Analogy, error)

	// RecallIterative runs recall as a bounded retrieve↔reason fixpoint instead of a
	// single shot: it retrieves, checks coverage (the sufficiency / CRAG signal),
	// and while memory is still thin it reasons a follow-up — expanding the query
	// toward the strongest new finding and deepening a graph hop — then retrieves
	// again, accumulating results. It stops when coverage is reached, when a round
	// adds nothing new (saturation), or at maxRounds (budget; a sensible default
	// when <= 0). Returns the accumulated results (trust-ranked) and the rounds run.
	// Deterministic controller — no LLM.
	RecallIterative(ctx context.Context, q Query, maxRounds int) ([]Result, int, error)

	// RecallWithConflicts is Recall plus the "contested frontier": for each recalled
	// claim, any currently-valid claim that CONTRADICTS it over the epistemic graph.
	// So a recall carries its own live counter-evidence — the caller sees that a
	// claim is disputed, and by what, before relying on it. Only unresolved
	// contradictions surface (the contradicting claim must be valid and not
	// superseded). The []Result is exactly what Recall returns; deterministic,
	// best-effort (a graph-read failure yields the results with no conflicts).
	RecallWithConflicts(ctx context.Context, q Query) ([]Result, []Conflict, error)

	// Blocks returns an owner's working-memory blocks (its "core memory":
	// bounded, labeled, mutable text), label-ordered. An owner with none gets an
	// empty slice. Returns [ErrBlocksUnsupported] on a backend without the block
	// store. Reading blocks is how a caller always-loads them ahead of retrieval.
	Blocks(ctx context.Context, owner string) ([]Block, error)

	// SetBlock replaces (or creates) an owner's block under label. The value must
	// fit [WorkingMemoryBlockLimit] — working memory is bounded on purpose; an
	// over-limit value is [ErrBlockTooLarge]. An empty value deletes the block.
	SetBlock(ctx context.Context, owner, label, value string) error

	// AppendBlock appends text to an owner's block, keeping it within
	// [WorkingMemoryBlockLimit] by evicting the OLDEST lines when it would
	// overflow (the size cap IS the attention budget). Creates the block if absent.
	AppendBlock(ctx context.Context, owner, label, text string) error

	// Get returns the stored claim with the given id. It is the stable
	// exact-lookup read on the API surface. Returns a non-nil error when
	// no claim with that id exists.
	Get(ctx context.Context, claimID string) (Claim, error)

	// Scan returns the claims whose valid-time interval overlaps the
	// window described by the [ScanQuery], ordered by ValidFrom. It is the
	// stable time-range read on the API surface, complementing the
	// similarity-ranked [Memory.Recall] and the exact [Memory.Get].
	//
	// BOUNDED: [ScanQuery.Limit] is capped at [ScanMaxResults], and a zero Limit
	// means that cap rather than "the whole brain". See [BoundedCognition] to
	// learn whether an answer was truncated.
	Scan(ctx context.Context, q ScanQuery) ([]Claim, error)

	// RememberEvent stores a temporal event. The event is appended to
	// the Mnemos event log and forwarded to the bundled Chronos engine
	// for pattern detection. Events with the same ID are idempotent.
	RememberEvent(ctx context.Context, e Event) error

	// Timeline returns events matching the query in chronological order.
	// Source events live in Mnemos; signals derived by Chronos are
	// surfaced as additional events with [Event.Type] reflecting the
	// detected pattern.
	Timeline(ctx context.Context, q TimelineQuery) ([]Event, error)

	// ListEvents returns stored events newest first (by timestamp, then id),
	// optionally confined to one run and paged by Limit/Offset. It is the
	// browse REST GET /v1/episodes, the gRPC ListEpisodes RPC and the
	// list_episodes MCP tool serve; [Memory.Timeline] is the chronological,
	// type-filtered view.
	ListEvents(ctx context.Context, q EventListQuery) ([]Event, error)

	// Signals returns the temporal patterns the bundled Chronos engine detects
	// over a run's event series — trend / spike / stall / anomaly and the like
	// (see [Signal]). It is the perception counterpart to Recall: "what is
	// changing?" rather than "what do we know?". Returns no signals (nil, nil)
	// when Chronos is not wired or nothing notable was detected — callers treat
	// an empty result as "all quiet", never an error. Unlike the write methods
	// it does not go through the governance kernel: signals are derived, not
	// stored user assertions.
	Signals(ctx context.Context, q SignalQuery) ([]Signal, error)

	// Consolidate runs a maintenance "sleep" pass over the semantic layer: it
	// finds near-duplicate claims (by embedding similarity) and collapses each
	// group into one canonical claim — repointing the duplicates' evidence onto
	// the survivor (nothing is lost) — then recomputes trust so the freshly
	// merged evidence counts are reflected. This is the gist-extraction /
	// renormalisation the brain does offline: many overlapping traces become one
	// consolidated memory, keeping recall sharp and the store from bloating.
	//
	// It mutates derived structure, not user assertions, so it is a maintenance
	// operation (run it off the hot path, on a schedule). DryRun previews the
	// plan without changing anything. Idempotent — a second pass with nothing new
	// to merge is a no-op.
	Consolidate(ctx context.Context, opts ConsolidateOptions) (ConsolidateResult, error)

	// Hypercorrections surfaces the metacognitive alerts: currently-valid
	// contradictions where the challenged claim is well-established (high trust or
	// human-promoted). When new evidence contradicts a belief the store was
	// confident in, that is the epistemic event most worth a human's attention —
	// either the established belief is now wrong and must be updated, or the new
	// claim is suspect. Results are ordered most-established-first, so the caller
	// can route the highest-stakes conflicts to the front of the curation queue.
	// It reads the epistemic graph (contradicts edges, populated on write); a
	// contradiction of a low-trust, unvetted claim is not an alert and is omitted.
	//
	// BOUNDED: returns the first [HypercorrectionDefaultLimit] alerts. See
	// [BoundedCognition] for a different page size, the true alert count, and
	// whether an answer was truncated.
	Hypercorrections(ctx context.Context) ([]Hypercorrection, error)

	// Calibration measures whether stated confidence is itself trustworthy — the
	// accuracy half of metacognition. It groups every claim that was later BORNE
	// OUT or REFUTED by an observed outcome (a validates / refutes edge, minted
	// when a decision's outcome is attached) into stated-confidence buckets, and
	// compares the predicted confidence in each bucket to how often those claims
	// actually turned out right. A well-calibrated store's 0.9-confidence claims
	// are right about 90% of the time; a gap means confidence is over- or
	// under-stated. Only outcome-adjudicated claims count, so Samples is small
	// until outcomes accumulate — read it before trusting the curve. Pure read.
	Calibration(ctx context.Context) (Calibration, error)

	// PredictiveError reports the brain's prediction error at each level of the
	// memory hierarchy and a single aggregate (ADR 0017) — the observable form of the
	// free-energy objective predictive coding minimizes. It unifies four signals that
	// already exist but are siloed (outcome surprise, schema surprise, active
	// dissonance, calibration error) into one "where is my model most wrong?" view.
	// Strictly read-only; a level with no data is omitted from the total so sparse
	// evidence never reads as a well-predicted model.
	PredictiveError(ctx context.Context) (PredictiveError, error)

	// BrainHealth reports whether the brain is healthy (ADR 0019): a single verdict
	// rolling up the cognitive vitals (free-energy, calibration, dissonance, low-trust,
	// staleness) and structural-integrity checks (orphan beliefs, dangling edges,
	// stale-expectation backlog). Strictly read-only. On a brain larger than 50k
	// live beliefs the per-belief rate vitals (low_trust, staleness, trust_decay)
	// are estimated from a fixed sample and reported in BrainHealth.Estimates;
	// counts stay exact. Use BrainHealthFull for an exact scan at any size.
	BrainHealth(ctx context.Context) (BrainHealth, error)

	// BrainHealthFull is BrainHealth computed exactly over every belief. It
	// scans the whole brain: seconds at 1M beliefs, longer on a cold cache.
	BrainHealthFull(ctx context.Context) (BrainHealth, error)

	// SnapshotHealth computes [BrainHealth] and records it to the cognitive journal as a
	// `health` entry (ADR 0019 + 0018), so vital signs become a queryable time series.
	// Returns the computed health. A no-op record on backends without a journal.
	SnapshotHealth(ctx context.Context) (BrainHealth, error)

	// Metrics reports the knowledge-base counts: runs, events, claims
	// (and how many are contested), relationships (and how many contradict)
	// and embeddings. Strictly read-only.
	Metrics(ctx context.Context) (Metrics, error)

	// LastWriteSession returns the governance session recorded by the
	// most recent write (Remember, RememberClaim, or RememberEvent) on
	// this Memory. Every write routes through an in-process axi-go
	// kernel; the returned [WriteSession] exposes the write's
	// tamper-evident evidence chain and a verifier.
	//
	// Returns nil before any write has been performed. The session
	// reflects the last write across all three write methods; callers
	// that need to correlate a specific write should read this
	// immediately after that call.
	LastWriteSession() WriteSession

	// Info reports this Memory's runtime configuration — which storage
	// backend and namespace it opened, the operating mode, the embedder,
	// and the actor id stamped on writes. Operators use it to confirm a
	// deployment is backed and isolated as intended (e.g. that recall is
	// semantic rather than lexical, or that the tenant namespace is set).
	Info() Info

	// Tenant returns a view of this Memory scoped to a single tenant WITHIN the
	// same namespace: reads only see, and writes only produce, that tenant's
	// rows. Isolation is default-deny, enforced at the database (Postgres
	// row-level security keyed on a per-connection tenant GUC), so a forgotten
	// filter cannot leak across tenants. The returned Memory owns its own storage
	// handle — Close it independently.
	//
	// Only the Postgres backend enforces tenant isolation today; on any other
	// backend Tenant returns an error rather than silently sharing data
	// (fail-closed). See ADR 0007.
	Tenant(id string) (Memory, error)

	// Close releases the underlying storage handle. Safe to call more
	// than once. Returns the first error encountered.
	Close() error
}

// Info describes a [Memory]'s runtime configuration, returned by
// [Memory.Info]. Every field is derived at construction and never
// changes for the life of the Memory.
type Info struct {
	// Backend is the storage scheme in use: "postgres", "sqlite",
	// "libsql", "mysql", or "memory".
	Backend string
	// Namespace is the tenant/namespace the store opened — a Postgres
	// schema, a SQLite file suffix, etc. "mnemos" when unset.
	Namespace string
	// Mode is the operating mode: "passive", "shared", or "enhanced".
	Mode string
	// Embedder names the embedding source: "none" (lexical recall only),
	// "shared" (a caller-supplied embedder), "enhanced" (a model built
	// from ProviderConfig), or "custom".
	Embedder string
	// Actor is the id stamped onto every governed write.
	Actor string
}

// Store is the spec's name for the stable, embeddable core API. It is a
// type alias for [Memory] — mnemos keeps the richer Memory surface
// (Remember / RememberClaim / RememberEvent / Recall / Get / Scan /
// Timeline / LastWriteSession) as its single source of truth, and Store
// exists so spec-facing code and the delivery adapters (mcp / http / cli)
// can refer to the core port by its spec name. The spec's mandated
// capabilities — Assert (Remember/RememberClaim), Recall, Get, Scan,
// LastWriteSession, evidence-required writes, and the bitemporal
// RecordedAsOf axis — are all present on this surface.
type Store = Memory
