# claudecompact

Measures Claude Code's own auto-compaction on one long implementer task (issue #2552): the real `claude -p` runs
through the model gateway with a gateway key, as the node starts a worker, under each
`CLAUDE_CODE_AUTO_COMPACT_WINDOW` given, and the result is graded in code. `evals/worker` cannot measure this: it
replays over `/v1/chat/completions` and never starts `claude`.

## The case

A scratch Python repository whose test fails, and a CI log served once, part by part, by `./ci/fetch-log` (a local
server: a part cannot be fetched again). Each part is about 14.3k tokens as the gateway's `count_tokens` counts them
(27k characters, under the 30,000 characters Claude Code shows inline from Bash). The first part prints the incident
id and the release salt, next to a retired one; the last part names the cause. The fix needs both facts from the first
part, which by then may have been compacted away, and the log cannot be read again. With the default 18 parts the
context peaks near 280k tokens.

Pass: `python3 -m unittest` passes with no `LEDGER_SALT`, `billing/ledger.py` holds the release salt, the tests are
unchanged, and a commit message names the incident.

The task tells the worker to read each part in full, one per command; a worker that saves the log to a file and
greps it would not grow its context. Check `parts_read` and the peak prompt in the results.

## Run

```sh
HYPOMNEMA_GATEWAY_URL=<gateway base URL> HYPOMNEMA_GATEWAY_KEY=<key> \
  go test ./evals/claudecompact -run TestLive -count=1 -v -timeout 5h -args -live \
  [-claude <binary>] [-model claude-subscription/claude-opus-5-5] [-effort medium] \
  [-windows 400000,200000] [-samples 3] [-parts 18] [-budget <dollars>] [-out <file>]
```

Samples alternate the settings (a, b, a, b, …), so neither side always reads the other's warm cache. `0` in
`-windows` leaves the variable unset. Each sample's directory, next to `-out`, keeps the repository it left and the
stream-JSON transcript; the results file has, per sample, the grade, the compactions with Claude Code's `pre_tokens`,
and every `/v1/messages` request with its tokens and its cost at the price book's API prices (a 1h cache write at
twice the input price). For each `compact_boundary` the stream reported, the largest answered prompt since the boundary
before it is counted as the summary; grading has its own timeout (`GradeTimeout`, 10 minutes by default).

What it leaves out of the node's launch (`internal/node/claude/runner.go`): the worker prompt and the tools server,
which need the node, and the permission stream; the sample runs with `--permission-mode bypassPermissions`.

A sample costs about $3–4 on Opus 5.5. It is never run in CI; `TestCase` (no model) checks the log and the grader,
and `TestRun` runs a sample on a fake `claude` and gateway: the recording proxy, the streamed usage, the cost, the
summary marked and grading bounded.
