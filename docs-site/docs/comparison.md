# Comparison

A direct, dignified comparison against the AI-memory category. Where Mnemos doesn't lead, we say so — anything else corrodes the trust the rest of the docs build.

## Approach (what category)

| Approach | Best for | Trade-off |
|---|---|---|
| **Hosted AI memory services** | Fast onboarding, consumer apps, no data residency constraints | Vendor cloud, per-call billing, customer data leaves your infra |
| **Vector DBs** (Pinecone, Chroma, Weaviate) | Pure semantic search across raw chunks | No claim/contradiction structure, no evidence trace, no replay |
| **Notes apps** (Notion, Obsidian, Roam) | Humans organising their thinking | Not built for programmatic AI memory writes at scale |
| **Mnemos** | AI memory in stacks that can't leave your servers — regulated, on-prem, air-gapped | You run a binary |

## Feature matrix

| Capability | mem0 | zep / Graphiti | letta | Cognee | Mnemos |
|---|---|---|---|---|---|
| Open source | ⚠️ partial (server is, hosted product isn't) | ✓ Graphiti | ✓ | ✓ Apache-2.0 (production Postgres-as-graph is a licensed product) | ✓ MIT |
| Self-hostable as single binary | ✗ | ✗ (needs graph DB) | ✗ (Python service) | ✗ (Python library; API, UI and MCP as separate services) | ✓ Go binary |
| Multi-backend storage | ⚠️ Postgres + vector store of choice | ✗ Neo4j / FalkorDB / Kuzu | ✗ Postgres + vector | ✓ graph (Ladybug default, Neo4j, FalkorDB, Neptune, Memgraph) + vector (LanceDB, pgvector, Qdrant, Weaviate, Milvus…) | ✓ SQLite / Postgres / MySQL / libSQL / memory |
| Typed claim model | ✗ | ✗ | ✗ | ⚠️ custom data models + ontologies, not a claim type | ✓ fact / hypothesis / decision |
| Contradiction detection | ✗ (graph store removed) | ⚠️ implicit via edge invalidation | ✗ | ✓ LLM conflict review in `improve()` (on by default since 1.6.6): one `FactConflict` per disputed attribute of an entity, ordered by source date, listed and resolved over `/api/v1/conflicts`; skipped when no LLM is configured | ✓ rule-based polarity / numeric / entity / temporal |
| Evidence-back-to-source | ✗ | ⚠️ episode pointer | ✗ | ⚠️ graph links back to source chunks | ✓ first-class |
| Replay-by-run-id | ✗ | ✗ | ✗ | ✗ not documented | ✓ first-class |
| Bi-temporal model | ✗ | ✓ valid_at + invalid_at + created_at + expired_at | ✗ | ⚠️ dates in the text become Timestamp nodes for temporal search; no recorded-time axis documented | ✓ valid_from/to + created_at |
| Hierarchical agent memory | ✗ | ✗ | ✓ core / recall / archival | ⚠️ session lessons distilled into permanent memory | ⚠️ via status lifecycle |
| MCP server | ⚠️ via OpenMemory project | ✓ | ✓ | ✓ cognee-mcp | ✓ |
| Hybrid retrieval (BM25 + cosine + graph) | ✓ | ✓ | ⚠️ embedding only | ✓ graph + vector + keyword | ✓ |
| Hosted offering | ✓ | ✓ Zep Cloud only | ✓ Letta Cloud | ✓ Cognee Cloud | ✗ self-host only |
| First-party Python SDK | ✓ | ✓ | ✓ | ✓ | ✓ |
| First-party TypeScript SDK | ✓ | ✓ | ✓ | ✓ | ✓ |
| First-party Go SDK | ✗ | ✓ | ✗ | ✗ (Rust port exists) | ✓ |
| Published cross-product benchmarks | ✓ LoCoMo 91.6, LongMemEval 93.4 | ⚠️ internal claims | ⚠️ MemGPT paper | ⚠️ self-reported BEAM (0.79 at 100K tokens, 0.67 at 10M), not cross-product | ⚠️ harness shipped; one local-model run against Cognee, tiny fixtures (see below) |

Cognee cells were checked against its README and docs on 2026-11-29, and the contradiction and storage cells again on 2026-11-30, when its conflict review (documented in the API reference, missed on the first pass) and the Ladybug default graph store were found. "Not documented" means the docs describe no such mechanism, not that one was tested and found missing. The benchmark harness has a Cognee adapter (`benchmarks/providers/cognee.py`).

### First head-to-head run (2026-12-01)

Both systems ran on the same local model (`llama3.1:8b` via Ollama), on the harness's in-tree seed fixtures:

| Suite | n | Cognee F1 | Mnemos F1 |
|---|---|---|---|
| contradiction_detection | 5 | 0.20 (0 of 4 conflicts found) | 1.00 (4 of 4) |
| locomo | 3 | 1.00 | 1.00 |
| longmemeval | 3 | 1.00 | 1.00 |

Read this as a result about one small local model, not a ranking. The fixtures are tiny, and Cognee both builds its graph and reviews conflicts with the LLM, so a larger model may change its contradiction score. Mnemos detects contradictions with rules and uses the LLM only to extract claims. Cognee on Ollama also needs `OLLAMA_NUM_CTX` raised to 16384 or more, or its conflict review skips every entity. The plan, the superseded runs and the caveats are in [`benchmarks/RESULTS.md`](https://github.com/klarlabs-studio/mnemos/blob/main/benchmarks/RESULTS.md).

## Where each one wins

- **mem0** — easiest pip-install, biggest vector-DB ecosystem, published benchmark leaderboard.
- **zep / Graphiti** — bi-temporal graph + real-time entity resolution + Context Block API.
- **letta** — agent-OS framing, hierarchical memory tiers, in-context "core memory" pinning.
- **Cognee** — knowledge graphs built from documents, code and conversations, custom ontologies, the widest choice of graph and vector backends, LLM review of conflicting facts with a resolve-by-choice API, and session lessons distilled into permanent memory.
- **Mnemos** — typed claims with contradiction detection, evidence-back-to-event, replay-by-run-id, true single-binary self-host.

## When to pick Mnemos specifically

You're building an AI app for a stack that:

1. **Can't ship customer data to a vendor cloud** — regulated industry, on-prem, air-gapped, or a buyer who won't sign a SOC2 dependency.
2. **Needs defensible memory** — every retrieved fact must trace to a source event, every contradiction must surface, every decision must replay months later.
3. **Wants to own the substrate** — single Go binary, your DB, MIT licence, no per-call meter.

Otherwise, hosted services do "easiest possible onboarding" better than Mnemos can. Pick the tool that matches the constraint.
