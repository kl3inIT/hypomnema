# Node runtime, shim, memory, and disk policy

`cmd/hypomnema-node` runs on worker machines. It is an independent deployable: `make deps-check` enforces that it
never links `internal/controlplane` or `web/`, and `make cross-build-check` enforces that it compiles for Linux, macOS,
and Windows ([ADR](../decisions/2026-11-07-two-deployables.md)).

## Daemon, state, and wire contract

- **Local SQLite outbox (`internal/node/statedb`).** The daemon (`internal/node/daemon`) persists active Dispatches and
  pending reports in its own SQLite file. On WebSocket disconnect or daemon restart, it reconnects via
  `internal/shared/nodeproto`, reconciles live shims, and drains its outbox with the Dispatch's fencing `epoch`.
- **Reports that wait for a reattach.** While a Dispatch's reattach has no answer, its questions, answer and message
  acks, pull request bodies and final report (finished, exited, stopped) stay in the outbox: sent at the old epoch they
  would be refused as stale. A committed answer moves them to the new epoch (the final report under a new id), except
  the message ack: it keeps its old epoch, so the next replay sends it and it is refused. A refused reattach sends the
  final report as queued. This holds only with a control plane that says `asks_across_epochs` (issues #1553, #3103).
- **Runtime registry (`internal/node`).** `runner.Supervisor` owns lifecycle mechanics (worktree, shim, journal
  forwarding, bridge mailbox, stop/release) once and delegates CLI specifics to `Runtime` implementations: `claude`,
  `codex`, and `acp` (`omp`, `opencode`, `agy`).
- **omp's tools (issues #2875, #2886).** `finish` and `ask` are never tools of omp's schema. With more than
  `mcp.namespaceThreshold` (12) tools in the server, omp binds it to `eval` and they are reached as
  `await hypomnema.finish(summary=...)` (Python); with 12 or fewer there is no `hypomnema` namespace and each tool
  is a command of `bash`, `mcp__hypomnema_finish`. The omp worker's prompt (`runner.Prompt`) names the one that
  exists: the count is the node's own tools plus `Offer.ListedTools`, which the control plane reads from the two
  lists it serves; an offer with a key and no count is taken as the larger server. A second server of the two tools
  stays in the `bash` commands, not the schema, and `tools.commands: false` also changes how omp's built-in
  discoverable tools are shown, so neither is used.

  | Source (omp v19.8.4, `packages/coding-agent`) | Fact |
  |---|---|
  | `src/mcp/settings.ts:93-103` | `mcp.namespaceThreshold`, default 12 |
  | `src/mcp/namespaces.ts` `namespacedMCPToolNames` | servers above it are bound to eval |
  | `src/tools/settings.ts:1439-1448`, `src/session/session-tools.ts:1844-1877` | `tools.commands` mounts any discoverable tool, MCP or built-in, as a bash command |
  | `src/tools/tool-timeouts.ts:9` | `bash` defaults to 300 s, at most 3600 |
- **Reviewer instructions.** Review worktrees can start at the Run's base. Before opening a harness session, the
  node reads the review's pinned Git tree and includes root rules and scoped `AGENTS.md` for the changed paths
  in the first message. Automatic reviews use the request's target branch for the diff. For fork reviews, the
  target branch also supplies the rules.
- **A read-only review's commands.** `runner.ReadOnlyDeniedCommands` is a list of command prefixes given to Claude Code
  and Codex: it stops the plain form of a command, not another spelling, so it is no boundary. An offer marked read-only
  names no SSH address: its mirror is fetched over HTTPS, also one cloned over SSH before (issue #2930).
- **Read-only worktree preservation (issue #2702).** Before starting a read-only or reviewer Dispatch, the node
  records its worktree's branch, `HEAD` OID, and pre-turn baseline (status, index flags, and a tree snapshot when
  non-clean, so files created by `scripts.setup` are preserved) in `run/<dispatch>/readonly-head.json`. After exit
  (including adopted workers), `worktree.Maker.VerifyAndRestoreReadOnly` checks whether `HEAD`, the index (including
  hidden index flags shared with worktree cleanup), or the working tree drifted from that baseline (for example, when
  a scratch copy made with `cp -a` shares a linked worktree's `.git` pointer and runs `git checkout`) and restores the
  worktree to its pre-turn state so cleanup never keeps it as dirty. When the baseline is missing (its snapshot
  timed out) or the restore fails, and before each such Dispatch takes its baseline, a detached `HEAD` is attached to
  the Task's branch without discarding any file's content (`worktree.Maker.AttachHead`, issue #2988).
- **Managed CLIs and skills.** `internal/node/agentcli` installs and switches vendor CLI versions directed by the
  control plane; `internal/node/skills` fetches skill archives by digest (`internal/shared/skillpack`) and places them
  where each CLI reads them.
- **Worker tools and git credentials.** `internal/node/workertools` serves the worker's stdio MCP server (`ask`,
  `finish`, `memory`, plus control-plane tools via `internal/shared/toolsmcp`) and talks to the Supervisor over
  `internal/node/bridge`. `gitssh` and `githubapp` supply scoped, short-lived git/GitHub credentials without storing
  long-lived secrets on disk.
- **A turn that ends without `finish`.** A Claude Code or ACP worker whose turn ended cleanly in its own words, with
  no `finish` and no error, is sent `runner.FinishNudge` once on the same session; a second miss fails the Dispatch
  `worker_error` "stopped without finish". A CLI or model error is labelled "runtime error" instead and is never
  nudged. Codex workers are not nudged: `codex exec` takes one prompt per process (issue #2626,
  [research](../research/2026-12-11-finish-nudge.md)).
- **Auxiliary node services.** `internal/node/terminal` hosts web-opened PTY sessions; `internal/node/device` manages
  the optional Android emulator/ADB lifecycle; `internal/node/nodeexec` runs owner/agent commands on drained or live
  nodes.

## Shim survival and process lifecycle

- **Workers outlive the daemon (`internal/node/shim`).** Each worker runs under `hypomnema-node shim --dir D` in its
  own session (subreaper on Linux). The shim reads `spec.json`, fsyncs stdout lines to `journal.jsonl`, forwards stdin
  from Unix socket `in.sock`, reaps its process tree on exit, and writes `exit.json`. A journal write that fails (a
  full disk) stops the worker at once with that reason: the daemon follows it only through the journal, so a worker
  waiting on an answer to a line that never reached it would hang (issue #2596).
- **Transcript forwarding (`internal/node/transcript`).** Decoders read `journal.jsonl` by line offset and stream items
  to the control plane; because transcript ingestion accepts trailing items at any epoch, a restarted daemon resumes
  from its saved offset without losing output.
- **Short socket path trap.** `in.sock` uses the configured node home path (not the resolved symlink target) so a short
  symlink alias stays within Unix domain socket path limits.
- **Orphaned group signaling trap.** A saved PID alone is never enough to signal a process group (PID reuse). On Linux,
  the node verifies boot ID, recorded group, and session (`shim.identity`) before signaling; on macOS or without
  `shim.identity`, it does not signal an orphaned group.

## The node a desktop app runs (`config.json` `app`)

- **Paired from the app (issue #2363).** The Mac app, signed in as the owner, calls `CreateNode` with `named_only`, or
  `CreateNodeToken` for the node of the computer's name after a reinstall (`hypomnema nodes token new` over the Client
  API), then runs `hypomnema-node init --url URL --home H --app` with the token in `HYPOMNEMA_NODE_TOKEN`: no token is
  shown or written anywhere but the node's own `config.json`. Its home is `~/Library/Application Support/Hypomnema/Node`,
  given as `~/.hypomnema-mac-node` when that path is too long for a worker's socket.
- **What `app` changes.** The node never updates itself (the app's release carries it); `FindOwnRuntimes` replaces
  the PATH probe, so only the agent CLIs it keeps itself are said, once whole; and it writes `app-status.json` (its
  pid, whether it is connected and why not, its workers, each CLI installing, ready or failed) for the app's menu.
- **Lifecycle.** The app runs `run --home H` as its child, restarts it after an end of its own (1 s doubling to 10 s,
  five in a row, counted again after a minute's run), and stops it with SIGTERM, then SIGKILL after 30 s, when the
  owner stops it or the app quits. Workers' shims outlive it as under systemd or launchd.
- **The Windows app (issue #2365)** pairs the same way (token name `windows-app`, the node named after `COMPUTERNAME`)
  from its tray, carries `hypomnema-node.exe` as a Tauri `externalBin`, and keeps the home in
  `%LOCALAPPDATA%\Hypomnema\Node`; pairing again with a node that takes any work makes it named-only (`UpdateNode`). It
  runs every Node in one Job Object of its own that kills on close and allows no breakaway
  (`apps/windows/src-tauri/src/job.rs`), so a shim stays in it (`startDetached` falls back): workers outlive a Node that
  ends or that the owner stops, and the next Node takes them back; Quit, in-app update install ("Install and Restart"
  in `apps/windows/src-tauri/src/updates.rs`, so NSIS can replace `hypomnema-node.exe`, starting the Node again if the
  install fails), or the app's crash ends the Node and every worker. Stop ends the Node alone with `TerminateProcess`,
  as Windows has no SIGTERM for it; the restart policy and the tray's rows are the Mac's.
- **`app-status.json` is written again at the next turn** when a write fails (said once in the log): Windows refuses
  a rename over a file another process holds for a moment.

## Workers' memory ceiling (`internal/node/memlimit`)

- **One cgroup v2 slice covers all workers.** On Linux with user systemd + cgroup v2 memory controller, each worker
  shim runs in its own transient scope (`hypomnema-worker-<dispatch>.scope`) under `hypomnema-workers.slice`. The
  daemon, terminals, and `node_exec` stay outside the slice so a worker OOM never kills the daemon.
- **`MemoryHigh` MUST equal `MemoryMax` (with `MemorySwapMax=0`).** Setting `MemoryHigh` below `MemoryMax` caused
  runaway workers to thrash/throttle indefinitely instead of being OOM-killed. Setting both equal to the control
  plane's `worker_memory_max` (allocatable memory) ensures fast kernel OOM kills.
- **Zero allocatable never lifts the ceiling.** A `worker_memory_max` of 0 (or missing) keeps the last applied limit
  instead of resetting to `infinity`.
- **Each worker has its own limits (issue #2576).** `memlimit.ScopeLimits` gives every worker, started or adopted,
  a pids limit (profile `limits.pids`, default 4096) and a memory limit (profile `limits.memory`, else the offer's
  learned ceiling (issue #2700), else `nodeproto.DefaultScopeMemory`: half the slice's `memory.max`, at least 4 GiB, at
  most the slice), so one worker's fork storm cannot fill the slice. A `max` in `pids.events` marks the Dispatch
  `worker_error` (`pids_limited`), as `oom_kill` does. A start whose shim never opens its socket says whether the
  slice was full or its scope was killed for memory (`memlimit.Pressure`).
- **The shim sits apart from its worker's tree (issue #2576 item 3).** The scope is started with
  `Delegate=memory pids` and no limit of its own. Before it starts the worker, the shim makes `supervisor/` and
  `worker/` in it, moves itself into `supervisor/`, turns `+memory +pids` on in the scope's `cgroup.subtree_control`,
  writes the limits from its spec (`Spec.Worker`) as `worker/memory.max` and `worker/pids.max`, and starts the worker
  straight into `worker/` (`CLONE_INTO_CGROUP`). The worker's `oom_score_adj` is the shim's + 500 (at most 1000): the
  shim raises its own for the start and lowers it back, so at a slice-wide OOM the kernel kills workers before
  shims. A storm at `pids.max` then fails forks with `EAGAIN` in `worker/` only; the shim keeps its threads and
  writes the exit itself. The shim cannot stay in the scope's own cgroup: cgroup v2 refuses controllers for the
  children of a cgroup that holds a process (systemd `docs/CGROUP_DELEGATION.md`, no-processes-in-inner-nodes), and
  without `Delegate=` systemd may reset the scope's `cgroup.subtree_control`.
  - Everything that proves or ends a stop still reads the **scope**: the shim's recorded `Cgroup`, `ScopeDir`,
    `ScopeEmpty`, `ScopeProcs`, `KillScope` (`cgroup.kill`), the lost-worker count and `oom_kill` (its
    `memory.events` counts both sub-cgroups). `ScopeOf`, `Held` and the shim's own reads go up from `supervisor/`
    to the scope (`memlimit.ScopeAbove`). Pids hits are the larger of the scope's and `worker/`'s `pids.events`:
    before Linux 6.12 a refused fork counts only in the forking process's cgroup.
  - Adoption reuses a split scope: the holder goes to `supervisor/`, a process found outside to `worker/`. A scope
    adoption makes for a worker from before the slice stays flat, with the limits on the scope.
  - The probe splits a real delegated scope at node start (`probeSplit`). Where it fails, scopes stay flat as before
    (one scope, limits as `MemoryMax`/`TasksMax`, the shim counted in them) and the node logs
    `node.worker_split_off` with the reason once; hello does not carry it. A shim that cannot split at run time says
    why in its stderr log and runs its worker in its own cgroup, without the limits.
  - macOS, Windows and Linux without a delegated user manager are unchanged: no scope, no split, no limits.
- **OOM attribution and adoption.** Before a scope disappears with its last process, the shim (and a `sleep infinity`
  holder process for adopted workers) reads `memory.events` (`oom_kill`). Any `oom_kill` in the scope marks the
  Dispatch `worker_error` (`oom_killed`) even if the worker exited 0. Adopted workers from an older daemon are moved
  into a scope using freeze-and-list (`cgroup.freeze`) so forked children cannot escape.
- **What a worker used (issue #2287).** While a worker runs in its own scope, the shim samples its cgroup v2
  `memory.stat` non-cache working-set (`inactive_anon + active_anon + unevictable`, matching `SliceUsage`, excluding
  reclaimable page cache) every 1 s (plus an initial read at start and a final read after draining the worker's tree)
  and reads `cpu.stat` (`usage_usec`, `user_usec`, `system_usec`) into its exit record; the node sends them with the
  end report (`finished`, `exited`, `stopped`) and the Dispatch stores them. The peak includes the shim itself and
  works on every cgroup v2 kernel including Linux 5.15. A value that cannot be read (no scope, macOS, Windows) stays
  NULL.
- **What the workers use now (issue #2287 part 5).** Each heartbeat with stats adds the workers' slice's non-cache
  memory (`memory.stat`: `inactive_anon + active_anon + unevictable`, matching Koordinator's `MemoryStatRaw.Usage` and
  host `Total − Available`) and its `cpu.stat` `usage_usec` since the heartbeat before, as a share of all CPUs
  (`node.WorkersMeter`, `memlimit.SliceUsage`); both exist on every cgroup v2 kernel, so the 5.15 nodes report them
  too. A node without the slice (no systemd, macOS, Windows) leaves them out. The control plane places by them
  ([orchestration](orchestration.md)).

## Worktrees, private temp, and disk policy (`internal/node/diskguard`)

- **Admission floors (`Bavail` and free inodes).** The node measures user-available bytes (`Bavail`, not total minus
  used) and free inodes on the worktree volume. Dropping below either floor refuses new offers and triggers cache
  trimming; stale or missing disk samples on policy-enabled nodes block placement on the control plane.
- **Where a new worktree starts (issue #2955).** `worktree.Maker.EnsureWriter`, for a Task that writes, starts it after
  the mirror's fetch from the head of the Task's push branch on the host, or from the start branch when the host has no
  such branch (`git worktree add --no-track -B hyp/<task>`). A local `hyp/<task>` left in the mirror is never the start:
  `git clone --bare` copies every branch of the host, so it may be an old copy or unpushed commits, and the node cannot
  tell. When it has commits the start lacks, its head is first kept at `refs/hypomnema/kept/<task>/<sha>`, which the
  worktree's cleanup deletes with the Task's checkpoint refs (the Task the worktree's path names, whatever branch is
  checked out there, issue #2971). If another registered worktree holds the branch, Git
  refuses and the launch fails. The prompt says which of these happened (`worktree.Start`), so the runtime prepares its
  launch after the worktree. The Tasks `preservesReadOnlyWorktree` names take `Ensure`: the mirror's local branch when
  it has one, else the start branch.
- **An existing worktree (issue #2955).** It is never moved or reset, since it may hold the only copy of unpushed and
  uncommitted work. When a Task that writes starts a new session in it, `worktree.Maker.CompareWithHost` runs the same
  fetch, and the prompt says how many commits of the push branch the worktree lacks, that the host has no such branch,
  or that the node could not read it, and that the directory may hold uncommitted changes; the launch goes on in each
  case. A resumed session and a read-only Task get no fetch and no such line. Each Git command of both, the reads of
  refs included, ends by `mirror_git_timeout` when the node's configuration sets one; there is no limit by default.
- **A launch that fails keeps the kept commits to be told (issue #2971).** A worktree made with kept heads holds the
  per-worktree ref `refs/worktree/hypomnema/untold` until a worker was sent its prompt (`worktree.Maker.KeptTold`). While it
  is there, the prompt of a Dispatch in that existing worktree, resumed or not, also names the kept heads HEAD lacks.
- **Worktree cleanup invariants.** Bare mirrors and per-Task worktrees live under `internal/node/worktree`. Cleanup
  confirms settled Runs with the control plane in batches, compares real paths and filesystem identities against a
  protected set, never follows symlinks or crosses mounts, makes read-only cache directories writable on open handles
  (`fchmod`) before unlinking, keeps open Runs, and runs `git worktree remove` inside a filesystem sandbox
  (Landlock / `sandbox-exec`) while holding the worktree and mirror locks. When a machine is re-registered under a new
  node ID with the same worktree root, a candidate path with no Conversation on the current node is still approved if
  every Conversation for that exact path belongs to a `deleted` node with the same worktree root, all of its Dispatches
  are settled, and its Run is finished or canceled; `ProtectedWorktrees` protects open Runs and unsettled Dispatches of
  deleted same-root identities too, and a path held by any non-deleted other node is never approved (issue #2577). The
  node's own stop-proof gate (`worktreeStopped`) still checks every approved Dispatch on disk. For every unapproved
  candidate, the control plane returns the real keep reason in `CleanupAck.Kept` (`open-run`, `dispatch-not-settled`,
  `no-record`, `other-node`, `path-mismatch`, `not-accepted`), falling back to `open-run` when talking to an older
  control plane; local keep reasons remain `in-use`, `dirty`, and `stop-unproven`. Both `stop-unproven` keeps and
  failed removals (`node.cleanup_failed`) are logged once per `(class, id, reason)` until the reason changes or the
  folder disappears (issues #2577, #2582). A dirty/untracked checkout is kept until
  its Task has ended and its Run finished 7 days ago; then its changes (tracked and untracked, ignored files left out,
  Codex's caps on large untracked files and directories) are saved as `<nodeHome>/worktree-snapshots/<run>/<task>.patch`
  (`git apply` on HEAD of `hyp/<task>`), through a scratch index and object directory, and only then removed with
  `--force`; `cleanup-report.json`'s `saved` lists each patch (issue #2702).
- **Private temp (`internal/node/tempns`).** Each Dispatch gets `run/<dispatch>/tmp` via `TMPDIR`/`TEMP`/`TMP`/`GOTMPDIR`
  and, on Linux when bubblewrap is available, bind-mounted over `/tmp` and `/var/tmp` (for cleanup hygiene, not as a
  security boundary). The node never sweeps host `/tmp`.
- **Run-dir GC `trimmed` sentinel trap.** When `daemon/run_gc.go` frees a settled Dispatch's run directory after
  proving its worker stopped, it leaves the directory with `sent.done` and a synced `trimmed` marker. Worktree cleanup
  treats a missing run directory as "stop unproven" and keeps the worktree forever — never delete the `trimmed` marker
  or remove the run directory whole while its worktree still exists.
- **Shared caches and eviction.** Workers share `<nodeHome>/cache` (same volume as default worktrees so pnpm hardlinks
  stay zero-copy) while keeping per-worker `HOME`/`XDG_*` state isolated. Low-disk trimming validates Go/golangci-lint
  cache `README` headers and hex entry layout, respects Go's 1-hour `mtimeInterval` above `FloorBytes`, falls back to
  an emergency 15-minute oldest-first eviction pass only when the volume remains below `FloorBytes` (issue #2410), runs
  `pnpm store prune` only when idle, and keeps `go-mod`, state DBs, accounts, mirrors, and active Conversations
  protected. In `regenerableSharedCaches`, install trees (`corepack`, `uv-python`, `ms-playwright`, `rustup/toolchains`,
  `cargo` unpacked crates/git checkouts, `uv` archives/environments/builds/git/binaries/unpacked sdists, `npm/_npx`,
  `xdg/pnpm/dlx`, `xdg/virtualenv` images) are evicted whole via same-volume rename-aside (`.hypomnema-trash-*`), aged
  by install/use metadata rather than inner tarball mtimes, and skipped when in use by a running process;
  single-file-safe caches (`pip`, `ccache`, `npm/_cacache`, `cargo/registry/{cache,index}`, `rustup/downloads`, flat
  `uv` caches and `singleFileXDGCaches`) keep per-file LRU. Any other application's directory under `xdg` is one unit,
  as old as its newest entry: list it in `singleFileXDGCaches` only after proving that its files stand alone. At node
  start and before trimming, `Caches.RepairSharedCaches` sweeps leftover `.hypomnema-trash-*` directories and removes
  provably incomplete `corepack` and `uv-python` installs whole (issue #2961).
- **A package manager run by corepack hides its install.** Corepack loads it into its own Node process, so `/proc` names
  only corepack's launcher (or npm's title). `ProcessesUsingAny` therefore counts every install of that process's
  corepack home as used while it runs, the broken ones too: their repair waits for a later start or trim (issue #2961).
- **Build-cache byte ceiling (not only low-disk).** Go itself trims only entries unused for 5 days, and the low-disk
  passes start only below the free-space threshold, so on a big volume `<nodeHome>/cache/go-build` grew to 116 GB
  (issue #2578). Every cleanup pass (at most once per 15 minutes per cache) now also holds `cache/go-build` and
  `cache/golangci-lint` each to `Caches.GoBuildCap` (default 20 GiB, below 0 off), removing Go's own entries oldest
  first and never one used in the last 2 hours, with the same README and hex-layout checks as the low-disk passes.
- **Linux `/proc` scan holds `syscall.ForkLock`.** Conversation temp cleanup scans `/proc` under `syscall.ForkLock` so
  forking children do not race open directory handles (valid because the node never spawns with `CLONE_NEWUSER`).
- **A Dispatch's Docker objects end with it (`internal/node/dockerreap`, issue #2593).** On Linux, when the node
  reaches the Docker Engine (its `DOCKER_HOST` unix socket, else `/var/run/docker.sock`), each shim serves its worker
  the Engine on `run/<dispatch>/docker.sock`, which lives as long as the shim and so outlives a daemon restart, and sets the worker's `DOCKER_HOST` to it. Every container, network and
  volume created there gets the labels `hypomnema.dispatch=<id>` and `hypomnema.node=<node home>`, and a `docker rm`
  of one of its own containers also takes the container's anonymous volumes. A named volume a container mounts
  (`-v name:/data`, `--mount type=volume`) that the Engine does not have yet is made through the socket first with
  those labels, as compose makes its volumes (issue #2604). A shim that cannot serve the socket leaves the worker's
  `DOCKER_HOST` on the Engine itself, unlabeled, and says so in its stderr log. Testcontainers, Ryuk and compose work
  through it (Ryuk mounts that socket). Once a worker's end is reported, whatever the outcome, the node removes what
  carries its Dispatch's labels: containers with `force` and `v` (anonymous volumes), then networks, then the
  volumes it created (not forced). Each cleanup pass, the first one after a start included, counts what each
  Dispatch holds in the Engine (writable layers and volumes, class `dispatch-docker`) and removes what belongs to a
  Dispatch the node's state no longer holds live; volumes are sized (`/system/df`, which walks every volume) only
  when such a Dispatch has objects. An object without the node's two labels is never touched: the
  owner's, the node's own, another node's on the same machine. A worker that bypasses `DOCKER_HOST` (`-H`, its
  own context) is not labeled and not cleaned. A node with no Engine, or without permission, cleans nothing and
  says so at start (`node.docker_cleanup_off`); each cleanup pass probes again, and an Engine found later is used
  for the Dispatches launched from then on (`node.docker_cleanup_on`). Images and build caches are not removed. Research:
  [2026-12-11-dispatch-docker-cleanup.md](../research/2026-12-11-dispatch-docker-cleanup.md).
- **Manual scope kill only.** Unfollowed leftover scopes reported by `hypomnema-node cleanup --dry-run` are never
  auto-killed by the daemon; only the owner stops them one at a time via `hypomnema-node cleanup kill-scope --yes <id>`.
- **Legacy run directories go after a reboot, and only then (issue #2577).** A run directory from before
  `shim.identity` existed (landed 2026-11-19) has `shim.pid` and often a confirmed `exit.json`, but no identity, so
  there is no boot ID to compare. Those workers ran before Dispatch scopes existed (2026-11-28), so the Dispatch's
  named scope is empty or gone whether or not they live; the old shim wrote `exit.json` once its direct child ended,
  while that child's children could still use the worktree; and those versions set no `HYPOMNEMA_DISPATCH_ID` tag to
  scan for. The one proof taken is the boot's, by time (owner, 2026-12-16): on Linux, a `shim.pid` whose mtime is at
  least `shim.BootMargin` (1 h) before `/proc/stat`'s `btime` was written in an earlier boot, and its processes cannot
  be alive (`shim.WrittenBeforeBoot`). The margin keeps a file stamped before an early-boot clock step from passing
  for an old one. A directory with `shim.identity`, readable or not, is never judged by it, and macOS keeps legacy
  directories (its boot time moves with the clock, `internal/node/shim/boot_darwin.go`). Each path freed by this proof,
  a run directory's or a worktree whose accepted Dispatches it proves stopped, logs one `node.stop_proven_by_boot`
  line naming it. A legacy directory written in the current boot stays.
- **What stays kept (issue #2577).** A worktree one of whose accepted Dispatches has no run directory is kept
  ("run directory is missing"): a run directory has not always been removed only after a proven stop. Node versions
  before #859 (2026-11-18) removed it in `Supervisor.Release` right after a bare `shim.Kill`, and at a launch, with no
  proof; only the run GC of #2082 (2026-12-05) removed one after `stoppedForRemoval`, and since #2099 the GC keeps
  the directory with its trim mark. Nothing left on the node tells these apart. An adopted Dispatch with no live
  holder ("no verified scope … adopted …") is kept too: that check is reached only for a shim whose `shim.identity`
  names the current boot (`shim.look`), so it and its adoption are of this boot and the boot proof cannot apply; an
  adopted shim of an earlier boot is freed by the boot-ID check, a legacy one by the proof above.
- **A lost worker is reported, never killed by the daemon.** When a Dispatch's shim is gone while live processes of its
  verified scope remain and its stop is not proven (#1705), the Supervisor says so with the scope's live count
  (`runner.Supervisor.WorkerLost`), the daemon puts it on the lease heartbeat (`nodeproto.DispatchHeartbeat.WorkerLost`),
  and nothing ends, retries or kills; on the node only a proven stop ends that state, by the scope emptying or the
  owner's `kill-scope` (issue #2576, owner 2026-12-11). The control plane may end its Dispatch without that proof
  ([orchestration](orchestration.md)).
- **A silent control plane releases permitted workers after 15 minutes** (`daemon/silence.go`, issue #2929). Each lease
  beat's answer says whether the node may release that Dispatch's worker; nothing is permitted while the control plane's
  switch is off. After 15 min (`SilenceLimit`) without an answer to a heartbeat, counted from when the last answered one
  was sent, on the monotonic or the wall clock, whichever shows more, and afresh at the daemon's start, the node
  releases the permitted workers and forgets their Dispatches, then says hello with what it still holds. That is
  before the control plane's own 17 min, also when the control plane was the one that was away. A release, like the one
  a hello asks for, does not prove that the worker stopped. Every other worker runs on, and that hello decides about it.

## What a Windows node cannot do

The node is released for Windows (`hypomnema-node-windows-amd64.exe` and `-arm64.exe`, with `windows-amd64.txt` and
`windows-arm64.txt`, `deploy/release/release-node.sh`) so that the Windows app can carry it (#2364), and its Go tests run
on `windows-latest` (the `Node on Windows` job, [CI](../ci.md)). The fleet's agent CLIs have Windows builds in the
managed set: Claude Code `claude.exe`, Codex's MSVC package with `bin/codex.exe` and its Windows helpers, omp
`omp-windows-*.exe`, opencode `cli-windows-*`, and agy's `cli_windows_*.exe`
(`internal/controlplane/agentclis/lookup.go`, `internal/shared/agenttool/runtimes.go`); a single-file CLI is installed
as `<name>.exe` (`agenttool.CommandName`). What a Windows node does not do, each where it is decided:

- **No self-update.** The node updates itself only under systemd or launchd (`internal/node/service_launchd.go`,
  `managedByService`); on Windows the app that carries it brings the new binary. Its updater would also rename over a
  running `.exe`, which Windows refuses (`internal/node/update.go`).
- **No service.** `hypomnema-node install` sets up no Scheduled Task and prints the command that runs the node
  (`internal/node/install.go`, `startServiceWithEnv`); the app starts it as its child.
- **No memory ceiling.** Workers run without a systemd slice and report no cgroup measures
  (`internal/node/memlimit/probe_other.go`).
- **No private `/tmp`.** Workers get `TMPDIR` only, as on macOS (`internal/node/tempns/probe_other.go`).
- **No disk cleanup of worktrees, run folders or caches.** Every protected deletion needs a mount identity and the mount
  table, which the node reads on Linux and macOS only (`internal/node/diskguard/volume_other.go`); on Windows the
  cleanup refuses each path, so worktrees stay until removed by hand.
- **No terminal.** `Supported` is false and `StartShell` answers `ErrUnsupported`
  (`internal/node/terminal/shell_windows.go`).
- **No phone.** The Android emulator runs on Linux x86_64 only (`internal/node/device/system_other.go`).
- **Setup scripts need Git for Windows' bash or sh on the PATH** (`internal/node/worktree/setup.go`, `setupShell`), and
  repositories need `git` itself; long paths work for the node's own git commands, which set `core.longpaths`
  (`internal/node/worktree/gitconfig.go`), not for git a worker runs.
- **A worker's `gh` and `hypomnema` are a shell script for Git for Windows' bash and a batch file beside it, and
  agy's `nc` a batch file** (`internal/node/githubapp/githubapp.go`, `writeWrappers`; `internal/node/agy/nc.go`): run
  through the batch file, `cmd.exe` passes the arguments on, so one with `%`, `^`, `&` or `|` may not reach the node as
  written.
- **The real `gh` or `hypomnema` they hand a call to runs as the node's child, not in its place** (`githubapp.go`,
  `replaceWith`): Windows has no `exec`, so the node waits for it and ends with its exit code.
- **Workers end with a Job Object that allows no breakaway.** The shim leaves the node's Job when that Job allows it
  (`JOB_OBJECT_LIMIT_BREAKAWAY_OK`), as `Setsid` takes it out of the node's session on Unix; otherwise it stays in it,
  and an app that closes a kill-on-close Job ends every worker with the node (`internal/node/shim/proc_windows.go`,
  `startDetached`), as the Windows app's does on Quit.
- **No process tree or group checks.** The shim alone is its tree and `GroupGone` is never true
  (`internal/node/shim/proc_windows.go`); the worker's Job Object ends its processes instead.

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

   Confirm `<node>` keeps its original ID and shows `connected`, not `starts failing`: the restarted daemon's hello
   clears the mark a node gets when Tasks' starts failed on it and they started elsewhere (issue #2261). If you passed `--no-start`, start the daemon first
   (`"<nodeHome>/bin/hypomnema-node" run --home "<nodeHome>"` or your service manager) before checking `connected` and
   revoking the old token: `install` runs a one-shot connectivity check (`Check`) that briefly updates `last_seen_at`
   and makes `nodes list` report `connected` even before the daemon is running.

4. **Revoke the lost token** on the control plane:

   ```sh
   hypomnema nodes token list <node>
   hypomnema nodes token revoke <token-id>
   ```

- **What is kept:** the node keeps its ID, name, status, capacity and reserve settings (`--max`, `--reserve-cpu`,
  `--reserve-memory`, `--named-only`), machine/provider link, Tasks and Runs history, profiles, and placement rules.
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
