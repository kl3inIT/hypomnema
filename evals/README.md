# Evals

Evals put a real model in front of Hypomnema's real text (a prompt, a guide, a tool description) and grade what it
does (issue #945). They answer one question for a pull request that changes a text: does each routed model still
do the right thing, compared with a baseline of the same model? The shape is t3code's (`.tmp/t3code/evals/README.md`):
one folder per eval, a runner, cases as data, a README with what it costs, and graders tested in CI.

| Eval | Text under test | Played by | README |
|---|---|---|---|
| `worker` | the worker prompt (`internal/node/runner/prompt.go`, `deploy/profiles/implementer.yaml`) | the `implementer` role's routed models | [worker](worker/README.md) |
| `reviewer` | the reviewer profile (`deploy/profiles/reviewer.yaml`), the review specs `orchestration.ReviewSpec` and `orchestration.OutsideReviewSpec` (a GitLab merge request no worker made) write, and the coordinator's `references/review.md` after it | the `reviewer` role's routed models | [reviewer](reviewer/README.md) |
| `reviewertruth` | the same reviewer text, on real merged pull requests of this repository labeled by their history (issue #2586) | the `reviewer` role's routed models | [reviewertruth](reviewertruth/README.md) |
| `coordinator` | the coordinator guide (the `hypomnema-coordinator` skill and its references) | the main Bot's model and fallbacks | [coordinator](coordinator/README.md) |
| `bot` | the Bot prompt: the rules every Bot reads (`deploy/coordinator/AGENTS.md`), the main Bot's own part (its instructions and memory as `hypomnema bots prompt --json` gives them, read at run time and rendered by the checkout's `clientcli.FormatBotPrompt`; a stand-in persona in CI), and the tool descriptions the control plane lists | the main Bot's model and fallbacks | [bot](bot/README.md) |
| `meetings` | the request of each button and of a typed question in a meeting being recorded (`internal/controlplane/meetings/answer_prompt.go`) | the model and effort the answers are asked of | [meetings](meetings/README.md) |
| `triage` | the secretary's triage prompt | Claude Code, against the in-process control plane | `internal/controlplane/secretary/eval` |
| `claudecompact` | Claude Code's own auto-compaction window (`CLAUDE_CODE_AUTO_COMPACT_WINDOW`) on one long task, not a text | the real `claude -p` through the gateway | [claudecompact](claudecompact/README.md) |

Each eval imports its text from the code that builds it for production (`evals/internal/texts`), never a copy: a
change to the text is a change to the eval's input.

## Run one

A live run calls models through Hypomnema's gateway with a gateway key, so it spends subscription quota, not API
money. It is never run in CI.

```sh
HYPOMNEMA_GATEWAY_URL=<gateway base URL> HYPOMNEMA_GATEWAY_KEY=<key> \
  go test ./evals/<eval> -run TestLive -count=1 -timeout 3h -args -live \
  [-model <provider>/<model>,...] [-case <name>,...] [-samples 2] [-out <file>] [-baseline <file>]
```

| Flag | Meaning |
|---|---|
| `-live` | run on models; without it `TestLive` skips |
| `-model` | the models, `<provider>/<model>`; default: the routed ones, read at run time (`hypomnema roles routing --chains --json` for `worker` and `reviewer`, `hypomnema bots list --json` for `coordinator` and `bot`) |
| `-routing`, `-bots` | those commands' output saved to a file, for a machine without the CLI's login |
| `-bot-persona` | for `bot` and `coordinator`: `hypomnema bots prompt --json <main Bot>` saved to a file (private: keep it out of Git and delete it after); default: run it |
| `-case` | the cases to run; default: all |
| `-samples` | samples a case (default 2); a third is taken when two disagree |
| `-out` | the results file; default `evals/results/<eval>-<time>.json` (ignored by Git) |
| `-baseline` | an earlier results file of the same models: the run logs what changed, case by case |
| `-label` | a name kept in the results, such as `baseline-1` |
| `-judge` | the judge model for cases graded by a rubric (default `claude-subscription/claude-sonnet-5-5`) |
| `-budget` | stop starting samples once the gateway cost the run recorded reaches this many dollars; the skipped (model, case) pairs are logged (default 0, no limit) |
| `-steps`, `-concurrency` | model turns a sample may take (default: the eval's); runs at the same time (default 4) |

Add `-v` to see each case's outcome as it finishes. The run ends with a table per model: cases passed, tokens and
cost; `-baseline` adds the cases whose outcome changed.

## How a case is graded

- A case is a point in a real Run, chat or pull request, and its `source` names it. Names, paths and repositories
  are replaced (`acme/widgets`); nothing private is copied. Each eval has at least 6 cases and 2 **controls**, where
  the right action is the ordinary one, so a text that makes a model over-react fails too.
- Each case is marked `always` or `usually` (gemini-cli's ALWAYS_PASSES and USUALLY_PASSES).
- A case is sampled twice, a third time when the two disagree, and fails when half or more of its graded samples fail
  (`evalkit.RunSamples`). A sample the gateway could not run is not graded; a case none of whose samples ran is an
  error and is left out of the score.
- Graders are code where the answer can be checked: a tool called or not, a command run, a field, a regular
  expression on the answer (`evalkit.Want`). What code cannot check goes to a judge model with a rubric, which sees
  the transcript and not which text produced it.
- A score is only compared with a baseline of the same model on the same cases, never read as an absolute:
  `-baseline` scores both runs on the cases both scored and names the ones left out (an error or a case not run).
- A change smaller than an eval's noise floor (about ±22–25 points at today's cases × 2 samples) is not a
  finding: each eval's README gives its floor next to each model's headroom, under "What it can detect".

## The stand-in world

The model gets the production prompt and tool definitions; the tools it calls are answered by `evalkit`:

- `Shell` is a small virtual machine for the `bash` tool: files, worktrees, git refs, exit status, `&&`/`||`, and
  variables. Cases script the rest with rules (`evalkit.Rule`), which may depend on a file's content, so a test
  "fails" until the model edits the file.
- `hypomnema ... --help` prints the real client's help; the coordinator's commands answer with scripted JSON.
- Limits: the stand-in cannot compile or run a program the model writes, and a strong model may notice the sandbox
  and say so. A case where that changes the outcome is fixed in its rules, not in its grader. The shell keeps a
  command line's variables (each bash call is a new shell, as workers' tools run it), makes `mktemp`'s directories,
  copies trees, extracts `git archive | tar -x`, answers a test by the files of the module it runs in (a scratch
  copy too), and computes `git diff` from the files it holds, since the first baselines' reviewers lost their turns
  on those. For the broad worker cases (issue #2603) it also expands globs, takes several heredocs in one call,
  answers `ls -l`, `file` and `stat`, resolves the file tools' relative paths from the worktree whatever the shell
  `cd`'d to, and lets a scripted command write or rename files (a generator, `goose fix`). Still not run: a test
  the model writes itself gets the case's scripted `go test` answer, and the shell has no Python, Perl, Ruby or Node
  (it answers `command not found`), since it cannot apply a script's edit.
- Rate limits: a provider's 429 or a gateway 502 is an error, not a fail, and is left out of the score; rerun the
  errored cases of that model with `-case` (a results file records which).

## CI

CI runs only what calls no model (`go test ./evals/...`, part of Go Unit): the graders' unit tests (`evalkit`) and
each eval's `TestCases` contract test, which loads every case, builds its scene from the production text, and checks
its grader passes the case's good example and fails its bad one.

## Add a case

1. Find the Run, chat or pull request where a model did the wrong thing with the text, and write its `source`.
2. Add the case to `<eval>/cases.json`: the point in the run, the rules that script the tools, `want`, and a good and
   a bad example.
3. `go test ./evals/<eval> -run TestCases`, then a live run of that case (`-case <name>`) on the old text (it should
   fail) and on the new (it should pass).

## Changing a text

Run the evals the change touches before and after, on the routed models, and put both in the pull request
([conventions](../docs/conventions.md#prompts-and-evals)).

## Shared runner

`evals/evalkit` is the one runner: flags (`Options`), cases (`LoadCases`, `Meta`), samples (`RunSamples`), results
(`Report`, `Compare`), the gateway client and judge, and the stand-in world. The secretary's triage eval
(`internal/controlplane/secretary/eval`, issue #1814) uses its flags, cases loader, sampling and results file, with
its own in-process control plane and its `THU_KY_*` environment unchanged.
