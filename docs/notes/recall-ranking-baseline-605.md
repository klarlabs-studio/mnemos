# Recall ranking baseline: direct answers vs incidental context (#605)

Measured 2026-12-09 at `b6e4faa` + this branch. The data is synthetic: invented
projects, people and numbers, written to `data/eval/recall_ranking.yaml`. No real
brain, transcript or session was read or changed.

**This is a baseline. No ranking change was made.** Its job is to give the next
ranking change something to be measured against.

## What was measured

Dogfooding found recall ranking a configuration belief about a project above the
belief that answered the question (what the project was renamed to). The suite
reproduces that shape on purpose, across 30 questions:

- 25 answerable questions in 10 families (rename, technology, ownership,
  schedule, config, hosting, rationale, version, process, paraphrase). Each one
  has 1–3 *incidental* beliefs about the same subject that do not answer it.
- 3 contradiction pairs, each asked about directly.
- 5 unanswerable questions: four whose subject is stored but not the asked
  attribute, and one whose subject is unknown.

All 50 beliefs live in one brain. Each was written through the public path: an
episode, then `RememberClaim` with that episode as evidence, so relating, trust
scoring and embedding all run as they do in production. Each question is asked
once, of its own untouched copy of the seeded brain, through
`RecallWithSufficiency`. `TestRecallParity_EverySurfaceAgrees` ties that call to
the same ranking as MCP, CLI, REST and gRPC. Because recall writes back,
questions are never asked of a shared copy.

Run: `go test ./data/eval/ -run TestRecallRankingBaseline -v`. The embedding arm
needs `MNEMOS_RECALL_EVAL_OLLAMA_EMBED=nomic-embed-text` and a local Ollama.

## Results

| | lexical (no embedder) | ollama `nomic-embed-text` |
|---|---|---|
| top-1 (answerable, n=25) | 14 (56%) | 17 (68%) |
| recall@3 | 22 (88%) | 24 (96%) |
| recall@5 | 24 (96%) | 24 (96%) |
| MRR | 0.737 | 0.808 |
| gold not returned | 0 | 0 |
| **distractor ranked first** | **11 (44%)** | **8 (32%)** |
| graded sufficient, answerable | 21/25 | **0/25** |
| graded sufficient, unanswerable (false) | **5/5** | 0/5 |
| contradicts edge recorded on write | 3/3 | 3/3 |
| both sides of a contradiction in top-5 | 3/3 | 3/3 |
| beliefs returned per question | 1–7 | **50 (the whole corpus)** |

The lexical arm is deterministic. The harness fails if two untouched copies rank
a question differently, and none did.

## Findings

1. **The #605 failure is general, not a single example.** With no embedder, an
   incidental belief outranks the answer in 11 of 25 answerable questions; with
   a real local embedder, in 8. The gold answer is almost always nearby: 24 of 25
   are in the top 5 in both arms. The problem is order, not retrieval. The losing
   answers are short and state the attribute (`Ember listens on port 9443`). The
   winners repeat the subject and the question's words (`The Dune launch
   checklist is tracked in the Dune launch planning board`). That points at
   term-frequency weight and missing attribute matching, not at recall depth.
   Rename questions fail in both arms (rr-01, and rr-19 phrased as a paraphrase).

2. **Sufficiency does not track whether the question was answered.** This is
   documented on `Sufficiency.Confidence`, and it is the dominant effect here:
   - Lexical: all 5 unanswerable questions grade sufficient, including one about
     a project the brain has never heard of (rr-30 matched "maintained by").
     Every answerable question scores the same 0.43, so the grade carries no
     information about the question.
   - The contradiction penalty counts every contradiction anywhere in the
     answer, not just those touching the graded belief. `computeConfidence` is
     called per belief with the whole answer's contradictions, at −0.10 each up to
     −0.30 (`internal/query/engine.go`, `contradictionPenalty`).
     So an unrelated contested pair in the results flips an answer to
     insufficient: rr-21 is a question about Cobalt, made insufficient by the
     Tundra pair.

3. **With an embedder, recall returns the whole corpus, and sufficiency
   collapses.** `Query.Limit` is documented as "0 means the engine default
   (typically 10)". In practice the library applies a limit only when it is
   above 0 (`memory_impl.go`, `if q.Limit > 0`), and the dense leg scores every
   belief above zero. So every question returned all 50 beliefs, all three
   contradiction pairs were in every answer, and by finding 2 every question,
   answerable or not, graded 0.13 (insufficient). On an embedder brain with open
   contradictions, the library's sufficiency is probably always false unless the
   caller sets a Limit. This was not checked on a real brain; it is an inference
   to verify there with read-only queries.

4. **Contradictions work end to end on this data.** The rule-based relater
   recorded all three contradicts edges on write, and recall put both sides in
   the top 2 every time.

## Limits of this baseline

- **The distractors are adversarial by construction.** They were written to share
  the subject and the question's words. 44% is a stress-test rate, not an
  estimate of how often this happens in production.
- Small n, one author: a 3-question difference (56% vs 68% top-1) is within
  noise. No inter-annotator check.
- 50 beliefs. Ranking on a 10⁴–10⁵-belief brain has more competition and other
  signals (age, trust spread, Hebbian history) that this flat, fresh corpus does
  not exercise. Every belief here has the same confidence and one episode.
- One embedding model, run locally. Other embedders will differ.
- No LLM is involved anywhere, so grounded-answer quality is not measured.

## Suggested next steps (not done; each needs its own measured change)

Pre-registered, so a change is judged on this suite and not on the dogfood example:

1. A ranking change ships only if it raises lexical top-1 and lowers
   distractor-first, without lowering recall@5 (96%) or the contradiction
   surfacing rate (3/3). It must also not regress `retrieval.yaml`'s MRR.
2. Add cases rather than editing them. A change that only fixes rr-01/rr-19 (the
   dogfood shape) is not evidence.
3. Decide `Query.Limit`'s zero value, as documented or as implemented, before
   reading anything into sufficiency with an embedder. Finding 3 depends on it.
4. Scope the sufficiency contradiction penalty to contradictions that touch the
   graded belief. Measure it here: false-sufficient on unanswerable must not
   rise.
