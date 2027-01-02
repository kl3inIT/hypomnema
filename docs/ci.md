# Continuous integration

[CI](../.github/workflows/ci.yml) runs on ready pull requests (`opened`, `synchronize`, `reopened`, `ready_for_review`, skipping drafts; issue #2830), pushes to `main`, and manual dispatches.
`Changes` skips downstream jobs for changes confined to Markdown or `docs/`.
On pull requests it reads changed files from the GitHub API without checking out the repository,
and filters jobs by surface (`go`, `web`, and `web_server`, issue #2209):
Go jobs (`Static`, `Unit`, `Race`) run on Go/shared/migration/OpenAPI/tooling/CI changes;
web client jobs (`Web checks`, `Web e2e`) run on `web/**`, `api/openapi.yaml`, `Makefile`, or `.github/**` changes;
`Web e2e (server)` runs on `web/**`, `api/**`, `internal/controlplane/**`, `internal/shared/**`, `examples/plugins/**`, `go.mod`, `go.sum`, `Makefile`, or `.github/**` changes;
and `Web build` runs whenever `web`, `web_server`, `macos` or `windows` is active.
On non-docs pushes to `main` and manual dispatches, every surface runs, except the macOS and Windows jobs:
`Swift API client` runs only when `api/openapi.yaml`, `apps/shared/**`, `Makefile` or `ci.yml` changes,
on `main` too, and on manual dispatches (issue #2611);
`Mac app` runs only when `apps/macos/**` or `apps/shared/**` changes,
on `main` too, and on manual dispatches (issues #2316, #2611);
`Windows app` runs only when `apps/windows/**` changes, on `main` too, and on manual dispatches, with `Web build` for the web client it serves (issue #2298).
`Node on Windows` runs only when `cmd/hypomnema-node/**`, `internal/node/**`, `internal/shared/**`, `internal/e2e/**`, `go.mod`, `go.sum` or `ci.yml` changes, on `main` too, and on manual dispatches (issues #2364, #2375).
On pushes to `main` `Changes` diffs the checked-out repository.
`Required` is the branch protection check. It runs after every check, including
the Unit, Race and browser matrices. It requires every job whose surface gate is active to succeed
and every gated-off job to be skipped.
A failed, cancelled, or unexpectedly skipped job makes the gate fail.

| Job | What runs |
| --- | --- |
| Static | `make verify-static`. On a PR, Go code generation checks run when schema, queries, generated files or generator inputs change. Migration checks refuse time-named migrations on both pull requests (comparing against main) and pushes to main (comparing against the previous push SHA). `govulncheck` runs on pushes to `main` and manual dispatches. |
| Unit | `make unit` partitions all Go packages into five parallel shards (`videos`, `orchestration`, `core`, `node`, `other`), each with its own `go-build-unit-<group>` build cache (issue #2606). All five install pinned ffmpeg and ffprobe. `orchestration` holds the orchestration package and its subpackages (core ran over its 7m limit with them). `node` holds `internal/node` and its subpackages (`other` took 6m47s with them). `core` holds the other heavy control-plane packages (including `coordinator` and `routines`) and sets up and requires the coordinator's bubblewrap sandbox; it also builds the documents environment from its lock and requires it for the pdf skill's scripts. |
| Race | `make race` partitions all Go packages into API, clients, control plane and other groups. PRs run the clients and control-plane groups. Pushes and manual dispatches run all five groups. The orchestration and control plane groups each run in two jobs (`<group>-1of2`, `<group>-2of2`, issues #3084, #3095) through [`race_parts.sh`](../.github/race_parts.sh): orchestration is one package, so each job takes every second test of `go test -list`; the control plane group is many packages, so each job takes every second package. Each job first fails unless the parts of each matrix list run every test or package exactly once, and unless every package's group is one that `main`'s list names and the pull request list names `clients` and `control-plane`. `go test` is stopped after 11m, before the job, so that a hang prints its stacks. Unit covers all groups on PRs. Race does not check SQLite's engine (`modernc.org/sqlite/lib`, built with `-race=false`, issue #1427) nor `checkptr` in `modernc.org/...` (#517): it does not see races inside the engine, whose own locks are not instrumented; our code and the driver are. |
| Example plugins | `make examples-check`: fails when `examples/plugins` and Hypomnema import from one another, then runs each example's tests (its server over HTTP, the package against Agent Plugins 1.0.0) on a copy of its folder alone. Runs on every code change. |
| Web checks | All code runs lint and unit test the web client. All code runs also check unused code (knip) and formatting. PRs check the generated web API client when its inputs or outputs change. Pushes and manual dispatches also run the Zalo bridge and pi extension checks. |
| Web build | One production frontend build. The build also typechecks the web client. The cache uses the tracked web tree, Node version and runner platform. The job shares `web/dist` as a run artifact. |
| Web e2e | Eight Playwright shards share the desktop and phone projects at test-level granularity. Each starts only Vite preview using the shared web build. |
| Swift API client | On `macos-latest` with Xcode 26.3: `make swift-api-check` (the Swift client generated from `api/openapi.yaml`). Runs on contract, shared Swift, `Makefile` or `ci.yml` changes without building or UI-testing the full Mac app. |
| Mac app | On `macos-latest` with Xcode 26.3: `make swift-lint` (swift-format), `swift test` of `apps/shared/HypomnemaKit`, the XcodeGen project, an XCUITest (`apps/macos/UITests`) that signs in to a stand-in server (`stub-server.py`), closes and reopens the app and screenshots the Connection window, the signed-in web view and the menu bar item, then a Release universal build zipped unsigned (ad-hoc signature only). Uploads the zip and the screenshots as artifacts. |
| Windows app | On `windows-latest`: `cargo fmt --check`, `clippy -D warnings` and `cargo test` of `apps/windows/src-tauri`, the NSIS installer (`tauri build`), and `apps/windows/tests/smoke.mjs`, which drives the built app over WebView2's DevTools port against the control plane with the web client from `Web build` (`web/tests/server`, built on the runner, behind `tests/front.mjs`'s HTTPS), a stand-in second server (`tests/fake-server.mjs`) and a stand-in GitHub for the GitHub App's registration and installation (`tests/fake-github.mjs`, reached through its proxy), with a certificate the runner trusts. Uploads the installer and the smoke screenshots as artifacts. |
| Node on Windows | On `windows-latest`: `go test -p 2` of `cmd/hypomnema-node`, `internal/node/...`, `internal/shared/...` and `internal/e2e/...`, the node's tests on a real Windows machine and not only its cross-build in `Static`. A second step runs the scenarios of a downloaded agent CLI running a Task to its end and of a shim leaving the node's Job Object by name, verbose, and fails if either skips. Tests that need what a Windows node lacks skip there with the reason ([Windows limits](internals/node-and-disk.md#what-a-windows-node-cannot-do)). |
| Web e2e (server) | Runs Playwright's `server` project (`web/tests/server.spec.ts`) against the Go control plane (`go run ./tests/server`) embedding the shared web build, and its `plugins` project (`web/tests/plugins.spec.ts`): the example plugin's page opened from the menu, against the example's own server. `Unit`'s core group runs the example too (`HYPOMNEMA_NEED_EXAMPLE_PLUGIN`). |
| prompt-eval-check | On pull requests that touch the prompt surface (`internal/node/runner/prompt.go`, the hand-off's text `internal/controlplane/orchestration/handoff.go`, `deploy/profiles/`, `deploy/coordinator/AGENTS.md`, `internal/controlplane/clientcli/skills/hypomnema-coordinator/`, the other skills' `.md` files, `agenttool`, `agentapi` and `internal/controlplane/modules/` tool descriptions, a module's skill `.md` files, `FormatBotPrompt`, or the text that reaches a worker or a coordinator from files of mostly logic, listed by declaration in `evals/promptcheck/texts.go`), verifies the PR Verification section carries either an `evals/` results file name or a before/after table whose header names an eval and a model (a large change), or the phrase `small prompt change: no behaviour change` with a passing `go test ./evals/...` result (a small change) (`go run ./evals/promptcheck`). Comment-only diffs, and changes to logic beside those texts, are exempt. After editing the PR body, push a new commit to re-run the check; re-running the job does not (it reads the body from the original event). |

All Go jobs (`Static`, `Unit`, `Race`, `Web e2e (server)`) share one `~/go/pkg/mod` cache
(populated by `Static` on `main` via `.github/actions/setup-go`) and keep
per-job `~/.cache/go-build` caches scoped by exact Go version (issue #2003).
The [Release](../.github/workflows/release.yml) workflow also uses `.github/actions/setup-go`
to restore `main`'s shared `~/go/pkg/mod` cache read-only without writing tag-scoped caches
(issue #2100).
`Static` installs the prebuilt `golangci-lint` binary at the exact version
pinned in `tools/ci/go.mod` and caches `~/.cache/golangci-lint` on `main`, one archive for each new Go tree, while
local `make lint` continues to run `go tool`. Main pushes seed the shared module
cache by exact key, restore-then-save the `golangci-lint` cache (key: dependencies and Go files) and the per-job build caches
with a Go-version-scoped prefix fallback so dependency bumps stay warm (#2204).
A Go version bump starts the build cache cold: cmd/go hashes the compiler's
`-V=full` line into every package's action ID (`cmd/go/internal/work/exec.go:367`,
`buildid.go:146-183`), so an archive from another Go version never hits (#2591,
#2606). The `golangci-lint` cache starts cold after any `go.mod` change, a Go
version bump included: golangci-lint salts its cache keys with the whole file
(`pkg/commands/run.go:625-653`), so its prefix fallback stays within the Go and
lint versions. It is keyed by the Go files so that it follows the code (Coder
`ci.yaml`, #3095);
PRs restore with prefix fallback without writing caches. The Playwright
jobs restore the pnpm store and the headless Chromium cache; `Web e2e (server)`
also runs `go mod download` before Playwright so it never downloads Go modules
inside Playwright's web server (#1459). The setup-web action installs the pinned pnpm
release binary directly from GitHub Releases, checks that `pnpm --version`
matches web/package.json's `packageManager`, and fails with that cause when it
does not (#1773). When a failed shard outlives the web artifact, rerun all jobs to
rebuild the artifact.

To rehearse the main checks against a CI branch, use
`gh workflow run ci.yml --ref <branch>`. A manual dispatch runs the full
matrix and refuses time-named migrations. It compares migrations against
current main when run on a branch, or against its first parent on main.
Releases still wait for the tagged commit's successful **push** CI run and
build their own binaries and bundled assets.

Use `gh run list --workflow ci.yml` to find a run and
`gh run view <run-id> --json jobs` for its job and step timestamps. For the
previous layout, see the [CI research note](research/2026-11-10-ci-and-tests.md).

## The `hypomnema/review` status

On GitHub, the control plane posts `hypomnema/review` on each observed pull request head (issue #1937).
Every observed head starts `pending` and is reviewed, also a pull request no worker made (issue #2262).
A correct verdict for that full SHA posts `success`. An incorrect verdict posts `failure` with a link to
the reviewer Task. A push needs its own verdict. A blocked or unavailable review, including a review
held at the round limit, leaves the status pending and the control plane wakes the coordinator.
Hypomnema's CI reader evaluates `Required` and the other CI checks without counting this status. A
review is not merge authority: merging follows the rules above.

The GitHub App observes ready PRs when they open, reopen, receive a push, or become ready for review (`ready_for_review`), skipping drafts (issue #2830). A worker head waits for its review
as before. A head with no worker association (an outside contributor's from a fork, or a branch the
owner or his session pushed by hand) gets a reviewer Task of the reviewer role's chain in a Run of its
own, on open and on each push; a push cancels the review of the older head, and a late delivery of an
older head, checked against the pull request's head on GitHub, changes nothing. A fork's branch is never
taken for a worker's, even under a worker's branch name. That Run has no chat, so no coordinator is
woken and no fix Task follows: the author fixes from the comments. A pull request from a fork is
reviewed read-only: its reviewer reads the diff, given in its spec, and the base branch, and runs none
of it (Claude Code without its shell and edit tools, Codex in its read-only sandbox; no other runtime
takes it), its token reads only, and it reads no vault secret and no Connection's token. Running the
code is left to GitHub CI. Docs-only work can use a quick Task, the same exemption as other quick work.
A quick Task must report publishing that exact head through `publish_branch` to qualify. The follower
also picks up open worker heads while their Runs are active and keeps looking up quick heads after their
Runs finish.

Posting the review commit status is configurable per repository (`hypomnema repos set <name>
--review-status on|off`, API `review_status`, and the web Repositories form; issue #2265). It defaults
to on for GitHub (`hypomnema/review`) and off for GitLab (where commit statuses appear as an external
pipeline stage; when enabled on GitLab it posts `review`). When off, reviews of worker heads still run
and record their verdicts for the Run and coordinator Bot, while no pending, success, or failed status
is posted; a head no worker made is not reviewed and gets no comment.

A pull request no worker made can be merged by its host once its current head is reviewed `correct`
(`hypomnema repos set <name> --merge-outside-on-correct on|off`, API `merge_outside_on_correct`, the web
Repositories form; issue #2510; off by default, and it needs the review status on). Before posting the
passing status, the control plane turns the host's auto-merge on for that head (GitHub with the owner's
App, pinned with `expectedHeadOid`; GitLab "merge when the pipeline succeeds" with the Connection's
token); the host then merges it once its required checks pass, and the control plane never merges it.
It does so only when the repository allows auto-merge and requires checks (a ruleset's
`required_status_checks` or the branch protection's required checks on the base; on GitLab "Pipelines
must succeed" and a pipeline on the merge request), and never for a draft; otherwise the review summary
says why it was not turned on. GitHub refuses auto-merge on a pull request whose checks passed already
("clean status"), so it works best with `hypomnema/review` required on the base. Any other status of
the pull request (a new head waiting for its review, a verdict other than `correct`) turns auto-merge
off. Once on, the review's Run waits for the pull request and gets its merged or closed event, as a
worker's Run does.

Each verdict also goes on the GitHub pull request, posted by the control plane with the App's token from
the reviewer Task's result, for every reviewed pull request: one summary comment, found by its `<!--
hypomnema-review -->` marker and edited in place on each new review, and one review holding a line
comment for each new finding that names a `path:line` on the diff; a finding elsewhere stays in the
summary only. A reviewer's own token never writes: on a repository the App covers it is the App's,
read-only.

On GitLab a verdict goes on the merge request only when the repository's own switch is on (`hypomnema repos set
<name> --gitlab-review-comments on|off`, API `gitlab_review_comments`, the web Repositories form; issue #2930).
It is off by default, works with the review status off, and has no effect on a GitHub repository. The control
plane then keeps one plain note, with the Connection's token and so under that account's name: the result in
plain words, the head, the findings still open by priority, and what was fixed or withdrawn since. Each open P0 or
P1 finding whose line is in the merge request's diff also gets one thread there, which the control plane answers and
resolves once a review says fixed or withdrawn, unless someone else wrote in it. If the project requires all threads
to be resolved before a merge, an open thread holds the merge until then or until a person resolves it. The token
needs the `api` scope and a role that may comment; resolving a thread takes Developer, or being the merge request's
author. The fixed words are English, in `internal/controlplane/orchestration/gitlabnotes.go`.

While that switch is on, merge requests no worker made are reviewed too: those opened or changed from then on, against
the repository's base branch, that are no draft and no bot's. Hypomnema asks GitLab every 2 minutes and waits until no
push came for 10; a pass in which GitLab fails starts none. Naming another base branch ends the reviews that wait or run
for the old one, and those open against the new one are reviewed from their next change. Each merge request gets at most
five reviews, a repository five an hour, two run at once. The result is the same note and threads and nothing else: no fix, commit status, approval or merge. The reviewer reads with the
Connection's token, which can also write, and only the read-only mode's list of denied commands and its instructions keep
it from that ([ADR](decisions/2026-12-24-review-outside-merge-requests-on-gitlab.md)). `hypomnema repos list` and the
Repositories page say what waits, what became of the last note, and why a listing fails.

Later rounds follow up the earlier findings instead of posting them again (issue #2503). Each finding has
an id, in a hidden `<!-- hypomnema-finding <id> -->` marker in its line comment; the next reviewer gets the
open ones in its spec, or in the follow-up that asks it to review the same head again, and says of each
`fixed <sha>`, `open` or `withdrawn: <reason>`. The summary states what was fixed, withdrawn, still open
and new. A fixed or withdrawn finding's thread gets one reply and is resolved, only when the App started it
and nobody else wrote in it; an open one gets nothing new. Each finding and its state is kept in
`review_findings` as its verdict is recorded, so a follow-up's verdict on the same Task keeps the ids its
first one gave.

The repository's Connection token posts the status. It needs “Commit statuses: write” or a classic token
with `repo` scope. The GitHub App reads PRs, receives webhook deliveries and posts the review comments.
The follower retries failed requests on its next pass for up to a day.

### Enable the required status

1. After the control-plane release is live, verify `hypomnema/review` appears on new worker and owner
   heads. Check already-open PRs before enabling the rule. An open owner PR that predates the rollout
   needs a new delivery, such as reopening it or pushing its next change. The migration requeues
   previously posted worker statuses for open Runs and quick PRs the control plane still follows.
2. The coordinator asks the owner before changing branch protection. Keep `Required` and the other
   required checks, and add `hypomnema/review` to the required status checks for `main`. Choose the
   status's posting source if GitHub offers it. GitHub auto-merge then waits for both CI and review.
3. Confirm a worker PR stays open with auto-merge enabled and green CI while the review status is
   pending. Confirm a correct review changes the status to success only on its reviewed head.
