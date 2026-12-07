# Node runtime, shim, memory, and disk policy

`cmd/hypomnema-node` runs on worker machines. It is an independent deployable: `make deps-check` enforces that it
never links `internal/controlplane` or `web/`, and `make cross-build-check` enforces that it compiles for Linux, macOS,
and Windows ([ADR](../decisions/2026-11-07-two-deployables.md)).

## Daemon, state, and wire contract

- **Local SQLite outbox (`internal/node/statedb`).** The daemon (`internal/node/daemon`) persists active Dispatches and
  pending reports in its own SQLite file. On WebSocket disconnect or daemon restart, it reconnects via
  `internal/shared/nodeproto`, reconciles live shims, and drains its outbox with the Dispatch's fencing `epoch`.
- **Runtime registry (`internal/node`).** `runner.Supervisor` owns lifecycle mechanics (worktree, shim, journal
  forwarding, bridge mailbox, stop/release) once and delegates CLI specifics to `Runtime` implementations: `claude`,
  `codex`, and `acp` (`omp`, `opencode`, `agy`).
- **Managed CLIs and skills.** `internal/node/agentcli` installs and switches vendor CLI versions directed by the
  control plane; `internal/node/skills` fetches skill archives by digest (`internal/shared/skillpack`) and places them
  where each CLI reads them.
- **Worker tools and git credentials.** `internal/node/workertools` serves the worker's stdio MCP server (`ask`,
  `finish`, `memory`, plus control-plane tools via `internal/shared/toolsmcp`) and talks to the Supervisor over
  `internal/node/bridge`. `gitssh` and `githubapp` supply scoped, short-lived git/GitHub credentials without storing
  long-lived secrets on disk.
- **Auxiliary node services.** `internal/node/terminal` hosts web-opened PTY sessions; `internal/node/device` manages
  the optional Android emulator/ADB lifecycle; `internal/node/nodeexec` runs owner/agent commands on drained or live
  nodes.

## Shim survival and process lifecycle

- **Workers outlive the daemon (`internal/node/shim`).** Each worker runs under `hypomnema-node shim --dir D` in its
  own session (subreaper on Linux). The shim reads `spec.json`, fsyncs stdout lines to `journal.jsonl`, forwards stdin
  from Unix socket `in.sock`, reaps its process tree on exit, and writes `exit.json`.
- **Transcript forwarding (`internal/node/transcript`).** Decoders read `journal.jsonl` by line offset and stream items
  to the control plane; because transcript ingestion accepts trailing items at any epoch, a restarted daemon resumes
  from its saved offset without losing output.
- **Short socket path trap.** `in.sock` uses the configured node home path (not the resolved symlink target) so a short
  symlink alias stays within Unix domain socket path limits.
- **Orphaned group signaling trap.** A saved PID alone is never enough to signal a process group (PID reuse). On Linux,
  the node verifies boot ID, recorded group, and session (`shim.identity`) before signaling; on macOS or without
  `shim.identity`, it does not signal an orphaned group.

## Workers' memory ceiling (`internal/node/memlimit`)

- **One cgroup v2 slice covers all workers.** On Linux with user systemd + cgroup v2 memory controller, each worker
  shim runs in its own transient scope (`hypomnema-worker-<dispatch>.scope`) under `hypomnema-workers.slice`. The
  daemon, terminals, and `node_exec` stay outside the slice so a worker OOM never kills the daemon.
- **`MemoryHigh` MUST equal `MemoryMax` (with `MemorySwapMax=0`).** Setting `MemoryHigh` below `MemoryMax` caused
  runaway workers to thrash/throttle indefinitely instead of being OOM-killed. Setting both equal to the control
  plane's `worker_memory_max` (allocatable memory) ensures fast kernel OOM kills.
- **Zero allocatable never lifts the ceiling.** A `worker_memory_max` of 0 (or missing) keeps the last applied limit
  instead of resetting to `infinity`.
- **OOM attribution and adoption.** Before a scope disappears with its last process, the shim (and a `sleep infinity`
  holder process for adopted workers) reads `memory.events` (`oom_kill`). Any `oom_kill` in the scope marks the
  Dispatch `worker_error` (`oom_killed`) even if the worker exited 0. Adopted workers from an older daemon are moved
  into a scope using freeze-and-list (`cgroup.freeze`) so forked children cannot escape.
- **What a worker used (issue #2287).** At the worker's exit, once its tree is drained, the shim in its own scope
  reads `memory.peak` and `cpu.stat` (`usage_usec`, `user_usec`, `system_usec`) into its exit record; the node sends
  them with the end report (`finished`, `exited`, `stopped`) and the Dispatch stores them. The peak includes the shim
  itself. A value that cannot be read (no scope, macOS, Windows, `memory.peak` before Linux 5.19) stays NULL: the
  5.15 nodes record CPU time only.

## Worktrees, private temp, and disk policy (`internal/node/diskguard`)

- **Admission floors (`Bavail` and free inodes).** The node measures user-available bytes (`Bavail`, not total minus
  used) and free inodes on the worktree volume. Dropping below either floor refuses new offers and triggers cache
  trimming; stale or missing disk samples on policy-enabled nodes block placement on the control plane.
- **Worktree cleanup invariants.** Bare mirrors and per-Task worktrees live under `internal/node/worktree`. Cleanup
  confirms settled Runs with the control plane in batches, compares real paths and filesystem identities against a
  protected set, never follows symlinks or crosses mounts, makes read-only cache directories writable on open handles
  (`fchmod`) before unlinking, keeps dirty/untracked checkouts and open Runs, and runs `git worktree remove` without
  `--force` inside a filesystem sandbox (Landlock / `sandbox-exec`) while holding the worktree and mirror locks.
- **Private temp (`internal/node/tempns`).** Each Dispatch gets `run/<dispatch>/tmp` via `TMPDIR`/`TEMP`/`TMP`/`GOTMPDIR`
  and, on Linux when bubblewrap is available, bind-mounted over `/tmp` and `/var/tmp` (for cleanup hygiene, not as a
  security boundary). The node never sweeps host `/tmp`.
- **Run-dir GC `trimmed` sentinel trap.** When `daemon/run_gc.go` frees a settled Dispatch's run directory after
  proving its worker stopped, it leaves the directory with `sent.done` and a synced `trimmed` marker. Worktree cleanup
  treats a missing run directory as "stop unproven" and keeps the worktree forever — never delete the `trimmed` marker
  or remove the run directory whole while its worktree still exists.
- **Shared caches and eviction.** Workers share `<nodeHome>/cache` (same volume as default worktrees so pnpm hardlinks
  stay zero-copy) while keeping per-worker `HOME`/`XDG_*` state isolated. Low-disk trimming validates Go/golangci-lint
  cache `README` headers and hex entry layout, respects Go's 1-hour `mtimeInterval`, runs `pnpm store prune` only when
  idle, and keeps `go-mod`, state DBs, accounts, mirrors, and active Conversations protected.
- **Linux `/proc` scan holds `syscall.ForkLock`.** Conversation temp cleanup scans `/proc` under `syscall.ForkLock` so
  forking children do not race open directory handles (valid because the node never spawns with `CLONE_NEWUSER`).
- **Manual scope kill only.** Unfollowed leftover scopes reported by `hypomnema-node cleanup --dry-run` are never
  auto-killed by the daemon; only the owner stops them one at a time via `hypomnema-node cleanup kill-scope --yes <id>`.

## Repairing a node whose home or binary was lost

When a node's home (`~/.hypomnema-node`) or binary (`<nodeHome>/bin/hypomnema-node`) is deleted, repair it in place
without registering a new node. `hypomnema-node install` is repeatable: it rewrites `config.json`, replaces the binary,
checks connectivity, and restarts the service (`internal/node/install.go`). This follows the repeatable
install/re-registration pattern of GitHub Actions runner (`config.sh --replace`, which replaces the runner record in
place) and Buildkite agent (`install.sh` with a reusable registration token); Gitea `act_runner` similarly reuses its
normal entrypoint (`scripts/run.sh` re-running `register` when its state file is missing), though its server creates a
new runner record rather than keeping the old one.

1. **Mint a replacement token on the control plane** (with `HYPOMNEMA_DATABASE_PATH` set):

   ```sh
   hypomnema nodes token add <node> recovery
   ```

   `<node>` is the existing node's name or ID. The command prints the token secret once.

2. **Reinstall the node on the machine** using that token:

   - If the binary or node home was lost, re-run the control plane's install script (pass `HYPOMNEMA_NODE_TOKEN`, or
     omit it on a TTY to paste the token at the prompt):

     ```sh
     curl -fsSL https://<control-plane>/install/node.sh | HYPOMNEMA_NODE_TOKEN=<token> sh
     ```

     If the node used non-default install flags, forward them after `sh -s --`:

     ```sh
     curl -fsSL https://<control-plane>/install/node.sh | HYPOMNEMA_NODE_TOKEN=<token> sh -s -- \
       [--home <dir>] [--worktree-root <dir>] [--device android] [--no-start]
     ```

   - If `hypomnema-node` is already on the machine, run `install` directly:

     ```sh
     HYPOMNEMA_NODE_TOKEN=<token> hypomnema-node install --url https://<control-plane> \
       [--home <dir>] [--worktree-root <dir>] [--device android] [--no-start]
     ```

3. **Verify the node reconnected** on the control plane:

   ```sh
   hypomnema nodes list
   ```

   Confirm `<node>` keeps its original ID and shows `connected`. If you passed `--no-start`, start the daemon first
   (`"<nodeHome>/bin/hypomnema-node" run --home "<nodeHome>"` or your service manager) before checking `connected` and
   revoking the old token: `install` runs a one-shot connectivity check (`Check`) that briefly updates `last_seen_at`
   and makes `nodes list` report `connected` even before the daemon is running.

4. **Revoke the lost token** on the control plane:

   ```sh
   hypomnema nodes token list <node>
   hypomnema nodes token revoke <token-id>
   ```

- **What is kept:** the node keeps its ID, name, status, capacity and reserve settings (`--max`, `--reserve-cpu`,
  `--reserve-memory`), machine/provider link, Tasks and Runs history, profiles, and placement rules.
- **What is lost:** depends on which directory was deleted:
  - **Only the binary (`<nodeHome>/bin/hypomnema-node`):** local state, worktrees, mirrors, run directories, private
    temp, caches, and synced CLIs/skills are kept; `install` replaces the binary and rewrites `config.json` with the new
    token.
  - **`<nodeHome>`:** local state under `<nodeHome>` (`state.db`, `config.json`, `bin/hypomnema-node`), per-Dispatch run
    directories and private temp (`<nodeHome>/run/<dispatch>/tmp`), shared caches (`<nodeHome>/cache`), locally
    installed managed CLIs/skills (which the daemon re-syncs from the control plane after reconnecting), and bare
    mirrors/worktrees when `<worktreeRoot>` is the default `<nodeHome>/worktrees`. (When `<worktreeRoot>` is outside
    `<nodeHome>`, bare mirrors and per-Task worktrees are lost only if `<worktreeRoot>` itself was deleted.) Any
    in-flight Dispatches whose shims or worktrees were removed cannot complete and will time out or be retried by the
    control plane.
