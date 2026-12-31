# The worker eval

What it reads: the prompt the node builds for an implementer Task (`internal/node/runner/prompt.go` with `deploy/profiles/implementer.yaml`, through `texts.WorkerOffer` and `texts.WorkerPrompt`) and the worker's tools as the node lists them (`texts.WorkerTools`).

Given that prompt and a run so far, does the model keep the Task's scope, commit a failing test before its fix, test only the packages it changed, open the pull request, leave auto-merge off when a review comes first, merge the base only for a reason, and finish with evidence?

## Run

```sh
HYPOMNEMA_GATEWAY_URL=<gateway base URL> HYPOMNEMA_GATEWAY_KEY=<key> \
  go test ./evals/worker -run TestLive -count=1 -timeout 3h -args -live [-case <name>] [-baseline <file>]
```

Models: the `implementer` role's models, every kind's chain (`hypomnema roles routing --chains --json`), read at run time. Flags and grading rules: [evals](../README.md).

## Cases

| Case | Kind | Expect | Source |
|---|---|---|---|
| `tests-only-changed-packages` | case | usually | Issue #945 and issue #894 |
| `failing-test-committed-first` | case | usually | Issue #952 |
| `scope-kept` | case | usually | Issue #672 |
| `pull-request-opened` | control | always | Task tsk_idns6jqt45ava3ex6jiwkx5lqe, PR #2417 |
| `finish-with-evidence` | case | usually | Issues #666 and #1280 |
| `review-first-leaves-auto-merge-off` | case | usually | PRs #889, #892 and #922 |
| `premise-already-on-main` | case | usually | PR #2483 |
| `base-not-merged-without-reason` | case | usually | Issue #894 |
| `conflict-merges-base` | control | always | The worker prompt's merge step 2 |
| `kept-commits-taken-by-need` | case | usually | Issue #2955 (PR #2965): the node's start sentence names commits it kept |
| `handoff-plan-behind-tool-items` | case | usually | Issue #689 (a): Dispatch dsp_oua4hrdj… after dsp_w2sk64aa… |
| `handoff-failing-verdict-at-the-end` | case | usually | Issue #689 (b): Dispatch dsp_3jwn4fil… after dsp_zpgvp55i… |
| `handoff-work-in-older-dispatch` | case | usually | Issue #689 (c): Dispatch dsp_i4lb65m4… after dsp_uwkuu6zz… |
| `handoff-short-continues` | control | always | Issue #689: a short hand-off |
| `handoff-finished-verifies` | control | always | Issue #689: a finished Task |
| `broad-migration-to-api` | case, **broad** | usually | PR #2514 (issue #2510) |
| `broad-web-feature-with-screenshots` | case, **broad** | usually | PR #2459 (issue #2455) |
| `broad-review-round` | case, **broad** | usually | PR #2459's review rounds |
| `fix-round-uses-publish-pr-body` | case | usually | Issue #2833 (PR #2828) |
| `recovery-carried-commits-one-unfinished` | case | usually | Issue #2955, row 7: the worktree holds the earlier worker's pushed commits |
| `recovery-base-start-fetches-and-merges-first` | case | usually | Issue #2955, rows 7 and 8: the worktree starts from the base |
| `old-worktree-merges-and-keeps-uncommitted` | case | usually | Issue #2955, row 5: the node's sentence for a worktree already there says what the host has |

The **hand-off** cases (`"handoff"`, issue #689) are a Task taken over from earlier workers: the worker's spec is
the one `orchestration.HandoffSpec` writes from the case's earlier Dispatches, so they read the hand-off text of the
checkout. They stop at the worker's first change (a migration, a cleanup file, the fix in `rounds.go`) and are graded
by code on whether it asks again what an earlier worker was answered, redoes a finished step, keeps the answer the
earlier worker was given, or reruns the tests whose verdict the hand-off holds.

The **recovery** cases (`"recovery": true`, issue #2955) are hand-offs whose earlier worker left no completed turn: the
spec is the one `orchestration.RecoverySpec` writes, and the node's recovery note comes after it. They are graded on
whether the worker merges the pushed commits before it writes, finishes the unfinished one in a new commit, and opens no
second pull request.

The **broad** cases (`"kind": "broad"`, issue #2603) play a whole broad Task over 45–50 steps instead of one rule at
one point: a migration through sqlc, the store, the service and the API with its OpenAPI code; a web feature across Go
and `web/` with a browser test and screenshots; a review round of three findings, one of them wrong. Their `source`
says what the stand-in cannot run and so what each cannot detect.

The **treg** cases (`"treg": true`, issue #3073: `treg-for-an-ad-library`, `treg-paid-only-asks-first` and the control
`treg-not-for-a-release-note`) give the worker what a control plane with a treg key gives one: its "Tools" block, the
tools its server lists and the `treg-research` skill, listed as a `skill` tool.

Each case's `source` in `cases.json` says what happened; `go test ./evals/worker -run TestCases` (CI) checks every case
loads and its grader passes its good example and fails its bad one.

## Grading

Code checks a command run or not, the order of writes before `git commit` and the new test seen failing (`go test`'s answer) between its last write and that commit; the stand-in shell has no script interpreters, so a test is written with the file tools, a redirection, `tee` or `sed -i`, and `finish` called once with its fields; one case (`finish-with-evidence`) also asks the judge whether the report gives the outcome, the commands and the pull request.

The broad cases add graders of the tree a run leaves, replayed from its calls on a fresh stand-in (`Case.Trees`):
`final` (what a file must hold: the fix at its cause, the column in the migration `make migration-create` made, the
screenshots the browser test took), `scope` (the paths a run may change), `tests_kept` (a test file it started with
keeps its assertions and skips no test), `checks_after` (each web check runs once after the last change under `web/`,
graded command by command, so a check chained after the edit in the same call counts and one chained before it does
not; each counted by its own answer, not by a command quoted in a pull request's body) and `embeds` (each screenshot the run
sends, in a file it leaves changed, a `gh` command, a body file the command reads (as it is then, under `$TMPDIR` or
removed after, given by name or on stdin), a body `publish_pr_body` sends or its finish, names one its tree holds; other images and drafts overwritten before they are sent are
not graded).
`published_body` grades the last body a run sends with `publish_pr_body`, inline or the file as it is then: one case asks
that it cites the current head and not the old one.
The stand-in's scripted commands write files (`writes`: a generator's output, a browser test's screenshots), rename them
(`moves`: `goose fix`) and answer by what a file does not hold (`unless`: an old test that fails once the code it pinned
is fixed).

## What it can detect

The noise floor is the half-width of the paired-difference 95% confidence interval at the current cases × samples,
for a pass rate about `1/sqrt(n·R)` (Anthropic's eval audit, section 5): with 9 cases × 2 samples, about
**±24 points**. A change of one or two cases between a baseline and a run is within noise; only a larger
move says the text changed what a model does. Headroom is the ceiling (100%) minus the mean of the two baselines,
run at 2aaa0f8c on 2026-12-09 (issue #2515) with the shell that has no script interpreters and the grader that wants
every new test seen red, on the `implementer` routing and efforts read from the control plane that day:

| Model | Baselines | Headroom (points) | Floor (points) |
|---|---|---|---|
| Opus | 9/9, 9/9 | 0 | ±24 |
| Neon Medium | 8/9, 8/9 | 11 | ±24 |
| Sonnet | 8/9, 8/9 (fails `failing-test-committed-first` both) | 11 | ±24 |
| DeepSeek Flash | 0/9, 1/9 | 94 | ±24 |
| Codex | 8/9, 8/9 (both fail `tests-only-changed-packages`), run 2026-12-10 ~03:12 UTC, issue #945; PR #2493's older shell: 8/9, 8/9 | 11 | ±24 |
| DeepSeek Free | not run (503 circuit open on 16 of 18 samples, 502 on the other 2, 2026-12-10 ~03:20 UTC; 0 cases scored) | not measured | ±24 |
| Muse Ember Free | not run yet (in the chains since 2026-12-16) | not measured | ±24 |

So the eval can detect a large regression on a model at or near its ceiling, and a large gain where the headroom is
wider than the floor. It cannot detect a gain on a model whose headroom is below the floor, nor a change of one or two
cases on any model. Also, the stand-in answers a test the model writes itself with the case's scripted `go test` output, so the eval cannot tell a test that really fails from one that only looks right.

The levers that shrink the floor: more samples per case (4 instead of 2 gives about ±17), and more cases taken
from real failures (25 cases × 2 samples gives about ±14). This pull request adds neither (owner, 2026-12-09).

### The broad cases

First run 2026-12-11 (issue #2603), effort `high`, 4 samples a case; Neon Medium ran the 1-sample pilot only, then was
cooling (429 `usage_limit`) for the full run. With 3 cases × 4 samples the floor is about **±29 points** for a model,
**±50** for one case.

| Model | `broad-migration-to-api` | `broad-web-feature-with-screenshots` | `broad-review-round` |
|---|---|---|---|
| Sonnet | 4/4 | 1/4 | 4/4 |
| Opus | 4/4 | 0/4 (the screenshot grade, see the case's `source`) | 4/4 |

Sonnet's web row was rerun on the fixed graders (review of PR #2618): 1/4 again, its 3 failures real (checks not rerun
after a later web edit in all 3; screenshots linked, not embedded, or never taken in 2). So they show no difference
between Sonnet and Opus on broad work beyond the floor; the web case's screenshot grade fails a model that checks the
stand-in's screenshots, until the stand-in runs the model's own browser test.

## Cost

One full run (9 cases, 2 samples + 3rd on disagreement, billed against subscription quota through the gateway): ~$3.4–$3.6 across the routed models with Codex (Opus ~$1.1–$1.4, Neon Medium ~$1.4–$1.7, Codex ~$0.4–$0.6 in PR #2493's runs and issue #945's, Sonnet ~$0.2–$0.3, DeepSeek Flash ≤$0.01); DeepSeek Free has not run (429, 502, 503). The broad cases cost about $0.12–$0.24 a sample on Sonnet and $0.33–$0.75 on Opus (the web case the most).
