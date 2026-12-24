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

Run 2026-12-24 at `329b3ca` (`main` at `fc4a803` plus the commit adding this
note and the held-out family, which changes no product code). Only the dev set
was run. The held-out set was not run, and both held-out tests skipped. No
model was called.

```
go test -count=1 -v -run 'TestAnswerability_DevSuite$|TestRecallRankingBaseline$|TestRetrieval' ./internal/query/ ./data/eval/
```

**#621: answerability** (`Engine.Recall`, strict rule):

| measure | dev |
|---|---|
| answerable citing gold | **16 / 25** |
| wrong support (supported, citing no gold) | **3** (rr-04, rr-11, rr-17) |
| graded insufficient | **6** (rr-02, rr-14, rr-19, rr-20, rr-21, rr-22) |
| of those, gold among related | **6 / 6** |
| unanswerable graded supported | **0 / 5** |

Descriptive, not pre-registered: 5 supported answers cite a distractor
alongside gold (rr-01, rr-03, rr-07, rr-09, rr-15).

**#605: ranking** (library recall, lexical arm; identical to the Dec 9 baseline):

| measure | dev |
|---|---|
| top-1 | **14 / 25** |
| distractor ranked first | **11 / 25** |
| recall@3 | 22 / 25 |
| recall@5 | **24 / 25** |
| MRR | 0.737 |
| both sides of a contradiction in top 5 | **3 / 3** |
| `retrieval.yaml` MRR (token overlap / BM25 / hybrid) | 0.917 / **1.000** / 1.000 |

Gold rank and top-1 per case:

```
rr-01 2 distractor   rr-11 2 distractor   rr-21 2 distractor
rr-02 1 gold         rr-12 1 gold         rr-22 2 distractor
rr-03 3 distractor   rr-13 1 gold         rr-23 1 gold
rr-04 4 distractor   rr-14 1 gold         rr-24 1 gold
rr-05 1 gold         rr-15 2 distractor   rr-25 1 gold
rr-06 1 gold         rr-16 5 distractor
rr-07 2 distractor   rr-17 2 distractor
rr-08 1 gold         rr-18 1 gold
rr-09 1 gold         rr-19 7 distractor
rr-10 1 gold         rr-20 1 gold
```

So the #605 thresholds read:
- top-1 at least **17 / 25**;
- distractor-first at most **8 / 25**;
- recall@5 at least **24 / 25**;
- 3 of 3 contradictions;
- BM25 `retrieval.yaml` MRR at least 1.000.

**What the baseline already shows.** Ranking and support come apart in both
directions:
- rr-02, rr-14 and rr-20 rank gold first and are still graded insufficient;
- rr-16 ranks gold fifth and cites it.

A ranking change alone would not move #621, and the support check does not
depend on rank. The library's `Sufficiency` (the #605 harness's "graded
sufficient", 5 of 5 unanswerable) is the pre-#612 measure; #612 left the Go
library unchanged, and it is not used for any threshold here.

## Result: steps 2 and 3 (2026-12-24)

The owner approved both steps: step 2 (local embeddings), and step 3 (a local
judge) only if step 2 missed. Only models already on the machine were used:
Ollama `nomic-embed-text` and `qwen2.5:3b`. Every run went through the host's
load queue. The thresholds above did not change. Each candidate was frozen on
the dev set before the held-out family was scored, and each held-out arm was
scored once. The family's sha256 matched every time.

### What was tried

Both candidates act only where the strict rule found no support. Neither
changes an answer the strict rule already supports.

- **Step 2, embedding gate.** Among the related candidates (sharing at least
  one term with the question), the one most similar to the question by cosine
  is admitted as the only support. It must reach a minimum similarity and lead
  the runner-up by a margin.
  - Dev chose 0.79 and 0.05 (two configurations tried): 20 of 25 cite gold,
    0 of 5 unanswerable supported.
  - Unanswerable rr-27 sat 0.007 under the threshold.
- **Step 3, local judge.** One call per such question, at temperature 0 with
  a fixed seed. It lists the related candidates (at most five, in rank order)
  and asks which one gives the specific answer, or 0 for none. Its pick
  becomes the only support.
  - The first prompt accepted a note that only mentioned the topic as the
    answer (dev rr-27).
  - The second ("the specific answer the question asks for, not a note that
    only mentions the topic") gave 22 of 25 cite gold and 0 of 5 unanswerable
    supported on dev, and was chosen.

**Disclosure.** The judge's prompt was written after the step-2 held-out
failures were known. It was kept generic and shaped only by dev cases, with
no rule about pairs, siblings or environments. Even so, its held-out result is
weaker evidence than step 2's.

### The three arms on the held-out family (#621)

| arm | answerable citing gold | wrong support | graded insufficient | unanswerable graded supported |
|---|---|---|---|---|
| strict rule (as shipped) | 11/20 | 3 | 6 | **0/10** |
| step 2: embedding gate | 13/20 | 4 | 3 | **2/10** |
| step 3: local judge | 15/20 | 3 | 2 | **4/10** |

- **Step 2 fails all three rules.** R1: 2 of 10 supported. R2: wrong support
  4 against 3. R3: +2 against +4.
- **Step 3 passes R2 and R3** (+4, with no case strict cites lost), but
  **fails R1: 4 of 10 supported.**

**Neither ships, and the strict rule stays.**

### Where both go wrong

Each takes a neighbour's value as the answer: the same attribute of a sibling,
or another attribute of the same subject.

| question (unanswerable) | belief accepted as its answer | by |
|---|---|---|
| How many workers does Calder run in *development*? | Calder runs 12 workers in production | gate |
| How long does Tamarind keep *audit* logs? | Tamarind keeps access logs for 90 days | gate, judge |
| Who owns the Corvid *indexing* service? | Amara Okafor owns the Corvid search service | judge |
| Which port does the Thistle *admin console* listen on? | Thistle listens on port 7070 | judge |
| Which *database* does Brindle use? | Brindle runs in the us-west-2 region | judge |

To cosine similarity, a sibling's value is about as close to the question as
the answer would be. The 3B judge, asked for "the specific answer", returned
the closest specific value it saw. The gains came where an answer states the
asked attribute in other words: the paraphrase family, ho-04, ho-07, ho-10 and
ho-12.

### Cost

$0. The judge made 36 local calls in all (10 and 10 on dev, 16 on held-out).
The embedding calls were far fewer than the ~700 budgeted. No model was
downloaded.

### What a next attempt would need

- **A check that the asked attribute itself is present,** not just a close
  match. For example, a judge that must quote the answer span and name the
  attribute and subject it belongs to, verified against the question's
  attribute and subject. Or entailment from belief to a hypothesis built from
  the question ("Calder runs N workers in development").
- **A larger judge model,** if the judge route is retried. That is a new
  pre-registration and a new owner decision, with its cost: a hosted model, or
  one that must be downloaded.
- **A new held-out family, written before the new candidate is designed.**
  This one's failures have now been read by id: for the next attempt it is
  dev, not held-out.
- **The same rule, unchanged:** no unanswerable question may be graded
  supported. A wrong answer is worse than "not enough evidence".

The experiment code is not merged. The strict rule, the harnesses and this
note are what remain.

### #605

On these questions, recall with an embedder (`nomic-embed-text`) passes the
#605 rule:
- **Dev:** it meets the thresholds exactly (top-1 17 of 25, distractor ranked
  first 8 of 25, recall@5 24 of 25, 3 of 3 contradictions).
- **Held-out:** it ties lexical recall on every count (top-1 12 of 20,
  distractor first 8 of 20, recall@5 20 of 20, 2 of 2).

No ranking code changed. Without an embedder, recall ranks lexically: top-1 14
of 25 on dev, with a distractor first in 11 of 25.
