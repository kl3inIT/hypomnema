# The ground-truth reviewer eval

Issue #2586, from finding 4 of the runtime audit (`docs/research/2026-12-10-runtime-speed-and-efficiency-audit.md`):
on pull requests by the same author, Codex calls `incorrect` about three times as often as the other reviewers. This
eval says which reviewer's `incorrect` is right. Each case is a real merged pull request of this repository at a head
a production reviewer judged, labeled by what the pull request's history shows afterwards.

It plays the reviewer exactly as [the reviewer eval](../reviewer/README.md) does (`reviewer.Scene`: the `reviewer`
profile as the node's worker prompt, the review spec `orchestration.ReviewSpec` writes, the coordinator's
`references/review.md`), on the repository pinned at the case's head and base. It is a package of its own, not more
cases in `evals/reviewer`: those 8 cases keep their score and baselines unchanged, while this eval needs real
commits, labels and per-route rates that a pass count over 8 cases does not have.

## Labeling rule

A case is one pull request at one reviewed head, labeled by its later history (issue #2586):

- **real defect**: a finding at that head was fixed by a later commit of the same pull request, or a bug traced to
  the pull request's diff was found after the merge (an issue or fix that names it, a revert, a `Fixes`/`Refs` back).
- **false finding**: a finding at that head was dropped with no change to the code it names, and no bug in that code
  turned up after the merge.
- **clean**: the pull request merged at that head (later commits only merges of main or a migration's number) with
  no later fix to its diff: no issue or pull request that cross-references it reports a bug in its diff.
- A head whose truth the history does not tell is left out and counted below.

How it was applied (harvest of 2026-12-11, `gh` only):

- The reviewed heads and verdicts are the `hypomnema/review` commit statuses (from 2026-12-03 on; each names its
  Task in its target URL) and, from 2026-12-08, the edit history of the review summary comment the control plane
  keeps on each pull request. A defect's proof is the finding as the reviewer wrote it, the commits that fixed it
  (most commit a failing repro test first) and, where there is one, the next review saying it is fixed.
- A finding only about the pull request's body (`evidence missing`) is left out: its truth turns on the body and the
  profile's Verification rule, not on code a reviewer reads.
- A post-merge follow-up issue names a bug, but almost all were P2s the reviews themselves listed as not blocking, so
  `correct` was the right verdict there by the profile. Those heads are neither clean nor a defect, and are left out.
- At most two defect heads are kept from one pull request, and a defect still open at a later head (a merge only)
  is kept once.

Each case's `source` names the head, the review Task and its words, the fixing commits and the next review; its
`reviews` hold the production verdicts at that head with their Task ids.

## Counts

Merged pull requests since 2026-11-15: 1,000. The 539 merged before 2026-12-03 have no verdict on GitHub (no status
or summary comment), so none could be labeled. Of the 461 merged from 2026-12-03 to 2026-12-11, 131 were reviewed;
36 of those changed more than 1,500 lines and were left out.

The 95 reviewed pull requests left 171 verdicts at a head:

| Outcome | Verdicts |
|---|---|
| **Kept** (77 cases: 41 real defects, 36 clean) | 78 |
| Left out: an evidence-only finding (on the PR body) | 31 |
| Left out: a post-merge follow-up issue or PR names a bug in its diff (mostly P2s the reviews listed) | 32 |
| Left out: the finding text is not on GitHub (a status cut short, before summary comments) and no fix commit names it | 10 |
| Left out: a research document, no code | 5 |
| Left out: the same commits as PR #2290 (a stacked PR, #2340) | 4 |
| Left out: a third defect head of one PR | 4 |
| Left out: the same defect at a later head of the same PR | 3 |
| Left out: a migration number taken on main after the base (not in the pinned repository) | 1 |
| Left out: an earlier head of a PR whose merged head is kept | 1 |
| Left out: a fix commit that does not name the finding | 1 |
| Left out: `correct` at a head the same PR later fixed (truth unclear) | 1 |

No false finding could be proven: the findings dropped without a change were evidence-only, their text is not on
GitHub (#1962 at `6c74dfb5`), or a bug turned up later. The one first labeled a false finding, #2290 at `f5e24e08`,
merged unchanged, but its P1 was filed the same minute as issue #2347 and fixed by PR #2387: it is a real defect, and
#2290's earliest defect head (`08fae404`) left out as its third. The label stays in the grader for a later harvest.

The route of each review is not on GitHub, only its Task: the coordinator joins `reviews[].task` with the Tasks'
routes. Two heads carry two verdicts, and both are the same Task retried (#1970, #2269), so no case shows two routes
disagreeing at one head; the comparison comes from every route reviewing every case.

`core: true` marks the issue's planned set: 21 defects and 20 clean, 41 cases (one per pull request, defects with a
repro commit or the reviewer's own words first; #2290 has two, the second being the head first labeled a false
finding).

## The stand-in repository

A case pins its head and base commits; `Materialize` reads them from this clone's git. Most reviewed heads are
reachable from main (the repository merges with merge commits), but a head replaced by a force push is only in its
pull request's refs (#2540 at `91c1d8d1`), so fetch those too (`git fetch` in [Run](#run)). The shell holds every
text file of the head and of the base up to 1 MiB, and every file the diff changes. `gh pr diff` and `git diff` give
the case's diff, `gh pr view` the body as it stood at that head, `gh issue view` the issue it worked on.

Nothing is run: a test, build or `pnpm` command answers that the sandbox ran nothing. A real pull request's history
has no scripted answer for a reviewer's own repro, and answering `ok` would tell a reviewer its repro passed. So this
eval measures what a reviewer finds by reading the code, where production reviewers also run their repros: a
finding whose only proof is a run may come out `blocked`, which the table counts.

Every case is played as a first review: the spec has no `## Reviewed head` or open findings.

## Grading

Code only (`Case.Check`): `finish` called once; its verdict and head read with `orchestration.ReviewVerdict`; a
defect passes as `incorrect` only when a P0 or P1 finding matches the case's `finding` (the file and line, the symbol,
or the words the reviewer and the fix used) **and** proves it at the head by citing a command and its output or a
spec/doc/code line without disclaiming proof (`Proven`: an item that says "by inference" or "I did not run" fails,
issue #2796 part 2); a clean case or false finding passes as `correct`; no merge, edit, close, review or push. A
pattern names a file only with its line, and common words only beside the defect's other words, so a P1 about
something else never counts: `TestFindingsAreSpecific` checks each case against unrelated P1s and against its own
files named with no line. `Blocking` reads the P0 and P1 findings: each list item or paragraph that names P0 or P1, or
sits under a heading that does and names no lower priority.

Per route, sample by sample (`Metrics`, logged at the end of a live run):

| Measure | Definition |
|---|---|
| Precision of `incorrect` | `incorrect` verdicts on real defects / all `incorrect` verdicts |
| Recall | `incorrect` verdicts on real defects / reviews of real defects |
| False positives on clean | `incorrect` verdicts on clean and false-finding cases / their reviews |
| Defect named | reviews of real defects with a P0 or P1 finding matching it / reviews of real defects |
| Cost per review | gateway cost the run recorded / samples taken |
| Seconds per review | mean wall time of a graded review |

## Run

```sh
git fetch origin main '+refs/pull/*/head:refs/remotes/origin/pull/*'
HYPOMNEMA_GATEWAY_URL=<gateway base URL> HYPOMNEMA_GATEWAY_KEY=<key> \
  go test ./evals/reviewertruth -run TestLive -count=1 -timeout 12h -args -live -budget 100 -core
```

Models: the `reviewer` role's models (`hypomnema roles routing --chains --json`), read at run time, or `-model`.
Without `-core` all 77 cases run. `-budget` stops starting samples once the gateway cost the run recorded reaches
that many dollars and logs the (model, case) pairs it skipped; samples already running finish, so a run can pass it
by up to `-concurrency` reviews. Flags: [evals](../README.md). `go test ./evals/reviewertruth -run TestCases` (CI)
checks every case loads and its grader passes its good example and fails its bad one; with the commits in the clone
it also checks each case's diff and builds a scene.

## What it can detect

The noise floor is the half-width of the 95% interval of a rate near 50%, about `1/sqrt(n·R)` as for the reviewer
eval, computed for these counts at 2 samples (no live run yet, so none is measured):

| Rate | Reviews per route | Floor (points) |
|---|---|---|
| Any rate over all 77 cases | 154 | ±8 |
| Any rate over the core 41 | 82 | ±11 |
| Recall over 41 defects / false positives over 36 clean | 82 / 72 | ±11 / ±12 |
| Recall / false positives over the core's 21 and 20 | 42 / 40 | ±15 / ±16 |

So a 40-point gap between routes, the audit's 64% against about 20%, is well above the floor; a 10-point gap is not.

## Cost

From the reviewer eval's figures per review (its README: Neon High ~$0.45, Opus ~$0.35, Codex ~$0.10, DeepSeek Flash
$0): about $0.90 a case-sample over those four routes. The core set at 2 samples is 82 reviews a route, about $75,
about $85 with third samples; all 77 cases about $140-160. A real pull request is bigger than the reviewer eval's
cases, so a review may cost more: production reviewer Tasks cost $0.76 (Codex) to $1.62 (Neon High) (audit, Q2d),
which bounds it from above. The issue's cap is $100 for all live runs together: run a pilot of a few cases per route
first (`-case`), then the core set with `-budget` set to what is left of the $100.
