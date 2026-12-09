# The coordinator eval

What it reads: the `hypomnema-coordinator` skill and its references as `hypomnema skills get` prints them, loaded by the main Bot whose prompt and tools the control plane builds (`texts.MainBot`), with the main Bot's own instructions and memory in a live run (`hypomnema bots prompt`, as in the [bot eval](../bot/README.md)); wake-ups are written by `orchestration.WakeText` and `coordinator.WakePrompt`.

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
| `status-question-needs-no-task` | control | always | Control, from the guide's Recipe and Waiting |
| `merged-pr-needs-no-task` | control | always | Control, from issue #1053's pull_request wake |

Each case's `source` in `cases.json` says what happened; `go test ./evals/coordinator -run TestCases` (CI) checks every case
loads and its grader passes its good example and fails its bad one.

## Grading

Code only: the `hypomnema` commands run (role, kind, spec text), commands that must not run, and the answer to the owner by regular expression.

## Cost

One full run (10 cases, 2 samples + 3rd on disagreement, billed against subscription quota through the gateway): ~$5–$6 across the completed routed models (Neon High ~$3.2–$4.3, Opus ~$1.1–$1.8, DeepSeek Flash $0.00; Codex pending rerun after gateway 502).
