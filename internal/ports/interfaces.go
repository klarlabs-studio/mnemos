package ports

import (
	"context"
	"errors"
	"time"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/page"
	"go.klarlabs.de/mnemos/internal/relate"
)

// ErrVectorSearchUnavailable is returned by an EventVectorSearcher
// implementation whose backend cannot serve a native vector search — the
// pgvector `vector` type is not installed, or the accelerator column has
// not been provisioned. Callers treat it as a soft signal to fall back to
// the in-Go cosine / token-overlap ranking path, NOT as a hard failure.
var ErrVectorSearchUnavailable = errors.New("mnemos: native vector search unavailable")

// EventRepository persists and retrieves domain events.
type EventRepository interface {
	Append(ctx context.Context, event domain.Event) error
	GetByID(ctx context.Context, id string) (domain.Event, error)
	ListByIDs(ctx context.Context, ids []string) ([]domain.Event, error)
	ListAll(ctx context.Context) ([]domain.Event, error)
	ListByRunID(ctx context.Context, runID string) ([]domain.Event, error)

	// CountAll returns the total number of events stored. Used by the
	// federation push/pull path to compute "newly inserted" deltas
	// without a per-row RowsAffected probe.
	CountAll(ctx context.Context) (int64, error)

	// DeleteByID removes the event with the given id. Idempotent —
	// deleting a non-existent event is a no-op. The caller is
	// responsible for cleaning up dependent rows (claim_evidence
	// links, claim cascade, embeddings) — DeleteByID does not
	// reach across repository boundaries.
	DeleteByID(ctx context.Context, id string) error

	// DeleteAll wipes every event row. Used by `mnemos reset`.
	// Foreign-key-dependent rows (claim_evidence) must be cleaned
	// up by the caller first; on backends that enforce FKs this
	// will error otherwise.
	DeleteAll(ctx context.Context) error
}

// EventSourceLister is an optional EventRepository capability: list the events
// ingested from one file, matched on the `input_source_path` metadata key that
// file ingestion stamps (internal/ingest, parser.Normalizer). watch_file uses it
// to find the events of a file's previous version when the file changes or
// disappears (ADR 0037). Every shipped backend implements it.
type EventSourceLister interface {
	ListBySourcePath(ctx context.Context, path string) ([]domain.Event, error)
	// ListBySourceInputIDs returns the events whose source_input_id equals one
	// of ids exactly, oldest first. Source-dependence detection (ADR 0038)
	// resolves a citation to the episodes of the source it names.
	ListBySourceInputIDs(ctx context.Context, ids []string) ([]domain.Event, error)
}

// ClaimRepository persists and retrieves extracted claims.
//
// The interface is the union of methods callers across cmd/mnemos and
// internal/pipeline reach for. Optional capabilities (full-text search,
// trust scoring) are factored into separate interfaces below so a
// backend that lacks them is still a valid ClaimRepository.
type ClaimRepository interface {
	Upsert(ctx context.Context, claims []domain.Claim) error
	UpsertWithReason(ctx context.Context, claims []domain.Claim, reason string) error
	UpsertWithReasonAs(ctx context.Context, claims []domain.Claim, reason, changedBy string) error
	// UpsertAssertingStatusAs is UpsertWithReasonAs for a write whose
	// purpose is to set each claim's status: a deliberate act by changedBy
	// (memory_deprecate, forget, resolving a contradiction). It records a
	// status-history row for every claim even when the status does not
	// change, a row with from_status == to_status, so whoever last decided
	// a belief's status is visible (ADR 0037 §8). Ordinary writes (ingest,
	// backfills, federation) use the other Upsert variants, which record
	// changes only, so re-ingesting a belief never adds history.
	UpsertAssertingStatusAs(ctx context.Context, claims []domain.Claim, reason, changedBy string) error
	UpsertEvidence(ctx context.Context, links []domain.ClaimEvidence) error
	ListByEventIDs(ctx context.Context, eventIDs []string) ([]domain.Claim, error)
	ListEvidenceByClaimIDs(ctx context.Context, claimIDs []string) ([]domain.ClaimEvidence, error)
	ListByIDs(ctx context.Context, claimIDs []string) ([]domain.Claim, error)
	ListAll(ctx context.Context) ([]domain.Claim, error)

	// ListLiveByTextKeys returns the live claims — valid time open, status not
	// deprecated — whose domain.ClaimTextKey is one of keys, ordered by
	// created_at then id, oldest first. It is the write path's duplicate check:
	// one indexed lookup answers "does the brain already hold this belief?",
	// where the CLI used to load every claim to answer it and the capture path
	// did not ask at all. No keys returns no claims.
	ListLiveByTextKeys(ctx context.Context, keys []string) ([]domain.Claim, error)

	// ListMergedByTextKeys returns the merge redirects — claims with a
	// non-empty MergedInto — whose domain.ClaimTextKey is one of keys, in the
	// same order. The write path follows them so a restatement of a merged
	// belief lands on the claim that absorbed it (#387). No keys returns none.
	ListMergedByTextKeys(ctx context.Context, keys []string) ([]domain.Claim, error)

	// ListRetiredByTextKeys returns the retired claims — deprecated or with
	// valid time closed, and not merge redirects — whose domain.ClaimTextKey is
	// one of keys, in the same order. The write path links a belief it learns
	// again to the claim that held it before (#393). No keys returns none.
	ListRetiredByTextKeys(ctx context.Context, keys []string) ([]domain.Claim, error)

	// ListMergedInto returns the merge redirects pointing directly at one of
	// targetIDs — claims whose MergedInto is in targetIDs — oldest first. A
	// recorded-as-of read walks it backwards from the claim that holds a
	// merged belief's evidence now to the claims the brain held separately
	// before the merge (ADR 0036 step 2). Chains are followed by the caller,
	// one level per call. No ids returns none.
	ListMergedInto(ctx context.Context, targetIDs []string) ([]domain.Claim, error)

	// ListByTestRequirementRef returns every test_result claim sharing the
	// given TestRequirementRef, ordered by TestLastRunAt DESC then
	// CreatedAt DESC. Drives `mnemos trust --test=<ref>` and the
	// which_test_to_trust MCP tool — replaces the previous
	// ListAll-then-filter-in-Go path so the query stays O(matched rows)
	// rather than O(total claims).
	ListByTestRequirementRef(ctx context.Context, ref string) ([]domain.Claim, error)
	ListStatusHistoryByClaimID(ctx context.Context, claimID string) ([]domain.ClaimStatusTransition, error)

	// SetValidity, Archive and Unarchive each append a ValidityChange with
	// note's who and why in the same transaction as the update, and append
	// nothing when the value does not change (ADR 0034).
	SetValidity(ctx context.Context, claimID string, validTo time.Time, note domain.ChangeNote) error

	// Archive stops surfacing a claim from at (ADR 0034). Valid time and
	// status are untouched: an archived belief is still held. Unarchive
	// clears archived_at on whichever of ids are archived and returns how many
	// were. Neither creates a claim; an unknown id is ignored.
	Archive(ctx context.Context, claimID string, at time.Time, note domain.ChangeNote) error
	Unarchive(ctx context.Context, ids []string, note domain.ChangeNote) (int, error)

	// ListValidityHistory returns claimID's validity changes oldest first, or
	// every claim's when claimID is empty.
	ListValidityHistory(ctx context.Context, claimID string) ([]domain.ValidityChange, error)

	// SetLifecycle transitions an existing claim's promotion state
	// (candidate/promoted/superseded, or empty). It is the in-place
	// counterpart to writing Lifecycle on Upsert: a candidate claim a
	// human promotes, or a promoted claim a successor supersedes. Returns
	// sql.ErrNoRows-wrapped when the claim does not exist. mnemos enforces
	// no transition ordering — any value the domain recognises is allowed.
	SetLifecycle(ctx context.Context, claimID string, lifecycle domain.ClaimLifecycle) error

	// MarkVerified bumps the claim's last_verified to verifiedAt and
	// increments verify_count by one. Optional halfLifeDays > 0 also
	// rewrites the claim's per-claim freshness override; pass 0 to
	// leave whatever override was already on the row in place. Used by
	// `mnemos verify` and the MCP equivalent so re-confirming a claim
	// against fresh evidence is a single repository call.
	MarkVerified(ctx context.Context, claimID string, verifiedAt time.Time, halfLifeDays float64) error

	// MarkConfirmed records an EXPLICIT confirmation of the claim at
	// confirmedAt (ADR 0026): `verify`, or an outcome that validated it. It is
	// separate from MarkVerified because recall and replay call MarkVerified as
	// rehearsal, and only confirmation may raise trust. A zero confirmedAt
	// means now.
	MarkConfirmed(ctx context.Context, claimID string, confirmedAt time.Time) error

	// RepointEvidence moves every evidence link of fromClaimID onto
	// toClaimID (ADR 0036 §8): each of fromClaimID's links is closed (kept in
	// closed_claim_evidence with its created_at, closed now with reason
	// domain.MergeClosedReason) and toClaimID gains the episode as a link
	// recorded now, unless it already holds one, which keeps its own time.
	// Idempotent on the (claim_id, event_id) dedup key. Used by
	// pipeline.ApplySemanticDedupe.
	RepointEvidence(ctx context.Context, fromClaimID, toClaimID string) error

	// UnlinkEvidence removes the single (claimID, eventID) evidence row and
	// nothing else. Idempotent: unlinking a link that does not exist is
	// success. Used when an episode is deleted but a claim it supported
	// still has other evidence — the claim keeps standing on what is left.
	UnlinkEvidence(ctx context.Context, claimID, eventID string) error

	// CloseEvidence ends the (claimID, eventID) link at closedAt instead of
	// deleting it (ADR 0036 §8): the row leaves claim_evidence, so no live
	// read sees it, and is kept with its created_at, closedAt and note in
	// closed_claim_evidence, which only recorded-as-of reads consult.
	// Idempotent: closing a link that is not live records nothing. Used by
	// retraction (ADR 0037); UnlinkEvidence stays for destruction
	// (delete-event), which keeps no history by design.
	CloseEvidence(ctx context.Context, claimID, eventID string, closedAt time.Time, note domain.ChangeNote) error

	// ListClosedEvidenceByClaimIDs returns the closed links of claimIDs, and
	// ListClosedEvidenceByEventIDs those naming eventIDs, oldest closure
	// first. Read only by internal/recorded.
	ListClosedEvidenceByClaimIDs(ctx context.Context, claimIDs []string) ([]domain.ClosedEvidence, error)
	ListClosedEvidenceByEventIDs(ctx context.Context, eventIDs []string) ([]domain.ClosedEvidence, error)

	// DeleteCascade removes a claim and every row keyed on claim_id
	// that the claim alone owns. The canonical cascade set, which
	// every backend must clear in full for the tables it actually
	// has, is:
	//
	//	claim_evidence
	//	closed_claim_evidence (every backend)
	//	claim_status_history
	//	claim_validity_history (every backend)
	//	claim_credit_history (every backend)
	//	claim_trust_input_history (every backend)
	//	claim_versions
	//	claim_feedback
	//	claim_expectations
	//	claims (the row itself)
	//
	// "For the tables it actually has" is the whole contract: not
	// every backend declares every side table (MySQL has none of
	// versions/feedback/expectations; Postgres has expectations
	// only), but a backend that HAS one and skips it leaves a row
	// pointing at a claim that no longer exists — which is exactly
	// how the same delete came to mean different things depending on
	// the DSN. A new claim-keyed side table must be added here and to
	// every backend that declares it.
	//
	// Rows owned by ANOTHER aggregate are deliberately out of scope
	// and must be cleaned by the caller through the owning
	// repository: relationships (RelationshipRepository),
	// embeddings (EmbeddingRepository), claim_entities
	// (EntityRepository.UnlinkClaim), decision_beliefs
	// (DecisionRepository). DeleteCascade does not reach across
	// repository boundaries.
	DeleteCascade(ctx context.Context, claimID string) error

	// CountAll returns the total number of claims stored. Used by
	// federation pull (delta tracking) and metrics surfaces.
	CountAll(ctx context.Context) (int64, error)

	// ListAllEvidence returns every (claim_id, event_id) link in the
	// store. Used by federation push to dump the link table without
	// walking claims one at a time.
	ListAllEvidence(ctx context.Context) ([]domain.ClaimEvidence, error)

	// ListAllStatusHistory returns every claim_status_history row.
	// Used by `mnemos audit who` to attribute transitions to a
	// principal — filtering happens in the caller.
	ListAllStatusHistory(ctx context.Context) ([]domain.ClaimStatusTransition, error)

	// DeleteAll wipes claims plus their dependent rows (claim_evidence,
	// claim_status_history). The caller is responsible for clearing
	// rows owned by other repositories (relationships pointing at
	// claims, embeddings keyed on claim id) — DeleteAll does not
	// reach across repository boundaries.
	DeleteAll(ctx context.Context) error

	// ListIDsMissingEmbedding returns the claim ids that have no
	// row in the embeddings table for entity_type='claim'. Used by
	// `mnemos reembed` to scope the work to claims that need it.
	ListIDsMissingEmbedding(ctx context.Context) ([]string, error)
}

// TrustScorer is the optional capability to recompute and aggregate
// trust scores. Backends that don't track trust (e.g. a thin in-memory
// fixture) are still valid ClaimRepositories — callers type-assert
// before invoking these methods.
type TrustScorer interface {
	RecomputeTrust(ctx context.Context, scoring domain.TrustScoring) (int, error)
	AverageTrust(ctx context.Context) (float64, error)
	CountClaimsBelowTrust(ctx context.Context, threshold float64) (int64, error)
}

// RunCounter counts the distinct runs the stored events belong to, without
// loading the events. The session-start brief reports it on every Claude Code
// session, and listing every event to count their runs read the whole brain.
//
// Optional so a backend without it keeps working: callers fall back to
// listing the events.
type RunCounter interface {
	CountRuns(ctx context.Context) (int64, error)
}

// ScopedTrustScorer is the optional capability to recompute trust for a
// bounded set of claims rather than the whole store.
//
// Trust is a function of a claim's own confidence, its evidence count and its
// most recent evidence, so a write can only change the trust of claims it
// touched: the claims it wrote, plus any claim it attached evidence to.
// Recomputing everything on every write made the cost of a write grow with the
// size of the brain — on an 11k-claim store every capture rewrote every row,
// and under -race that eventually blew the governed-write budget outright.
//
// Optional so a backend that cannot scope the query keeps working: callers
// fall back to the full [TrustScorer.RecomputeTrust].
type ScopedTrustScorer interface {
	RecomputeTrustForClaims(ctx context.Context, claimIDs []string, scoring domain.TrustScoring) (int, error)
}

// TrustInputLister is the optional capability to read the canonical trust
// inputs (ADR 0026) without writing anything: the same per-claim aggregate a
// recompute scores, assembled by the same code. Consumers that need trust at an
// instant other than when it was stored — brain health projecting decay
// forward, float-back gating at "now" — call trust.At on these inputs instead
// of reimplementing the formula from raw rows, which is how the subsystems
// drifted apart in the first place. Empty claimIDs means every claim.
type TrustInputLister interface {
	ListTrustInputs(ctx context.Context, claimIDs []string) (map[string]domain.TrustInput, error)
}

// BeliefCreditWriter is the optional capability to persist an attributed
// belief-credit update produced by credit assignment (ADR 0014): a claim's
// confidence_components audit map plus the resulting trust_score, written
// together and without the claim-version churn a full Upsert would incur.
//
// Only backends that fully round-trip confidence_components implement it (SQLite,
// and therefore local libSQL, plus the in-memory store). The credit pass
// type-asserts for it, exactly like [TrustScorer]: a backend that does not
// persist the credit audit map simply skips credit assignment rather than
// mutating trust it could not attribute — the ADR-0011 "no silent trust change"
// guardrail applied at the storage seam.
type BeliefCreditWriter interface {
	// ApplyBeliefCredit overwrites the claim's confidence_components with
	// components (nil clears the map to '{}') and sets its trust_score. Callers
	// pass the already-merged component map (non-credit entries preserved, credit
	// entries replaced) so the write is a plain assignment and re-running is
	// idempotent.
	ApplyBeliefCredit(ctx context.Context, claimID string, components map[string]float64, trustScore float64) error
}

// CreditHistoryLister is the optional capability to read the history of a
// belief's applied net credit (ADR 0036 step 3). Every backend that implements
// [BeliefCreditWriter] records a [domain.CreditChange] whenever
// ApplyBeliefCredit changes the applied credit, and implements this to read
// them back, oldest first. A recorded-as-of read uses it to recover the credit
// a belief held at T; a backend without it never applies credit through
// ApplyBeliefCredit, so its current credit is the only one there was.
type CreditHistoryLister interface {
	ListCreditHistory(ctx context.Context, claimIDs []string) ([]domain.CreditChange, error)
}

// TrustInputHistoryLister reads the history of the trust inputs a claims row
// stores itself: confidence, half_life_days and last_confirmed (ADR 0036 §7).
// Every write that changes one of them records a [domain.TrustInputChange]
// holding the values it replaced, in the same transaction, and every backend
// implements this to read them back, oldest first. A recorded-as-of read uses
// it to recover the inputs a belief held at T.
// TestTrustInputHistory_RecordsEveryWritePath fails if a backend's writer
// changes one of the columns without a row.
type TrustInputHistoryLister interface {
	ListTrustInputHistory(ctx context.Context, claimIDs []string) ([]domain.TrustInputChange, error)
}

// RecallExposureRepository records which beliefs recall showed to which agent
// session (#443), so an evidence episode that session later produces for the
// same belief can be identified as recall-seeded ([domain.RecallSeeded]).
// Every claim repository implements it. No trust aggregate reads the rows yet:
// whether seeded episodes should stop corroborating is still to be measured. Recording an exposure the store already holds for that
// (session, belief) keeps the first one, so the earliest exposure decides.
type RecallExposureRepository interface {
	RecordRecallExposures(ctx context.Context, exposures []domain.RecallExposure) error
	// ListRecallExposures returns the exposures of the given beliefs, ordered
	// by session then belief. A recorded-as-of read uses it to reconstruct
	// which episodes were seeded at T.
	ListRecallExposures(ctx context.Context, claimIDs []string) ([]domain.RecallExposure, error)
}

// RelationshipRepository persists and retrieves relationships between claims.
type RelationshipRepository interface {
	Upsert(ctx context.Context, relationships []domain.Relationship) error
	ListByClaim(ctx context.Context, claimID string) ([]domain.Relationship, error)
	ListByClaimIDs(ctx context.Context, claimIDs []string) ([]domain.Relationship, error)

	// RepointEndpoint rewrites every relationship whose from_claim_id
	// or to_claim_id equals oldID so that endpoint becomes newID.
	// Self-loops created by the rewrite (newID = newID) are dropped,
	// and unique-edge conflicts collapse silently — Mnemos doesn't
	// distinguish duplicate edges. Used by ApplySemanticDedupe to
	// fold a duplicate claim's edges onto its winner.
	//
	// An edge the rewrite drops is closed, not deleted (ADR 0036 §8): it is
	// kept, with the endpoints it had, in closed_relationships with reason
	// domain.MergeClosedReason, so a recorded-as-of read before the merge
	// still sees it.
	RepointEndpoint(ctx context.Context, oldID, newID string) error

	// ListClosedByClaimIDs returns the closed edges touching claimIDs, and
	// ListAllClosed every closed edge. Read only by internal/recorded.
	ListClosedByClaimIDs(ctx context.Context, claimIDs []string) ([]domain.ClosedRelationship, error)
	ListAllClosed(ctx context.Context) ([]domain.ClosedRelationship, error)

	// DeleteByClaim removes every relationship that touches the
	// given claim (as source OR target). Used to clean up a claim's
	// edges before the claim itself is deleted, closed edges included.
	DeleteByClaim(ctx context.Context, claimID string) error

	// CountAll returns the total number of relationships stored.
	CountAll(ctx context.Context) (int64, error)

	// CountByType returns the total number of relationships with the
	// given type. Used by metrics + browse contradiction listing.
	CountByType(ctx context.Context, relType string) (int64, error)

	// ListAll returns every relationship stored, ordered by
	// created_at ascending.
	ListAll(ctx context.Context) ([]domain.Relationship, error)

	// DeleteAll wipes every relationship row.
	DeleteAll(ctx context.Context) error
}

// RelateCandidateSource is the optional capability to answer a
// relate.CandidateQuery: every stored claim q.Matches accepts, in
// relate.SortCandidates order. With it, the write path relates new claims
// against the few claims that can pair with them instead of loading the whole
// corpus on every write, and the result is identical (relate's
// TestCandidateQuery_IsExact). Without it, callers fall back to ListAll.
type RelateCandidateSource interface {
	RelateCandidates(ctx context.Context, q relate.CandidateQuery) (RelateCandidateSet, error)
}

// RelateCandidateSet is a RelateCandidateSource answer: the candidates, and
// how many tokens the query's candidate budget skipped (0 when it did not
// bind; see relate.DefaultCandidateBudget).
type RelateCandidateSet struct {
	Claims        []domain.Claim
	SkippedTokens int
}

// ErrRelateCandidatesNotReady is returned by RelateCandidates while the
// store's token index is still being built. The caller must fall back to
// ListAll: a partial index would drop candidates.
var ErrRelateCandidatesNotReady = errors.New("mnemos: relate candidate index not ready")

// ClaimPage is one page of a belief browse: at most the requested number of
// beliefs in page.Newer order, how many match the filter in all, and whether
// more follow.
type ClaimPage struct {
	Claims []domain.Claim
	Total  int
	More   bool
}

// ErrPageUnsupported is returned by a ClaimPager that cannot evaluate a
// filter exactly in the store; the caller pages in Go instead.
var ErrPageUnsupported = errors.New("mnemos: filter not pageable in this store")

// ClaimPager is the optional capability to page the belief browse in the
// store: filter, order and cut there, and read only the page. after, when set,
// is the last belief of the previous page (keyset pagination). Every
// implementation must partition the filtered set: walking the pages returns
// each matching belief exactly once.
type ClaimPager interface {
	PageClaims(ctx context.Context, f page.ClaimFilter, after *page.Key, limit int) (ClaimPage, error)
}

// Page is one page of a browse: at most the requested number of items in the
// browse's order, how many match in all, and whether more follow.
type Page[T any] struct {
	Items []T
	Total int
	More  bool
}

// EventPager pages the episode browse in the store, newest first by
// (timestamp, id), optionally within one run. after is the last episode of
// the previous page. Walking the pages returns each match exactly once.
type EventPager interface {
	PageEvents(ctx context.Context, runID string, after *page.Key, limit int) (Page[domain.Event], error)
}

// RelationshipPager pages the association browse in the store, by id
// ascending, optionally of one type. afterID is the last id of the previous
// page ("" for the first). The order is the primary key's, so paging needs no
// index beyond the one every relationship table already has.
type RelationshipPager interface {
	PageRelationships(ctx context.Context, relType string, afterID string, limit int) (Page[domain.Relationship], error)
}

// GapCandidates is what knowledge-gap detection needs from the store: every
// claim with open validity that is a hypothesis or the endpoint of at least
// the threshold of contradiction edges, its contradiction-edge and evidence
// counts, and how many open-validity claims there are in all.
type GapCandidates struct {
	Claims         []domain.Claim
	Contradictions map[string]int
	Evidence       map[string]int
	OpenClaims     int
}

// GapCandidateSource is the optional capability to answer GapCandidates in the
// store. KnowledgeGaps used to decode every claim, every evidence link and
// every relationship to report the few that are gaps.
type GapCandidateSource interface {
	GapCandidates(ctx context.Context, minContradictions int) (GapCandidates, error)
}

// RelationshipTypeLister is the optional capability to list one relationship
// type, in ListAll's order (created_at ascending). Brain health needs only the
// contradictions, a fraction of the edges; ListAll decoded and sorted every one.
type RelationshipTypeLister interface {
	ListByType(ctx context.Context, relType domain.RelationshipType) ([]domain.Relationship, error)
}

// RelationshipTypePager is the optional capability to read one page of a
// relationship type, newest first (created_at descending, id descending on
// ties), with the total number of edges of that type. list_dissonances pages
// 50 contradictions; it used to decode every association in the brain to do
// it, ~0.5 s at 100k beliefs (ADR 0043). Backends serve it from an index on
// relationships(type, created_at, id).
type RelationshipTypePager interface {
	PageByType(ctx context.Context, relType domain.RelationshipType, limit, offset int) ([]domain.Relationship, int, error)
}

// HealthSampler is the optional capability brain health uses on a large
// brain: exact counts computed in the store instead of over every decoded row,
// and a deterministic uniform sample of live beliefs for the per-belief rate
// vitals. A live belief is one whose valid time is open and whose status is
// not deprecated (mnemos.isLiveBelief).
type HealthSampler interface {
	CountLiveClaims(ctx context.Context) (int, error)
	// CountLiveOrphans counts live beliefs with no evidence link.
	CountLiveOrphans(ctx context.Context) (int, error)
	// CountDanglingRelationships counts relationships with a missing endpoint.
	CountDanglingRelationships(ctx context.Context) (int, error)
	// SampleLiveClaims returns min(n, live) distinct live beliefs, chosen
	// uniformly and deterministically by seed. When n >= live it returns them
	// all.
	SampleLiveClaims(ctx context.Context, n int, seed uint64) ([]domain.Claim, error)
	// CountHypercorrections counts the contradictions mnemos's
	// hypercorrectionList would report with this trust floor: both sides
	// live (valid time open, not deprecated) and not superseded, and the
	// more-established side (promoted ranks as 1+trust; ties go to the
	// edge's source) promoted or trusted at least floor.
	CountHypercorrections(ctx context.Context, floor float64) (int, error)
}

// RelationshipCloser is the optional capability to close relationships by ID
// (ADR 0036 §8): each named edge leaves the live table and is kept in
// closed_relationships with closedAt and note, so a recorded-as-of read before
// the prune still sees it. Pruning (`mnemos relate --prune-supports`,
// `--prune-stale`, `prune --session-noise`) needs it: an edge judged spurious
// later was still held until then, and rewriting a 30M-row edge table through
// DeleteAll + Upsert is not an option. Implementations close in one
// transaction and report how many rows went; unknown IDs are not an error.
// Every backend implements it.
type RelationshipCloser interface {
	CloseByIDs(ctx context.Context, ids []string, closedAt time.Time, note domain.ChangeNote) (int64, error)
}

// RelationshipStrengthener is an optional capability (ADR 0015 §4, Hebbian
// co-activation): raise the stored strength of EXISTING association edges among a
// set of co-retrieved beliefs — "fire together, wire together". It is type-asserted
// exactly like [BeliefCreditWriter]: a backend that cannot persist a strength column
// simply skips strengthening rather than inventing edges or resetting weights. It
// never creates edges (co-retrieval is not itself a typed relationship) — only edges
// that already connect two members of the set are strengthened.
type RelationshipStrengthener interface {
	// StrengthenAssociations increments (by delta, capped at maxStrength) the strength
	// of every stored edge whose BOTH endpoints are in claimIDs, in either direction.
	// Returns the number of edges strengthened. delta<=0 or fewer than two ids is a
	// no-op.
	StrengthenAssociations(ctx context.Context, claimIDs []string, delta, maxStrength float64) (int, error)

	// DecayAssociations pulls every over-base edge's strength back TOWARD the base 1.0
	// by keeping the given fraction of its excess: strength = 1 + (strength-1)*retain.
	// So an edge that was co-activated but has since gone unused drifts back to neutral
	// (recency-weighted co-activation), while an edge at base 1.0 is untouched. It never
	// deletes edges and never falls below the base — mnemos edges are meaningful typed
	// relationships, not prunable co-occurrence noise. retain must be in [0,1); returns
	// the number of edges moved. The consolidation complement to StrengthenAssociations.
	DecayAssociations(ctx context.Context, retain float64) (int, error)
}

// ExtractionEngine extracts structured claims from domain events.
type ExtractionEngine interface {
	ExtractClaims(context.Context, []domain.Event) ([]domain.Claim, error)
}

// QueryEngine answers natural-language queries against the knowledge base.
type QueryEngine interface {
	Answer(ctx context.Context, query string) (domain.Answer, error)
}

// EmbeddingRepository persists and retrieves vector embeddings.
type EmbeddingRepository interface {
	// Upsert stores or replaces a vector for (entityID, entityType).
	// createdBy stamps the row's actor; pass "" to fall back to
	// domain.SystemUser at the storage boundary.
	Upsert(ctx context.Context, entityID, entityType string, vector []float32, model, createdBy string) error
	ListByEntityType(ctx context.Context, entityType string) ([]domain.EmbeddingRecord, error)

	// Delete removes the embedding row for the given entity. Idempotent
	// — deleting a non-existent embedding is a no-op. Used by
	// pipeline.ApplySemanticDedupe to drop a duplicate claim's
	// vector before deleting the claim itself.
	Delete(ctx context.Context, entityID, entityType string) error

	// CountAll returns the total number of embedding rows.
	CountAll(ctx context.Context) (int64, error)

	// ListAll returns every embedding row, ordered by created_at
	// ascending. Used by the federation push path to dump the
	// embedding table without per-type query plumbing.
	ListAll(ctx context.Context) ([]domain.EmbeddingRecord, error)

	// DeleteAll wipes every embedding row.
	DeleteAll(ctx context.Context) error
}

// ClaimVersionRepository persists the append-only version chain for
// a claim (Refs #38). Every Upsert path appends one row so a later
// read can answer "what did this claim say at version N?" without
// reconstructing the timeline from status_history + the current row.
type ClaimVersionRepository interface {
	// Append writes one new row. Version numbers are 1-based and
	// monotonic per claim id; the implementation chooses the next
	// number (typically max(existing)+1 or 1 if none).
	Append(ctx context.Context, v domain.ClaimVersion) error
	// ListByClaim returns every recorded version for a claim,
	// ordered version DESC (newest first) so consumers can build a
	// diff timeline without extra sorting.
	ListByClaim(ctx context.Context, claimID string) ([]domain.ClaimVersion, error)
}

// FeedbackRepository persists per-claim feedback state (helpful /
// not-helpful streaks + last note). Lives separately from the claim
// row itself so the claim hot paths don't pay extra columns for what
// is a relatively cold signal. Implementations are upsert-by-claim_id;
// a fresh claim with no recorded feedback yet returns the zero value
// (and ok=false) from Get.
type FeedbackRepository interface {
	// Get returns the feedback state for claimID, or ok=false if no
	// row exists yet. Implementations must not return an error for
	// the "not found" case — feedback is sparse by design.
	Get(ctx context.Context, claimID string) (domain.ClaimFeedback, bool, error)
	// Upsert writes the supplied state atomically. The handler is
	// responsible for read-modify-write; the repository is dumb on
	// purpose so a future caller (background reaction worker) can
	// share the same write path.
	Upsert(ctx context.Context, state domain.ClaimFeedback) error
}

// ExpectationRepository persists structured forward expectations attached to
// claims (one per claim). Like the other side tables it is a dumb store; the
// reconciliation logic lives in the caller. nil on backends without an
// implementation; callers type-check before use.
type ExpectationRepository interface {
	// Upsert writes the expectation under its ClaimID.
	Upsert(ctx context.Context, exp domain.Expectation) error
	// Get returns the expectation for claimID, or ok=false when none exists.
	Get(ctx context.Context, claimID string) (domain.Expectation, bool, error)
	// ListByClaimIDs returns the expectations stored under claimIDs, which may
	// be any number, ordered by claim id. An id without one is left out.
	ListByClaimIDs(ctx context.Context, claimIDs []string) ([]domain.Expectation, error)
	// ListOpen returns every unresolved expectation (awaiting reconciliation).
	ListOpen(ctx context.Context) ([]domain.Expectation, error)
}

// BlockRepository persists an agent's working-memory blocks — bounded, labeled,
// mutable text keyed by (owner, label). Like [FeedbackRepository] it is a dumb
// side-table store: bound-enforcement and read-modify-write live in the caller
// (the public API), so the repository stays a plain persistence seam. nil on
// backends without an implementation; callers type-check before use.
type BlockRepository interface {
	// Get returns the block for (owner, label), or ok=false when none exists.
	// "Not found" is not an error — blocks are sparse by design.
	Get(ctx context.Context, owner, label string) (domain.WorkingMemoryBlock, bool, error)
	// List returns every block for an owner, label-ordered.
	List(ctx context.Context, owner string) ([]domain.WorkingMemoryBlock, error)
	// Upsert writes the block atomically under (owner, label).
	Upsert(ctx context.Context, block domain.WorkingMemoryBlock) error
	// Delete removes the block for (owner, label). Deleting a missing block is
	// a no-op, not an error.
	Delete(ctx context.Context, owner, label string) error
}

// ClaimSimilarityHit is one row of a vector-similarity search over
// claim embeddings: the claim id, the cosine similarity (1.0 =
// identical, 0.0 = orthogonal), and the model the stored vector was
// generated with. Callers compare Model against their query embedding
// model so a quietly-different stored model can't masquerade as a
// match.
type ClaimSimilarityHit struct {
	ClaimID    string
	Similarity float64
	Model      string
}

// ClaimSimilaritySearcher is the optional capability to rank claims by
// cosine similarity against a query vector. Implementations iterate
// embeddings with entity_type='claim', restrict to candidateClaimIDs
// when the set is non-nil (server-side tenant boundary applied
// upstream), and return up to topK hits with similarity >=
// minSimilarity ordered by similarity desc.
//
// The candidate-id set is the tenant-isolation seam: the HTTP handler
// computes "claims this caller is allowed to see" — typically by
// resolving run_id → events → claim_evidence — and hands the result
// down so the searcher never has to know about RunIDs. A nil set means
// "search the entire corpus" (admin / unscoped queries).
type ClaimSimilaritySearcher interface {
	SearchClaimsByVector(
		ctx context.Context,
		queryVector []float32,
		candidateClaimIDs map[string]struct{},
		model string,
		topK int,
		minSimilarity float64,
	) ([]ClaimSimilarityHit, error)
}

// EmbeddingLookup is an optional [EmbeddingRepository] capability: read the
// stored vectors of named entities without reading the rest of the type.
//
// Recall needs vectors for a few hundred ids out of a table that, on a real
// brain, holds 150k vectors and half a gigabyte (#584). Reading the whole type
// and filtering in Go made every recall cost the size of the brain in I/O.
//
// Rows come back in the order a full [EmbeddingRepository.ListByEntityType]
// read would return them (created_at, then insertion order on SQLite), so a
// caller that sorts with ties kept in read order gets the same result either
// way. Ids with no stored vector are absent from the result, not an error.
type EmbeddingLookup interface {
	ListByEntityIDs(ctx context.Context, entityType string, entityIDs []string) ([]domain.EmbeddingRecord, error)
}

// EventSimilarityHit is one row of a vector-similarity search over event
// embeddings: the event id, the cosine similarity (1.0 = identical, 0.0 =
// orthogonal), and the model the stored vector was generated with. Callers
// compare Model against their query embedding model so a quietly-different
// stored model can't masquerade as a match.
type EventSimilarityHit struct {
	EventID    string
	Similarity float64
	Model      string
}

// EventVectorSearcher is the optional capability to rank events by cosine
// similarity against a query vector using a native, index-friendly vector
// operator (pgvector `<=>`) instead of decoding every stored embedding and
// cosining in Go. It is the scale seam for recall: the query engine
// type-asserts on this and, when present, retrieves the top-K candidate
// event ids by vector rather than loading the whole corpus with ListAll.
//
// Implementations MUST scope results to the caller's tenant (row-level
// security handles this transparently on Postgres) and MUST return
// ErrVectorSearchUnavailable — never a partial or wrong result — when the
// backend has no native vector path, so the engine falls back cleanly to
// the in-Go cosine / token-overlap ranker.
type EventVectorSearcher interface {
	SearchEventsByVector(
		ctx context.Context,
		queryVector []float32,
		model string,
		topK int,
		minSimilarity float64,
	) ([]EventSimilarityHit, error)
}

// TextHit is one row of a keyword search: the matched row's id and a
// positive relevance score (higher is better). Returned by
// TextSearcher implementations so the query engine can rank without
// caring whether the underlying index is FTS5, Lucene, or anything
// else.
type TextHit struct {
	ID    string
	Score float64
}

// TextSearcher exposes a keyword (BM25-style) search index over a
// table of text rows. Optional capability: the query engine type-
// asserts on this and falls back to cosine + token-overlap when the
// repository doesn't implement it (older test doubles, in-memory
// fakes, etc.).
type TextSearcher interface {
	SearchByText(ctx context.Context, query string, limit int) ([]TextHit, error)
}

// UserRepository persists and retrieves user identities.
type UserRepository interface {
	Create(ctx context.Context, user domain.User) error
	GetByID(ctx context.Context, id string) (domain.User, error)
	GetByEmail(ctx context.Context, email string) (domain.User, error)
	List(ctx context.Context) ([]domain.User, error)
	UpdateStatus(ctx context.Context, id string, status domain.UserStatus) error
	UpdateScopes(ctx context.Context, id string, scopes []string) error
}

// RevokedTokenRepository persists and queries the JWT denylist.
type RevokedTokenRepository interface {
	Add(ctx context.Context, token domain.RevokedToken) error
	IsRevoked(ctx context.Context, jti string) (bool, error)
	PurgeExpired(ctx context.Context, before time.Time) (int, error)
}

// AgentRepository persists and retrieves non-human principals.
type AgentRepository interface {
	Create(ctx context.Context, agent domain.Agent) error
	GetByID(ctx context.Context, id string) (domain.Agent, error)
	List(ctx context.Context) ([]domain.Agent, error)
	UpdateStatus(ctx context.Context, id string, status domain.AgentStatus) error
	UpdateScopes(ctx context.Context, id string, scopes []string) error
	UpdateAllowedRuns(ctx context.Context, id string, runs []string) error

	// Upsert is the federation entry point: callers (HTTP /v1/agents
	// POST handlers, push/pull workers) hand a batch of agents and
	// the repository preserves identity, status, scopes, and
	// allowed-runs. Implementations dedupe by ID.
	Upsert(ctx context.Context, agents []domain.Agent) error
}

// CompilationJobRepository persists workflow job state. The runner
// in internal/workflow drives the lifecycle; this interface is just
// the storage seam.
type CompilationJobRepository interface {
	Upsert(ctx context.Context, job domain.CompilationJob) error
	GetByID(ctx context.Context, id string) (domain.CompilationJob, error)
}

// ActionRepository persists and retrieves operational actions —
// recorded changes that may have produced observable outcomes.
// Actions are append-only: an action's facts are immutable once
// written; status drift is captured by emitting a follow-up Action
// plus its Outcome rather than mutating the original row.
type ActionRepository interface {
	Append(ctx context.Context, action domain.Action) error
	GetByID(ctx context.Context, id string) (domain.Action, error)
	ListByRunID(ctx context.Context, runID string) ([]domain.Action, error)
	ListBySubject(ctx context.Context, subject string) ([]domain.Action, error)
	ListAll(ctx context.Context) ([]domain.Action, error)
	CountAll(ctx context.Context) (int64, error)
	DeleteAll(ctx context.Context) error
}

// OutcomeRepository persists and retrieves the observed results of
// actions. Outcomes carry an ActionID back-reference plus a numeric
// metric map. Outcomes are append-only for the same reasons as
// Actions; corrections are expressed via a fresh Outcome row.
type OutcomeRepository interface {
	Append(ctx context.Context, outcome domain.Outcome) error
	GetByID(ctx context.Context, id string) (domain.Outcome, error)
	ListByActionID(ctx context.Context, actionID string) ([]domain.Outcome, error)
	ListAll(ctx context.Context) ([]domain.Outcome, error)
	CountAll(ctx context.Context) (int64, error)
	DeleteAll(ctx context.Context) error
}

// JournalRepository is the append-only cognitive journal (ADR 0018): a durable,
// timestamped log of what the brain's learning mechanisms did, so trajectories can be
// studied and constants tuned against real data. Append-only — rows are never updated or
// deleted on the write path. nil on providers without an implementation; callers
// type-check before use.
type JournalRepository interface {
	// Append persists journal entries. Idempotent on id.
	Append(ctx context.Context, entries []domain.JournalEntry) error
	// List returns the most recent entries of the given kind (empty kind = any),
	// newest first, capped at limit (limit <= 0 means a sane default).
	List(ctx context.Context, kind string, limit int) ([]domain.JournalEntry, error)
	// ListBySubject returns the most recent entries for one subject id (e.g. a claim's
	// trust trajectory), newest first, capped at limit.
	ListBySubject(ctx context.Context, subjectID string, limit int) ([]domain.JournalEntry, error)
}

// JournalKindPager is the optional capability to read every entry of one
// kind, newest first, a page at a time. The journal is append-only, so
// offset paging never skips a row: an entry appended between two pages
// shifts older ones later and is read again, which a reader dedupes by id.
// Integrity uses it to find every unfinished evidence repair (#617), where a
// single capped List read stopped at the newest 100,000.
type JournalKindPager interface {
	ListKindPage(ctx context.Context, kind string, offset, limit int) ([]domain.JournalEntry, error)
}

// JournalSubjectsLister is the optional capability to read every entry of
// the given kinds for many subjects in one query, oldest first. Retraction
// reads the history of each episode it evaluates; one query per episode cost
// ~0.5 s per retraction on Postgres at 100k beliefs (ADR 0043).
type JournalSubjectsLister interface {
	ListBySubjects(ctx context.Context, subjectIDs, kinds []string) ([]domain.JournalEntry, error)
}

// EventDependencyRepository stores source dependence between episodes (ADR
// 0038): which episode cites, copies or derives from which. A repeat of
// (EventID, DependsOn) is ignored by Append. Removal is a tombstone
// (RemovedAt set), so a removed pair is still "stored" for Append and stays
// removed until Declare revives it. Every shipped backend implements it.
type EventDependencyRepository interface {
	// Append records dependencies, ignoring any whose (EventID, DependsOn)
	// is already stored, live or removed.
	Append(ctx context.Context, deps []domain.EventDependency) error
	// ListByEventIDs returns what the given episodes depend on (outgoing),
	// live rows only.
	ListByEventIDs(ctx context.Context, eventIDs []string) ([]domain.EventDependency, error)
	// ListDependents returns the live dependencies ON the given episodes
	// (incoming): the episodes that depend on them.
	ListDependents(ctx context.Context, eventIDs []string) ([]domain.EventDependency, error)
	// ListByEventIDsWithRemoved is ListByEventIDs plus every closed interval:
	// the current tombstones (RemovedAt set) and the intervals a revival moved
	// into the edit history. For recorded-as-of reads and audit; a pair may
	// appear more than once.
	ListByEventIDsWithRemoved(ctx context.Context, eventIDs []string) ([]domain.EventDependency, error)
	// ListDependentsWithRemoved is ListDependents plus every closed interval.
	ListDependentsWithRemoved(ctx context.Context, eventIDs []string) ([]domain.EventDependency, error)
	// Declare stores a hand-declared dependency and returns the stored row.
	// A live row for the pair is domain.ErrDependencyExists; a removed one is
	// revived: in one transaction the tombstone is copied, unchanged, into
	// the edit history as a closed interval, then the current row is
	// overwritten with dep (RemovedAt, RemovedBy and RemovalReason cleared).
	Declare(ctx context.Context, dep domain.EventDependency) (domain.EventDependency, error)
	// Remove marks the live (eventID, dependsOn) row removed by removedBy at
	// at, for reason (may be empty), and returns it. A missing or already
	// removed row is domain.ErrDependencyNotFound.
	Remove(ctx context.Context, eventID, dependsOn, removedBy, reason string, at time.Time) (domain.EventDependency, error)

	// AppendPending records citations that named no stored episode yet
	// (ADR 0038, late citations), ignoring any (EventID, LookupKey) already
	// stored.
	AppendPending(ctx context.Context, refs []domain.PendingReference) error
	// ListPendingByKeys returns the pending citations whose lookup key is one
	// of keys, oldest first. No keys returns none.
	ListPendingByKeys(ctx context.Context, keys []string) ([]domain.PendingReference, error)
	// ListPendingByEventIDs returns the pending citations of the given
	// episodes, oldest first. No ids returns none.
	ListPendingByEventIDs(ctx context.Context, eventIDs []string) ([]domain.PendingReference, error)
	// DeletePending removes the given (EventID, LookupKey) rows; CreatedAt is
	// ignored and a row that is not stored is not an error.
	DeletePending(ctx context.Context, refs []domain.PendingReference) error
}

// EntityRelationshipRepository persists polymorphic edges between
// arbitrary entities (action↔outcome, outcome↔claim, decision
// ↔outcome). The classic claim-only relationships graph stays
// unaffected; cross-entity edges live exclusively here.
type EntityRelationshipRepository interface {
	Upsert(ctx context.Context, edges []domain.EntityRelationship) error
	ListByEntity(ctx context.Context, entityID, entityType string) ([]domain.EntityRelationship, error)
	ListByKind(ctx context.Context, kind string) ([]domain.EntityRelationship, error)
	ListAll(ctx context.Context) ([]domain.EntityRelationship, error)
	CountAll(ctx context.Context) (int64, error)
	DeleteAll(ctx context.Context) error
}

// LessonRepository persists synthesised lessons and the link table
// back to the actions that corroborated them. Lessons are upsert-by-id
// so re-running synthesis with fresh evidence ratchets confidence and
// last_verified forward without churning identity. Evidence rows are
// idempotent on (lesson_id, action_id).
type LessonRepository interface {
	Append(ctx context.Context, lesson domain.Lesson) error
	GetByID(ctx context.Context, id string) (domain.Lesson, error)
	ListByService(ctx context.Context, service string) ([]domain.Lesson, error)
	ListByTrigger(ctx context.Context, trigger string) ([]domain.Lesson, error)
	ListAll(ctx context.Context) ([]domain.Lesson, error)
	CountAll(ctx context.Context) (int64, error)
	DeleteAll(ctx context.Context) error
	AppendEvidence(ctx context.Context, lessonID string, actionIDs []string) error
	ListEvidence(ctx context.Context, lessonID string) ([]string, error)
	// ListVersions returns the lesson's full snapshot history newest
	// first. Each entry is the JSON-encoded payload that was current
	// at the time of that snapshot, plus the [valid_from, valid_to)
	// window the snapshot covered.
	ListVersions(ctx context.Context, lessonID string) ([]EntityVersion, error)
}

// DecisionRepository persists records of agent (or human) decisions:
// the belief claims that justified a chosen plan, the alternatives
// that were considered, and — once observed — the outcome that
// validated or refuted the bet. Decisions are upsert-by-id so
// retrying with stronger evidence rewrites the row without churning
// the original chosen_at moment.
type DecisionRepository interface {
	// Append records a decision, or records it again under its id by the rules
	// of [domain.Decision.RecordedAgain]. A change adds a version with by and
	// the writing process's time; the same content again adds none.
	Append(ctx context.Context, decision domain.Decision, by domain.WrittenBy) error
	GetByID(ctx context.Context, id string) (domain.Decision, error)
	ListAll(ctx context.Context) ([]domain.Decision, error)
	ListByRiskLevel(ctx context.Context, level string) ([]domain.Decision, error)
	// AttachOutcome sets the decision's outcome and adds a version. A decision
	// that is not stored is an error.
	AttachOutcome(ctx context.Context, decisionID, outcomeID string, by domain.WrittenBy) error
	// ListVersions returns every state the decision has had, oldest first and
	// the current one last. A decision that is not stored is an error.
	ListVersions(ctx context.Context, decisionID string) ([]domain.DecisionVersion, error)
	// ListStoredVersions returns the versions stored for each of the decisions,
	// oldest first, in one read for many. Unlike ListVersions it does not look
	// at the current state, which the last version may not account for.
	ListStoredVersions(ctx context.Context, decisionIDs []string) (map[string][]domain.DecisionVersion, error)
	// Delete removes one decision with all its versions and everything that
	// holds its text or names it: links to beliefs, expected outcome, search
	// vector, associations and its id in incidents. In the same transaction it
	// adds a line that says by whom and when. A decision that is not stored is
	// an error. Beliefs, actions and outcomes stay. It says where the database
	// itself can still hold the text.
	Delete(ctx context.Context, id string, by domain.WrittenBy) (domain.DeletedText, error)
	// ListDeletions returns the lines Delete wrote, oldest first.
	ListDeletions(ctx context.Context) ([]domain.DecisionDeletion, error)
	CountAll(ctx context.Context) (int64, error)
	DeleteAll(ctx context.Context) error
	AppendBeliefs(ctx context.Context, decisionID string, claimIDs []string) error
	ListBeliefs(ctx context.Context, decisionID string) ([]string, error)
}

// DecisionReferenceRepository keeps which task, pull request, commit or ADR a
// decision belongs to (ADR 0051). A reference is data: it changes no trust, and
// nothing opens what it names.
type DecisionReferenceRepository interface {
	// Add links refs to a decision by the rules of [domain.AddReferences] and
	// writes a line per change into the history. A decision that is not stored
	// is an error, and so is one reference too many; then nothing is added.
	Add(ctx context.Context, decisionID string, refs []domain.Reference, origin domain.ReferenceOrigin, by domain.WrittenBy) error
	// Remove takes a reference away; the history keeps that it was there. One
	// that is not there is a [domain.ErrReferenceNotFound].
	Remove(ctx context.Context, decisionID string, ref domain.Reference, by domain.WrittenBy) error
	// List returns the references of each decision, oldest first.
	List(ctx context.Context, decisionIDs []string) (map[string][]domain.DecisionReference, error)
	// History returns every change to a decision's references, oldest first.
	History(ctx context.Context, decisionID string) ([]domain.DecisionReferenceChange, error)
	// DecisionsWith returns the ids of the decisions that carry any of refs. A
	// suggestion counts only when suggested is true.
	DecisionsWith(ctx context.Context, refs []domain.Reference, suggested bool) ([]string, error)
}

// PlaybookRepository persists synthesised playbooks and their link
// table back to the lessons that justified them. Playbooks are
// upsert-by-id so re-synthesis ratchets confidence and last_verified
// without churning identity.
type PlaybookRepository interface {
	Append(ctx context.Context, playbook domain.Playbook) error
	GetByID(ctx context.Context, id string) (domain.Playbook, error)
	ListByTrigger(ctx context.Context, trigger string) ([]domain.Playbook, error)
	ListByService(ctx context.Context, service string) ([]domain.Playbook, error)
	ListAll(ctx context.Context) ([]domain.Playbook, error)
	CountAll(ctx context.Context) (int64, error)
	DeleteAll(ctx context.Context) error
	AppendLessons(ctx context.Context, playbookID string, lessonIDs []string) error
	ListLessons(ctx context.Context, playbookID string) ([]string, error)
	// ListVersions mirrors LessonRepository.ListVersions for playbooks.
	ListVersions(ctx context.Context, playbookID string) ([]EntityVersion, error)
}

// EntityVersion is one row from a system-versioned snapshot table.
// PayloadJSON carries the full prior shape of the entity (lesson or
// playbook) so callers can render it without a per-version schema.
// ValidFrom and ValidTo bound the [valid_from, valid_to) window the
// snapshot covered; for the most recent version (still in force)
// ValidTo is the zero value.
type EntityVersion struct {
	VersionID   int64
	PayloadJSON string
	ValidFrom   time.Time
	ValidTo     time.Time
}

// GlobalSchemaRepository persists promoted, de-identified schemas in the
// shared global ("neocortex") tier — the write side of the ADR 0011
// consolidation pass. Records are upsert-by-id so re-running promotion with
// fresh corroboration ratchets a schema's counts/confidence forward without
// churning identity.
//
// Unlike every per-tenant repository, this store is deliberately NOT
// tenant-scoped: promoted schemas are the shared tier and must be readable
// across tenants (the inverse of the ADR-0007 isolation gotcha). nil on
// providers that have not implemented it; callers type-check before use.
type GlobalSchemaRepository interface {
	// Upsert writes (or replaces) the schema on its id.
	Upsert(ctx context.Context, schema domain.GlobalSchema) error
	// GetByID returns the schema with the given id, or ok=false when none
	// exists. "Not found" is not an error.
	GetByID(ctx context.Context, id string) (domain.GlobalSchema, bool, error)
	// ListAll returns every promoted schema, ordered by promoted_at descending.
	ListAll(ctx context.Context) ([]domain.GlobalSchema, error)
	// ListByStatus returns promoted schemas matching the given lifecycle
	// status, ordered by promoted_at descending.
	ListByStatus(ctx context.Context, status domain.GlobalSchemaStatus) ([]domain.GlobalSchema, error)
	// Approve activates a pending schema (pending → active). It is the
	// operator-gate release step. Returns sql.ErrNoRows-wrapped when the id
	// does not exist; approving an already-active schema is a no-op.
	Approve(ctx context.Context, id string) error
	// CountAll returns the total number of promoted schema rows.
	CountAll(ctx context.Context) (int64, error)
	// DeleteAll wipes every promoted schema row. Used by mnemos reset.
	DeleteAll(ctx context.Context) error
}

// EntityRepository persists canonicalised entities and the
// claim_entities link table. The interface mirrors the SQLite
// implementation's public surface so cmd/mnemos and internal/pipeline
// can drop their named SQLite import.
//
// Implementations must enforce the UNIQUE(normalized_name, type)
// dedup contract: FindOrCreate is the only sanctioned write path
// for new entities and is expected to be idempotent under contention.
type EntityRepository interface {
	FindOrCreate(ctx context.Context, name string, etype domain.EntityType, createdBy string) (domain.Entity, error)
	LinkClaim(ctx context.Context, claimID, entityID, role string) error
	// UnlinkClaim drops every claim_entities row for claimID. It is
	// the ONLY way a caller can reach that table by claim, and it is
	// not a convenience: claim_entities has a foreign key to claims
	// on the FK-enforcing backends, so a surviving link makes
	// ClaimRepository.DeleteCascade fail outright. Semantic dedupe
	// hit exactly that — the loser's evidence had already moved to
	// the winner when the final DELETE aborted, leaving an active
	// claim with zero evidence. Deleting nothing is success:
	// the call is idempotent so a resumed pass converges.
	UnlinkClaim(ctx context.Context, claimID string) error
	List(ctx context.Context) ([]domain.Entity, error)
	ListByType(ctx context.Context, etype domain.EntityType) ([]domain.Entity, error)
	FindByName(ctx context.Context, name string) (domain.Entity, bool, error)
	ListClaimsForEntity(ctx context.Context, entityID string) ([]domain.Claim, error)
	ListEntitiesForClaim(ctx context.Context, claimID string) ([]domain.Entity, []string, error)
	Merge(ctx context.Context, winnerID, loserID string) error
	Count(ctx context.Context) (int64, error)
	ClaimIDsMissingEntityLinks(ctx context.Context) ([]string, error)
}

// IncidentRepository persists and retrieves incidents — structured
// records of failure events used for "Why Were We Wrong?" analysis.
// Incidents are upsert-by-id so re-opening with updated evidence
// rewrites the row without churning the opened_at timestamp.
type IncidentRepository interface {
	// Upsert creates or replaces an incident row by ID. The full
	// Incident struct (including all JSON array fields) is written
	// atomically.
	Upsert(ctx context.Context, incident domain.Incident) error
	// GetByID returns the incident with the given ID, or
	// (Incident{}, false, nil) when no matching row exists.
	GetByID(ctx context.Context, id string) (domain.Incident, bool, error)
	// ListAll returns every incident ordered by opened_at descending.
	ListAll(ctx context.Context) ([]domain.Incident, error)
	// ListBySeverity returns incidents matching the given severity,
	// ordered by opened_at descending.
	ListBySeverity(ctx context.Context, severity domain.IncidentSeverity) ([]domain.Incident, error)
	// ListByStatus returns incidents matching the given lifecycle
	// status, ordered by opened_at descending.
	ListByStatus(ctx context.Context, status domain.IncidentStatus) ([]domain.Incident, error)
	// Resolve sets the incident's status to "resolved" and stamps
	// resolved_at. Idempotent on already-resolved incidents.
	Resolve(ctx context.Context, id string, resolvedAt time.Time) error
	// AttachDecision appends decisionID to the incident's
	// decision_ids list if not already present.
	AttachDecision(ctx context.Context, incidentID, decisionID string) error
	// AttachOutcome appends outcomeID to the incident's outcome_ids
	// list if not already present.
	AttachOutcome(ctx context.Context, incidentID, outcomeID string) error
	// SetPlaybook records the synthesised playbook that came out of
	// this incident's lessons.
	SetPlaybook(ctx context.Context, incidentID, playbookID string) error
	// CountAll returns the total number of incident rows.
	CountAll(ctx context.Context) (int64, error)
	// DeleteAll wipes every incident row. Used by mnemos reset.
	DeleteAll(ctx context.Context) error
}
