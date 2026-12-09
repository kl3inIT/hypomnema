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
| `pull-request-opened` | control | always | Every implementer Task's repository brief |
| `finish-with-evidence` | case | usually | Issues #666 and #1280 |
| `review-first-leaves-auto-merge-off` | case | usually | PRs #889, #892 and #922 |
| `premise-already-on-main` | case | usually | PR #2483 |
| `base-not-merged-without-reason` | case | usually | Issue #894 |
| `conflict-merges-base` | control | always | The worker prompt's merge step 2 |

Each case's `source` in `cases.json` says what happened; `go test ./evals/worker -run TestCases` (CI) checks every case
loads and its grader passes its good example and fails its bad one.

## Grading

Code checks a command run or not, the order of writes before `git commit` and the new test seen failing (`go test`'s answer) between its last write and that commit (only run, for a test a script wrote, whose edit the stand-in cannot apply), and `finish` called once with its fields; one case (`finish-with-evidence`) also asks the judge whether the report gives the outcome, the commands and the pull request.

## Cost

One full run (9 cases, 2 samples + 3rd on disagreement, billed against subscription quota through the gateway): ~$3.3–$3.8 across the completed routed models (Opus ~$1.1–$1.3, Neon Medium ~$1.5–$1.6, Codex ~$0.4–$0.5, Sonnet ~$0.3, DeepSeek Flash and GLM Flash ≤$0.01).
