# Recall answerability

Recall states whether the stored beliefs support an answer to the question
(#612). The CLI (`mnemos query`), the MCP tools `query_knowledge` and
`recall_at_time`, and REST `/v1/search` all return the verdict. They all get
it from the same place: `query.Engine.Recall`, which every recall surface
calls.

## Why

Before #612, a question the brain could not answer could still return
unrelated beliefs, their timeline and a nonzero `confidence`, even when the
answer text declined in prose. An agent that reads the structured fields took
those beliefs as support.

## The contract

`answerability` is one of two values:

| value | meaning |
|---|---|
| `supported` | At least one recalled belief supports the question. `citations` lists their IDs in rank order. |
| `insufficient_evidence` | No recalled belief supports the question. |

When the answer is `insufficient_evidence`:

- `beliefs`, `citations` and `dissonances` are empty lists (`[]`, never
  `null`). `timeline` is also `[]` on the CLI and MCP.
- `confidence` is `0`, and REST `total` is `0`.
- REST `verdicts`, `auto_resolved` and `contradiction_explanation` are not set.
- `related` lists the beliefs closest to the question, without being asked
  for (see below). They are not evidence and never appear in `beliefs` or
  `citations`.
- The CLI and MCP replace the answer text with one that says both things:
  `Not enough evidence to answer this question. The closest stored beliefs
  are listed under related (N of M); they are not evidence for an answer.`
  When nothing stored is close: `Not enough evidence to answer this question,
  and nothing stored is close to it.` The text never presents a candidate as
  the answer.
- The full retrieval candidates appear only if the caller asked for them,
  under `diagnostics`.

A supported answer has no `related` field.

### Related beliefs

`related` is present on every `insufficient_evidence` answer, on the CLI, MCP
and REST alike:

| field | meaning |
|---|---|
| `related.note` | Says in words that the entries are not evidence. |
| `related.total` | How many recalled beliefs share at least one content term with the question. |
| `related.entries` | The first five of them, in rank order. Each entry has the belief (`id`, `text`, `type`, `status`, `trust_score`), its `retrieval_rank` (the 1-based position recall ranked it at) and its `term_coverage`. No entry carries a confidence, at any depth. |
| `related.entries[].tier` | MCP only, when the repo and global brains are merged: the tier the entry came from. `retrieval_rank` is that tier's rank, so two entries of different tiers can share a rank. A text both tiers hold is listed and counted once. |

A belief that shares no content term with the question is not close and is
not listed; an unknown subject gets `total: 0` and the "nothing stored is
close" text instead of unrelated beliefs. On REST an entry is flattened (`id`,
`text`, `type`, `status`, `trust_score`, `retrieval_rank`, `term_coverage`).
On REST `related.total` counts the beliefs left after the filters and `top_k`.

When the answer is `supported`, `beliefs` holds every recalled belief, in the
same order as before. `citations` names the ones that support the answer. The
other beliefs are related context, not evidence.

### Scores

Each score has its own field, so no single number is read two ways:

| field | what it measures |
|---|---|
| `confidence` | The answer's confidence: the trust, freshness and contradiction blend over the supporting beliefs, counting only the contradictions that touch them. `0` when the evidence is insufficient. |
| `diagnostics.candidate_confidence` | The same blend over every candidate, supporting or not; `0` when there are none. Before #612, `confidence` reported this number. On REST both numbers describe what the response returns: `confidence` over the cited beliefs returned, `candidate_confidence` over the candidates returned, after the filters and `top_k`. |
| `diagnostics.candidates[].term_coverage` | The share of the question's content terms that the candidate's text contains. Answerability is judged on this score. |
| `diagnostics.candidates[].supports` | Whether the candidate counts as support. |
| `diagnostics.dissonances` | The contradictions recorded among the candidates. They are not part of the answer, so an `insufficient_evidence` answer's own `dissonances` stays empty; a reader that shows the candidates, such as the recall hook, warns from this list. |

### Asking for candidates

| surface | how |
|---|---|
| CLI | `mnemos query --include-candidates "<question>"` |
| MCP | `"includeCandidates": true` on `query_knowledge` or `recall_at_time` |
| REST | `include_candidates=true` (GET) or `"include_candidates": true` (POST body) |
| Go client | `client.SearchOptions{IncludeCandidates: true}`; read `SearchResponse.Diagnostics` |

With `--human`, the CLI marks every listed belief that the answer cites with
`[cited]`; the rest is related context, not evidence. `--include-candidates`
lists the candidates on a supported answer too.

Candidates are listed in rank order with a 1-based `rank`. On MCP each
candidate carries the full belief under `belief`. On REST the candidate is the
`/v1/search` belief DTO, plus `rank`, `term_coverage` and `supports`.

### Failure is not insufficient evidence

"The brain does not know" and "the brain could not be asked" are different
outcomes. A query or backend failure never produces an `insufficient_evidence`
result:

| surface | failure |
|---|---|
| CLI | non-zero exit and an error on stderr |
| MCP | a tool error |
| REST | `5xx` (`400` for a malformed request) |

An empty brain, or one where nothing matches, is not a failure. It returns
`insufficient_evidence`.

## How support is judged

A belief supports a question when its text contains **every** content term of
the question. The question's terms are lexquery's content words, without the
words that frame a question: interrogatives, quantifiers such as *many* or
*long*, light verbs such as *use* or *need*, open requests such as *what
happened with*, *tell me about* or *what do we know about*, and time words such
as *now*. The comparison folds common inflections, so *renamed* matches
*rename* and *dropped* matches *drop*.

The rule is deterministic and uses no LLM. It is conservative on purpose.
Partial coverage is exactly what a lexical distractor looks like: "Wren writes
structured JSON logs" shares two of the three terms of "Where does Wren ship
its logs?" and answers nothing. The rule judges the set that recall already
ranked. It does not change ranking.

Measured through `Engine.Recall` on the synthetic #605 suite
(`data/eval/recall_ranking.yaml`, `TestAnswerability_DevSuite`): 16 of 25
answerable questions cite a gold belief, and 0 of 5 unanswerable questions
grade supported. Every paraphrase grades `insufficient_evidence`.

On the full 63-question set (the #605 suite plus two held-out families),
measured once on the MCP surface without an embedding provider:

- **Unanswerable questions: 0 of 18 graded supported.**
- **Answerable questions: 28 of 45 cite the belief that answers them.**
- Of the other 17, 13 grade `insufficient_evidence`; in 12 of those 13 the
  answering belief is among the related beliefs shown. The remaining 4 grade
  `supported` while citing a distractor that covers every term of the
  question (rr-04: "The Basalt database connection pool…"). Citations show
  what covers the question, not a guarantee that it answers it.

After a fix to the inflection folding (a doubled final consonant is now
dropped on every word, so *installed* matches *install*, *passed* matches
*pass*), the same 63 questions were run once more, the old and the new rule
side by side: the counts are identical (28 / 13, 12 shown / 4 / 0 of 18), and
no candidate's `term_coverage` changed for any of the 63, because none of them
pairs a doubled-consonant base with its inflection.

A rule that also admitted partial matches carrying a value of the asked kind
cited 41 of 45 but graded 8 of 18 unanswerable questions supported; it was not
adopted. Telling a paraphrase from a distractor needs a check of meaning, not
of words.

## Compatibility for existing clients

These fields are new: `answerability`, `citations`, `related` and
`diagnostics`, and on REST also `confidence`. Clients that ignore unknown
fields keep working. Five existing behaviours change:

1. **`beliefs` is empty for unsupported questions.** A client that used
   `beliefs` as "whatever recall found", such as ambient context injection or
   a retrieval benchmark, should pass `include_candidates` and read
   `diagnostics.candidates`. The Claude Code recall hook (`mnemos hook recall`,
   both local and hosted) and the `/mnemos-brief` skill do this now. Keyword
   prompts are rarely supported questions, and the hook injects context, not
   answers.
2. **`confidence` now means the answer's confidence.** It is `0` when the
   evidence is insufficient. When the answer is supported, it is computed over
   the supporting beliefs only. The old candidate-set number is
   `diagnostics.candidate_confidence`.
3. **`dissonances` and `timeline` are empty for unsupported questions.** A
   contradiction between candidates that do not answer the question is not part
   of the answer.
4. **REST `total` counts evidence.** It is `0` for unsupported questions.
5. **Unsupported answers carry `related`.** A client that shows recall to a
   person should show it with its note: the closest beliefs, not an answer.
   The recall hook keeps reading `diagnostics.candidates`, so its output is
   unchanged.

The hosted hook still works against a server older than #612. Such a server
sends no `diagnostics`, and the hook falls back to `beliefs`.

### Not covered (yet)

- **gRPC `Search` and the Go library (`Memory.Recall`) are unchanged.** They
  still return the ranked candidates. `domain.Answer` carries
  `Answerability`, `SupportingClaimIDs`, `ClaimTermCoverage` and
  `SupportConfidence`, so a later change can project them there. The library's
  `RecallWithSufficiency` is a separate evidence-strength grade: it does not
  read the question.
- **REST judges answerability on the beliefs it returns**, after the `type` and
  `status` filters and `top_k`. If a filter or a small `top_k` removes every
  supporting belief, the response is `insufficient_evidence`. The echoed
  `applied_filters` shows why.
- When an LLM is configured, the CLI and MCP still generate an answer for an
  unsupported question, then replace its text. REST already skips that call.
