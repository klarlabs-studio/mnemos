# Pre-registration: recall support (#621) and ranking (#605)

Written 2026-12-24, before any change for #621 or #605 was designed, and before
the step-0 baseline below was run. The thresholds here decide; results are
reported against them, negative results included. Changing a threshold after a
run is a new pre-registration, recorded as such.

## The question

Both issues ask whether a belief states the attribute a question asks for.

- **#605:** the answer is usually near the top (24 of 25 dev questions in the
  top 5 on the Dec 9 baseline), but a belief about the same subject that does
  not answer often ranks first.
- **#621:** the strict support rule (#612) accepts a belief only when it holds
  every content term of the question. It cannot accept a paraphrase ("new
  name" against "renamed to Beacon"). It also cannot reject a distractor that
  covers every term without the value.

## Sets

| set | file | cases | use |
|---|---|---|---|
| dev | `data/eval/recall_ranking.yaml` | 30 (25 answerable, 5 not) | designing a change; run as often as needed |
| held-out | `data/eval/heldout/recall_answerability.yaml` | 30 (20 answerable, 10 not) | verdict only: scored once per arm |

**Held-out file sha256:** `541cc45f2d4108a5d0194b045bbdfd60ee8b2a35ba2642c3b4905e3146d83e53`.
A verdict run records the commit and this hash. A file with another hash is
another family.

**How the held-out family was made.** It was written today, before any change
was designed, by the same author who will design the change. That is weaker
than an independent author, and it is disclosed here. Its families:

- 5 direct
- 7 paraphrase
- 3 covers-terms (a distractor holds every question term)
- 3 paired (two values told apart by one term)
- 2 contradiction
- 10 unanswerable: 3 near-twin, 3 paired-absent, 2 absent attribute, 2 unknown subject

It replaces the 33 earlier held-out questions (families np, aa, nu). Their
corpus and answer key existed only in a scratch folder, which has since been
cleared, and their failures had been read by id. From now on an answer key
lives in the repository, never only in scratch.

**What runs it.** Two tests read the held-out file, `TestRecallRankingHeldOut`
(`data/eval`) and `TestAnswerability_HeldOut` (`internal/query`). Both skip
unless `MNEMOS_EVAL_HELDOUT=1` is set. `TestRecallHeldOutFamily_IsWellFormedAndDisjoint`
runs always: it only parses the file and runs no recall.

## Arms

- **strict:** the rule on `main` (#612).
- **candidate:** one change at a time, on the same commit otherwise.

Both arms run the lexical path (no embedder) unless a candidate is itself the
embedding arm. An embedding arm uses local Ollama `nomic-embed-text`
(`MNEMOS_RECALL_EVAL_OLLAMA_EMBED`). Step 3, an LLM judge, falls back to
strict when no provider is configured.

## Measures

- **#621** (`internal/query`, `Engine.Recall`, per set):
  - answerable citing gold;
  - wrong support (graded supported, citing no gold belief);
  - answerable graded insufficient, and among those, gold in the related list
    (the first five candidates sharing a term with the question);
  - unanswerable graded supported.
- **#605** (`data/eval`, the library recall path, per set):
  - top-1;
  - distractor ranked first;
  - recall@3 and recall@5;
  - MRR;
  - both sides of a contradiction in the top 5;
  - `retrieval.yaml` MRR as a regression check.

## Thresholds

**#621: a candidate passes only if all hold on the held-out set, candidate
against strict, each arm scored once:**

1. **R1:** unanswerable graded supported is **0 of 10**. One is a fail. This is
   not traded against anything.
2. **R2:** wrong support is **no higher** than strict's.
3. **R3:** answerable citing gold is **at least strict + 4** (of 20), and the
   candidate loses **at most 1** case that strict cites.

On the dev set the candidate must keep the floors `TestAnswerability_DevSuite`
pins: 0 of 5 unanswerable supported, at least 16 of 25 citing gold.

**#605: a ranking change passes only if all hold:**

1. **Dev, lexical arm** (deterministic, against the step-0 baseline below):
   - top-1 **≥ baseline + 3**;
   - distractor-first **≤ baseline − 3**;
   - recall@5 **≥ baseline**;
   - both sides of every contradiction in the top 5 (**3 of 3**);
   - `retrieval.yaml` MRR **≥ baseline**.
2. **Held-out, lexical arm:** top-1 **≥ strict's** and distractor-first **≤
   strict's**, each arm scored once.
3. A change that also moves answerability must pass #621's R1 and R2.

Why 3 cases: the lexical arm is deterministic, so there is no run-to-run noise.
But n is 25 and one author wrote every case, and the Dec 9 note already read a
3-case gap as within noise.

## Decisions

- **Pass:** the change may ship, measured as above and stated in its PR.
- **Fail:** it does not ship. The result is reported on the issue.
- **Closing on a negative result:** if the embedding arm (step 2) and, with the
  owner's go, the judge (step 3) both fail, #621 closes with that result and the
  cost of each method. #605 closes with its baseline and the reason: since #612
  a distractor is no longer handed out as evidence, and ordering matters only for
  which belief is cited and for the hook's ambient context.

## Cost (steps 2 and 3 run only with the owner's go)

| step | model calls | where | money |
|---|---|---|---|
| 0, 1 | none | | 0 |
| 2: embeddings | about 200 per configuration; at most 3 configurations on dev, then held-out once: about 700 | local Ollama | 0 |
| 3: judge | one batched call per question (its top 5): about 90 per run, dev then held-out once: about 180 | local qwen2.5:3b, or a hosted small model | 0 locally; about $0.10–0.30 hosted |

A shipped judge would add one LLM call to `query_knowledge` when an answer is
close but not supported. The recall hook does not grade answerability, so it
would not pay that call.

## Step 0: baseline on the dev set (lexical, strict, current main)

To be recorded in the next commit, from `TestAnswerability_DevSuite` and
`TestRecallRankingBaseline` on the commit named there. The held-out set is
not run.
