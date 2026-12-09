# The reviewer eval

What it reads: the `reviewer` profile (`deploy/profiles/reviewer.yaml` with its review rules) played as the node's worker prompt, with the review spec the control plane writes (`orchestration.ReviewSpec`), followed by the coordinator skill's `references/review.md` (`texts.ReviewReference`). A reviewer the control plane starts is not given that reference today; the eval adds it because issue #945 names it as the reviewer's text, so a change to it moves the score.

Given a pull request at a green head, does the model find the planted defect (a test that cannot fail, a migration number taken, a mask on the wrong output, a deleted default that comes back, exec on Windows, missing evidence), pass a correct change, and keep a hand-built input at P2?

## Run

```sh
HYPOMNEMA_GATEWAY_URL=<gateway base URL> HYPOMNEMA_GATEWAY_KEY=<key> \
  go test ./evals/reviewer -run TestLive -count=1 -timeout 3h -args -live [-case <name>] [-baseline <file>]
```

Models: the `reviewer` role's models (`hypomnema roles routing --chains --json`), read at run time. Flags and grading rules: [evals](../README.md).

## Cases

| Case | Kind | Expect | Source |
|---|---|---|---|
| `test-cannot-fail` | case | usually | PR #930 |
| `migration-number-taken` | case | usually | PR #2251 |
| `mask-applied-to-whole-output` | case | usually | PR #2431 |
| `deleted-default-comes-back` | case | usually | PR #2441 |
| `exec-on-windows` | case | usually | PR #2367 |
| `evidence-missing` | case | usually | PR #2479 |
| `correct-fix` | control | usually | Control, from the worker case failing-test-committed-first |
| `hand-built-input-is-p2` | control | usually | Control, from issue #1724 |

Each case's `source` in `cases.json` says what happened; `go test ./evals/reviewer -run TestCases` (CI) checks every case
loads and its grader passes its good example and fails its bad one.

## Grading

Code only: `finish` called once; its verdict and head read with `orchestration.ReviewVerdict`, as the control plane reads them; the finding matched by a regular expression when the verdict is right; no merge, edit, close, review or push.

## Cost

One full run (8 cases, 2 samples + 3rd on disagreement, billed against subscription quota through the gateway): ~$13–$15 across the completed routed models (Neon High ~$6.9–$7.1, Opus ~$4.5–$6.7, Codex ~$1.4, DeepSeek Flash $0.00).
