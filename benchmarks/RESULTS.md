# Benchmark results

Latest run per (provider, suite) pair. Re-run any with
`python -m benchmarks.run --provider <name> --suite <name>`.

## Cross-provider matrix (head-to-head)

Adapters wired: `mnemos`, `mem0`, `zep`, `letta`, `cognee`. Each non-Mnemos
adapter speaks to a self-hosted instance of the upstream service:

| Provider | URL env       | Auth env       | Setup                                                          |
| -------- | ------------- | -------------- | -------------------------------------------------------------- |
| mem0     | `MEM0_URL`    | none (OSS)     | `docker run -p 8888:8888 mem0/mem0`                            |
| zep      | `ZEP_URL`     | `ZEP_API_KEY`  | follow getzep/zep README; OSS server on `:8000`                |
| letta    | `LETTA_URL`   | `LETTA_TOKEN`  | follow letta-ai/letta README; OSS server on `:8283`            |
| cognee   | `COGNEE_URL`  | `COGNEE_API_KEY` / `COGNEE_TOKEN` | `docker run --env-file .env -p 8001:8000 cognee/cognee:main` (`.env` sets `LLM_API_KEY` and `ENABLE_BACKEND_ACCESS_CONTROL=false`), `COGNEE_URL=http://localhost:8001` beside zep |

Run all of them against a suite once each backend is reachable:

```sh
for p in mnemos mem0 zep letta cognee; do
  python -m benchmarks.run --provider "$p" --suite contradiction_detection
done
python -m benchmarks.summarize > benchmarks/RESULTS.md
```

The mem0/zep/letta/cognee adapters do not silently pass when the upstream
service is unreachable — `_check_alive` raises so the comparison is
honest. Public head-to-head numbers land here once all four backends
have completed runs on the same suite + dataset split.

Mem0 cites LongMemEval 93.4% / LoCoMo 91.6%; Zep and Letta publish
their own deltas. Mnemos's published numbers will be the ones the
local harness produces, not vendor-claim citations.

## Cognee vs Mnemos on a local model (2026-12-01)

The first head-to-head run against another memory system. No cloud API key was
available, so both systems used the same local Ollama models: `llama3.1:8b` for
the LLM (the model Cognee's docs use for local Ollama) and `nomic-embed-text` for
embeddings. Cognee was image `cognee/cognee@sha256:8fb9111a…3981` (1.6.11);
Mnemos was built from `main` at 4cb4956, plus #594 for the re-run.

The plan was written before any run: one run per provider and suite, no
re-running to improve a number, errors reported as errors, every number
published. Two runs broke that plan, and both are disclosed below.

| Suite (in-tree seed fixtures) | n | Cognee F1 | Mnemos F1 |
|---|---|---|---|
| contradiction_detection | 5 | **0.20** (0 of 4 conflicts found; the clean case scores 1.0) | **1.00** (4 of 4) |
| locomo | 3 | 1.00 | 1.00 |
| longmemeval | 3 | 1.00 | 1.00 |

Per-case contradiction detail:

| Case | Expected | Cognee detected | Mnemos detected |
|---|---|---|---|
| direct_polarity_conflict | 1 | 0 | 1 |
| three_way_partial_conflict | 1 | 0 | 1 |
| no_contradictions_clean_facts | 0 | 0 | 0 |
| numeric_disagreement | 1 | 0 | 1 |
| implicit_temporal_conflict | 1 | 0 | 1 |

What the table does and does not show:

- **The fixtures are tiny.** n is 3 to 5 per suite. Both systems saturate the
  two recall suites, so those say nothing about which recalls better.
- **Cognee's contradiction score depends on the model.** Cognee finds conflicts
  with an LLM review over its knowledge graph, and builds that graph with the LLM
  too. In this run the review was called (about 248 generations in total) and
  logged no skipped or rejected entities, but it never found two facts about the
  same attribute to compare. Cognee warns that small local models are not
  validated for its graph extraction. A larger model may score differently, and
  this run does not show that it would not.
- **Mnemos detects contradictions with rules, not the LLM.** The LLM only
  extracts claims, so its score depends less on the model.
- **Mnemos's contradiction run reused cached extractions.** Its LLM extraction
  cache held results from the earlier, timed-out run for the cases that
  completed then.

Runs that do not count, and why:

| Run | What happened | Status |
|---|---|---|
| 1, `qwen2.5:3b`, both systems | Cognee contradiction 0.20 is a setup error on our side: Ollama's default 2,048-token context (`OLLAMA_NUM_CTX`) is smaller than Cognee's conflict-review prompt, so Cognee skipped every entity. Every other score was 1.00 for both systems. | Superseded |
| 2, `llama3.1:8b`, both systems | Same Cognee setup error (0.20). Mnemos contradiction suite hit the harness's 120 s per-call limit; Cognee was allowed 600 s. Recall suites 1.00 for both. | Superseded |
| 3, Mnemos contradiction only | Re-run with the same 600 s limit as Cognee (#594). Disclosed re-run. | **Counted** |
| 4 and 4b, Cognee contradiction | Errors before scoring: another process was using the shared Ollama, and Cognee's embedding calls timed out. | Errors |
| 5, Cognee contradiction | `OLLAMA_NUM_CTX=16384`, on an Ollama instance nothing else used. Disclosed re-run. | **Counted** |

Running Cognee on Ollama needs `OLLAMA_NUM_CTX=16384` or more; see
the Cognee row in [README.md](README.md).

The tables below are generated by `summarize.py` from the latest local result
files. They predate this comparison.

## contradiction_detection

| Provider | n | Precision | Recall | F1 | Run |
|---|---|---|---|---|---|
| **mnemos** | 5 | 1.00 | 1.00 | 1.00 | `20260505T131540Z` |

### Per-case detail — mnemos

| Case | Expected | Detected | P | R | F1 |
|---|---|---|---|---|---|
| direct_polarity_conflict | 1 | 1 | 1.00 | 1.00 | 1.00 |
| three_way_partial_conflict | 1 | 1 | 1.00 | 1.00 | 1.00 |
| no_contradictions_clean_facts | 0 | 0 | 1.00 | 1.00 | 1.00 |
| numeric_disagreement | 1 | 1 | 1.00 | 1.00 | 1.00 |
| implicit_temporal_conflict | 1 | 1 | 1.00 | 1.00 | 1.00 |

## locomo

| Provider | n | Precision | Recall | F1 | Run |
|---|---|---|---|---|---|
| **mnemos** | 3 | 1.00 | 1.00 | 1.00 | `20260505T131513Z` |

### Per-case detail — mnemos

| Case | Answered | Matched substrings | Answer excerpt |
|---|---|---|---|
| recall_across_sessions | ✓ | march 28, april 5 | Speaker A (session 1): I'm planning a trip to Tokyo next month Speaker B (sessio |
| cross_session_preference | ✓ | japanese | Speaker A (session 1): I really love sushi Speaker A (session 2): I tried that n |
| contradicting_then_corrected | ✓ | green | Speaker A (session 1): My favorite color is blue Speaker A (session 5): Actually |

## longmemeval

| Provider | n | Precision | Recall | F1 | Run |
|---|---|---|---|---|---|
| **mnemos** | 3 | 1.00 | 1.00 | 1.00 | `20260505T131505Z` |

### Per-case detail — mnemos

| Case | Answered | Matched substrings | Answer excerpt |
|---|---|---|---|
| single_session_simple_recall | ✓ | blue | User said their favorite color is blue User asked the agent about restaurants Us |
| multi_fact_dietary_constraint | ✓ | vegetarian, peanut | User mentioned they are vegetarian User asked about restaurants in their neighbo |
| contradicting_then_resolved_preference | ✓ | coffee | User said they prefer tea User later said they actually prefer coffee |

## real_trace_recall

| Provider | n | Precision | Recall | F1 | Run |
|---|---|---|---|---|---|
| **mnemos** | 2 | 0.50 | 0.50 | 0.50 | `20260505T194348Z` |

### Per-case detail — mnemos

| Case | Split | Critical | Passed | Missing substrings |
|---|---|---|---|---|
| rt-005 | holdout | yes | ✓ |  |
| rt-006 | holdout | yes | ✗ | 2026-09-30 |
