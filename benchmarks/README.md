# Mnemos benchmarks

Honest, reproducible comparisons of Mnemos against other AI memory
products on tasks that matter for production agents.

## Why this exists

The AI memory market lacks shared benchmarks. Each vendor publishes
their own demo on their own data. This harness runs the **same eval
suite** against each provider through a common interface so the
numbers are comparable.

If the numbers look bad for Mnemos on something, that's a bug we
fix or a gap we document — not a result we hide. The harness is
public, the methodology is documented, and anyone can re-run it.

## Eval suites

| Suite | What it tests | Why |
|---|---|---|
| `contradiction_detection` | Feed deliberately-contradicting facts. Query. Measure whether the system surfaces the conflict or quotes one side confidently. | This is Mnemos's claimed wedge. Either it wins here or the wedge is wrong. |
| `longmemeval` | Chat-history → question recall. Score recall@1 against expected substrings. Seed fixture ships in-tree; LongMemEval-paper data plugs in via a JSON shim. | mem0 publishes 93.4 here. Without our own number we can't compare. |
| `locomo` | Multi-session conversation → cross-session recall. Scores substring presence in the recalled context. Seed fixture ships in-tree; the published LoCoMo JSON plugs in via `load_cases(path)`. | mem0 publishes 91.6 here. Same shape, same comparison. |
| `real_trace_recall` | Reliability-first recall harness using anonymized conversation traces with train/validation/holdout splits and required-substring assertions. | Trust strategy metric: never wrong on recall. |
| `replay_completeness` (planned) | Multi-step agent run. Ask each provider for the full chain at the end. Measure ordered-recall completeness. | "Replay months later" is the second wedge. |
| `evidence_traceability` (planned) | Each retrieved memory must point at its source event. Measure trace coverage. | Hallucination bisection. |

## Providers tested

| Provider | Status | Notes |
|---|---|---|
| Mnemos | ✓ implemented | Local Mnemos via HTTP. |
| mem0 | planned | OSS, easy local install. |
| zep | planned | OSS version (Graphiti) used. |
| letta (MemGPT) | planned | OSS. |
| cognee | run 2026-12-01 on a local model; see [RESULTS.md](RESULTS.md) | OSS REST server (`cognee/cognee`). Ingests through `remember` (add + cognify + improve), retrieves `CHUNKS`, and reports improve()'s `FactConflict`s as contradictions. Needs an LLM on the server: without one, conflict review is skipped. With Ollama, set `OLLAMA_NUM_CTX` to 16384 or more; at the 2048 default the review skips every entity. |
| gbrain | planned | Closed; depends on API access. |
| Vector DB baseline | planned | Pinecone/Chroma + naive retrieve. |

## Run it

```bash
cd benchmarks
pip install -r requirements.txt

# All suites against Mnemos
python run.py --provider mnemos --suite all

# One suite against one provider
python run.py --provider mnemos --suite contradiction_detection

# Split-aware reliability suite (default split is holdout)
python run.py --provider mnemos --suite real_trace_recall --split holdout

# Compare across providers (when more land)
python run.py --provider all --suite contradiction_detection
```

## Replaying a Phase A run (`make eval`)

The #441 Phase A harness (`benchmarks/phase_a`) caches every model response in
`<out>/llm-cache.sqlite`, keyed on the full request. A finished run can be
reproduced from that cache with no model call:

```bash
make eval RUN=<run> EVAL_OUT=<the run's --out> EVAL_MODELS=claude
```

It rebuilds the run's answers, verdicts and report in `<out>/<run>.replay`,
leaves the run itself untouched, and exits non-zero if the rebuilt report
differs from the run's. Spend is excluded from the comparison: it counts the
whole cache, not one run. A response the cache does not hold stops the replay
with an error instead of calling a model. `EVAL_ALLOW_SPEND=1` fills such
misses, at the cost of real calls. Run it twice and the output is the same.

Only the cache and the run directory are needed. The caches of the runs
reported on #441 were deleted on 2026-11-24, so those runs cannot be replayed;
the mechanism is tested on a synthetic run (`python3 -m unittest
benchmarks.phase_a.test_replay`).

## Methodology

Each suite is a list of test cases. Each provider implements the
adapter contract in `providers/<name>.py`:

```python
class Provider(Protocol):
    def reset(self) -> None: ...
    def add(self, content: str, metadata: dict) -> str: ...
    def query(self, question: str) -> QueryResult: ...
```

`QueryResult` carries the answer plus structural details
(retrieved memories, contradictions surfaced, evidence ids) the
suite needs to score.

Suites score per-test, aggregate to per-suite, write JSON to
`results/<provider>-<suite>-<timestamp>.json`. A summary script
generates the markdown table that ships in launch posts.

## CI regression gate

`.github/workflows/benchmarks.yml` runs the rule-based suite on every
PR that touches `internal/relate/`, `internal/extract/`,
`internal/pipeline/`, `cmd/mnemos/`, or `benchmarks/`. It boots the
docker-compose stack, runs the harness, and compares results against
`benchmarks/baseline.json`. The workflow fails when any baselined
metric drops more than the threshold (default 0.05).

### Updating the baseline

When a change intentionally raises (or lowers) a baselined metric:

1. Run the suite locally and confirm the new number.
2. Edit `benchmarks/baseline.json`:
   - bump `f1_min` / `precision_min` / `recall_min` for the suite
   - update `evidence_commit` to the commit hash that introduces it
3. Commit the new baseline together with the underlying change.

The threshold can be tuned per-suite later if needed.

## What we will NOT do

- Cherry-pick suites where Mnemos wins.
- Bury suites where Mnemos loses.
- Compare against products on different deployment models without
  flagging the asymmetry (managed vs OSS, online vs offline, etc.).
- Pretend latency or cost are the same across providers when they
  aren't.

The point is to know the truth — including when the truth is "we're
not yet best at X."
