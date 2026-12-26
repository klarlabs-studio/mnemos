-- WARNING (sqlc v1.30.0 bug): do NOT place a comment line between a `-- name:`
-- directive and its query. A doc comment AFTER `-- name:` shifts sqlc's byte
-- offsets and corrupts EVERY generated query in this file (scrambled/truncated
-- SQL strings). Put per-query docs BEFORE the `-- name:` line, as below.
--
-- SaveDecision stores a decision's current state. What recording again replaces
-- and keeps is decided before (domain.Decision.RecordedAgain); chosen_at,
-- created_by and created_at never change here (the original decision moment is
-- the load-bearing fact).
-- name: SaveDecision :exec
INSERT INTO decisions (id, statement, plan, reasoning, risk_level, alternatives_json, outcome_id, chosen_at, created_by, created_at, scope_service, scope_env, scope_team, refuted_beliefs_json, failed_outcome_id, decided_by_kind, decided_by)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
  statement = excluded.statement,
  plan = excluded.plan,
  reasoning = excluded.reasoning,
  risk_level = excluded.risk_level,
  alternatives_json = excluded.alternatives_json,
  outcome_id = excluded.outcome_id,
  scope_service = excluded.scope_service,
  scope_env = excluded.scope_env,
  scope_team = excluded.scope_team,
  refuted_beliefs_json = excluded.refuted_beliefs_json,
  failed_outcome_id = excluded.failed_outcome_id,
  decided_by_kind = excluded.decided_by_kind,
  decided_by = excluded.decided_by;

-- name: GetDecisionByID :one
SELECT id, statement, plan, reasoning, risk_level, alternatives_json, outcome_id, chosen_at, created_by, created_at, scope_service, scope_env, scope_team, refuted_beliefs_json, failed_outcome_id, decided_by_kind, decided_by
FROM decisions
WHERE id = ?;

-- name: ListAllDecisions :many
SELECT id, statement, plan, reasoning, risk_level, alternatives_json, outcome_id, chosen_at, created_by, created_at, scope_service, scope_env, scope_team, refuted_beliefs_json, failed_outcome_id, decided_by_kind, decided_by
FROM decisions
ORDER BY chosen_at DESC;

-- name: ListDecisionsByRiskLevel :many
SELECT id, statement, plan, reasoning, risk_level, alternatives_json, outcome_id, chosen_at, created_by, created_at, scope_service, scope_env, scope_team, refuted_beliefs_json, failed_outcome_id, decided_by_kind, decided_by
FROM decisions
WHERE risk_level = ?
ORDER BY chosen_at DESC;

-- name: GetLatestDecisionVersion :one
SELECT decision_id, version, change, payload_json, by_kind, by_id, by_session, for_user, changed_at
FROM decision_versions
WHERE decision_id = ?
ORDER BY version DESC
LIMIT 1;

-- name: ListDecisionVersions :many
SELECT decision_id, version, change, payload_json, by_kind, by_id, by_session, for_user, changed_at
FROM decision_versions
WHERE decision_id = ?
ORDER BY version;

-- name: ListVersionsOfDecisions :many
SELECT decision_id, version, change, payload_json, by_kind, by_id, by_session, for_user, changed_at
FROM decision_versions
WHERE decision_id IN (sqlc.slice('decision_ids'))
ORDER BY decision_id, version;

-- name: AppendDecisionVersion :exec
INSERT INTO decision_versions (decision_id, version, change, payload_json, by_kind, by_id, by_session, for_user, changed_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- name: CountDecisions :one
SELECT COUNT(*) FROM decisions;

-- name: DeleteAllDecisionRefs :exec
DELETE FROM decision_refs;

-- name: DeleteAllDecisionRefHistory :exec
DELETE FROM decision_ref_history;

-- name: DeleteAllDecisionVersions :exec
DELETE FROM decision_versions;

-- name: DeleteAllDecisions :exec
DELETE FROM decisions;

-- name: AppendDecisionBelief :exec
INSERT INTO decision_beliefs (decision_id, claim_id)
VALUES (?, ?)
ON CONFLICT(decision_id, claim_id) DO NOTHING;

-- name: ListDecisionBeliefs :many
SELECT decision_id, claim_id
FROM decision_beliefs
WHERE decision_id = ?;

-- name: DeleteDecisionBeliefs :exec
DELETE FROM decision_beliefs WHERE decision_id = ?;

-- name: DeleteAllDecisionBeliefs :exec
DELETE FROM decision_beliefs;
