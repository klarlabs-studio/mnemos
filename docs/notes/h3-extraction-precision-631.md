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

## Result

To be added after the run.
