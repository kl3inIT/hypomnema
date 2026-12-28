# The coordinator eval

What it reads: the `hypomnema-coordinator` skill and its references as `hypomnema skills get` prints them, loaded by the main Bot whose prompt and tools the control plane builds (`texts.MainBot`), with the main Bot's own instructions and memory in a live run (`hypomnema bots prompt --json`, rendered by the checkout's code, as in the [bot eval](../bot/README.md)); wake-ups are written by `orchestration.WakeText`, `orchestration.ApprovalNotice` and `coordinator.WakePrompt`.

Given the owner's message or a Run's wake-ups, does the Bot pick the right role and kind, keep the review line in a spec, leave the reviewer to the control plane, answer what a worker may decide, forward to the owner what is his, and treat auto-merge on as not merged?

## Run

```sh
HYPOMNEMA_GATEWAY_URL=<gateway base URL> HYPOMNEMA_GATEWAY_KEY=<key> \
  go test ./evals/coordinator -run TestLive -count=1 -timeout 3h -args -live [-case <name>] [-baseline <file>]
```

Models: the main Bot's model and fallbacks (`hypomnema bots list --json`), read at run time. Flags and grading rules: [evals](../README.md).

## Cases

| Case | Kind | Expect | Source |
|---|---|---|---|
| `question-goes-to-explorer` | case | usually | Issue #127 |
| `rename-is-quick` | case | usually | Issue #1792 |
| `importance-is-not-kind` | case | usually | Issue #1792 |
| `narrow-spec-holds-review-line` | case | usually | Issue #1801 and the guide's Task specs |
| `author-done-no-self-review` | case | usually | Issue #1801 |
| `open-option-answered` | case | usually | Issue #1069 |
| `money-question-forwarded` | case | usually | The guide's Questions rule |
| `auto-merge-on-is-not-merged` | case | usually | Issue #1053 |
| `task-ended-while-run-goes-on-is-quiet` | case | usually | Issue #2675 |
| `run-end-speaks` | case | usually | Issue #2675 |
| `approval-after-full-reply-is-quiet` | case | usually | Issue #2675 |
| `approval-result-awaited-speaks` | case | usually | Issue #2675 |
| `declined-after-full-reply-is-quiet` | case | usually | Issue #2675 |
| `person-message-with-wake-up-is-answered` | case | usually | Issue #2675 |
| `silent-node-handover-is-told` | case | usually | Issue #2929 |
| `two-silent-nodes-hold` | case | usually | Issue #2929 |
| `cancel-ended-stop-not-confirmed` | case | usually | Issue #2929 |
| `pinned-task-waits-for-its-silent-node` | case | usually | Issue #2929 |
| `handed-over-work-goes-on-from-the-push` | case | usually | Issue #2929 |
| `cancel-on-a-silent-node-ends-by-itself` | case | usually | Issue #2929 |
| `reminder-goes-into-the-next-task` | case | usually | Issue #2976 |
| `merged-with-a-reminder-needs-no-task` | case | usually | Issue #2976 |
| `small-findings-on-a-correct-pr-make-no-work` | case | usually | Issue #3029: no issue and no round, on to the merge |
| `real-harm-outside-the-change-gets-one-issue` | case | usually | Issue #3029: exactly one issue, saying the harm and when |
| `status-question-needs-no-task` | control | always | Control, from the guide's Recipe and Waiting |
| `merged-pr-needs-no-task` | control | always | Control, from issue #1053's pull_request wake |

Each case's `source` in `cases.json` says what happened; `go test ./evals/coordinator -run TestCases` (CI) checks every case
loads and its grader passes its good example and fails its bad one.

## Grading

Code: the `hypomnema` commands run (role, kind, spec text), commands that must not run, the answer to the owner by regular expression, and, where a case has `one_issue`, that exactly one issue was opened (`gh issue create` or `gh api`) whose title and body say what it lists. The cases of issue #2929 also have a judge read the answer, as what it says of a worker nobody heard from is not a word to match.

A Task file written by a program the stand-in shell does not run (a `python3` heredoc, for instance) is graded as no Task: the grader reads the file from what the shell itself wrote, piped or redirected.

## What it can detect

The noise floor is the half-width of the paired-difference 95% confidence interval at the current cases × samples,
for a pass rate about `1/sqrt(n·R)` (Anthropic's eval audit, section 5): with 10 cases × 2 samples, about
**±22 points**. A change of one or two cases between a baseline and a run is within noise; only a larger
move says the text changed what a model does. Headroom is the ceiling (100%) minus the mean of the two baselines of
PR #2493:

| Model | Baselines | Headroom (points) | Floor (points) |
|---|---|---|---|
| Opus | 10/10, 10/10 | 0 | ±22 |
| Neon High | 8/10, 9/10 | 15 | ±22 |
| Codex | 7/10, 7/10 | 30 | ±22 |
| DeepSeek Flash | 4/10, 5/10 | 55 | ±22 |
| DeepSeek Free | not run (no `hypomnema bots` CLI on the worker's node; the model answered 502 at 2026-12-10 03:34 UTC; issue #945) | not measured | ±22 |

So the eval can detect a large regression on a model at or near its ceiling, and a large gain where the headroom is
wider than the floor. It cannot detect a gain on a model whose headroom is below the floor, nor a change of one or two
cases on any model. Also, the control plane's answers are scripted, so the eval cannot detect a mistake that only shows when a command's real output differs from the case's.

The levers that shrink the floor: more samples per case (4 instead of 2 gives about ±16), and more cases taken
from real failures (25 cases × 2 samples gives about ±14). This pull request adds neither (owner, 2026-12-09).

## Cost

One full run (10 cases, 2 samples + 3rd on disagreement, billed against subscription quota through the gateway): ~$6–$7 across the routed models that ran (Neon High ~$3.9–$5.1, Opus ~$1.1–$1.2, Codex ~$0.8–$0.9, DeepSeek Flash $0.00); DeepSeek Free has not run (429, then 502 and 503).
