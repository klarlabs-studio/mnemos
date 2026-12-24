# H3: extraction precision on the Phase B held-out split (#631)

Written 2026-12-24, before the held-out split was scored for extraction. #441
pre-registered H3 as "extraction precision ≥ 0.85 against the gold atomic
claims", marked "proposed; confirm before the first Phase B run". It was never
confirmed, and no extraction score on the held-out split is on record. This
note fixes the rule before the one scoring run.

## Measure

- **Primary:** precision of the **live** stored claims of each held-out
  episode against its gold atomic claims. Live means not deprecated, not
  merged and not closed in valid time, as the Phase B addendum decided on
  #441. Computed by `benchmarks/phase_b/score.py`: deterministic matching
  (`match_claims`, token similarity at 0.5), with a bootstrap 95% CI (10,000
  resamples, seed 441).
- **Reported, not deciding:** recall; precision over every claim linked to
  the episode (`all_linked`); precision at the matching thresholds 0.4 and
  0.6; extraction agreement (κ) between the two labellers.
- **Split:** the 66 held-out items of the golden sample (200 episodes, seed
  441). Scored once.

## Rule (three outcomes)

- **Supported:** the 95% CI's lower bound is at least 0.85.
- **Not shown:** the point estimate is at least 0.85, but the CI reaches below.
- **Fails:** the point estimate is below 0.85.

On "fails" or "not shown", the report names the two or three most common kinds
of wrong claims (stored claims that match no gold claim), described in general
terms. No claim text is published, only numbers.

## What it measures, and on what

- It judges the claims **as stored in the snapshot brains on 2026-11-21**,
  written over months by whichever extractor version ran at the time. It does
  not measure today's extractor. The narration pruning that followed
  (`prune --narration`, #565) is not applied.
- The gold is **a model's**: pass 1 by Claude Sonnet 5.5 on all 200 items,
  checked by a second model (Claude Haiku 5.5, pass 2, 50 items, 18 of them
  held out). There are no human extraction labels; the owner labelled truth
  only.
- **No model call:** stored labels are scored against stored claims. The
  golden set stays in private storage.

## Result (scored once, 2026-12-24)

| measure | value |
|---|---|
| **precision, live claims (H3)** | **0.671**, 95% CI [0.529, 0.904] |
| live claims stored / matched to gold | 140 / 94 (18 matches from labeller links) |
| recall, live claims | 0.266 [0.170, 0.366] |
| precision, all linked claims | 0.676 [0.534, 0.906] |
| precision at matching threshold 0.4 / 0.6 | 0.686 / 0.543 |
| extraction agreement between the two labellers | κ 0.84 (84 matched pairs) |

**H3 fails:** the point estimate is below 0.85. Its pre-registered consequence
("#445 moves ahead of #444") is moot, because #445 is closed.

These numbers judge the claims as stored in the snapshot brains on
2026-11-21, not today's extractor. The gold is a model's (Claude Sonnet 5.5),
checked by a second model (Claude Haiku 5.5); there are no human extraction
labels.

**Correction to the measure above.** `score.py` treats a claim as live when it
is neither deprecated nor merged; it does not check valid-time closure. No
live held-out claim has a valid-time end, so no number changes.

**What the 46 unmatched live claims are**, described in general terms (no
claim text is published):

| kind | count |
|---|---|
| the agent narrating its own steps and status ("now pushing", "waiting on a lock", "let me check") | 34 |
| session and harness text taken as facts (resume instructions, notes about the session, a remark about the user's message) | 7 |
| lead-ins and fragments whose content was never captured (a sentence ending in a colon, a stray list) | 4 |
| a plausible fact the gold does not contain | 1 |

Two episodes contribute 34 of the 46, which is why the interval is wide.

**What follows.** The failure is almost entirely conversational pollution, not
wrong facts. Those are the kinds `extract.IsJunk`, `prune --narration`
(#565) and the harness-text stripping target, and they were added or
extended after much of this brain was written. A cheap next measurement,
with no model calls: how many of these 46 today's filters would drop. That
says whether the remaining work is in the filters or only in pruning old
brains.
