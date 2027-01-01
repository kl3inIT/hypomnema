# Control plane, security, and boundaries

`cmd/hypomnema` runs the control plane (`serve`), database migrations (`migrate`), read-only diagnostics (`doctor`),
owner server commands, and the client CLI (`internal/controlplane/clientcli`).

## Root package vs feature packages

- **`internal/controlplane` only assembles and holds server-side owner commands.** `serve` wiring, cross-package
  adapters (notably passing vault values into features), and direct-DB owner commands live in the root package.
- **Feature logic owns its own package.** Domain behavior (routing rules, upstream API calls, policy evaluation) belongs
  in its feature package (`modelgateway`, `subscription`, `inbox`, `speech`, `githubapp`, `machines`, `browser`,
  `websearch`, `videos`, etc.), separate from its `*store` package under `orchestration/`.

## Trust boundaries and authentication

- **Localhost is not a trust boundary.** Because Bots run shell commands on the control plane host, every local HTTP
  surface (client API, agent API, model gateway) requires bearer authentication (`bearertoken`).
- **Separate OS users.** The control plane and vault run as their own OS user (with the SQLite file mode `0600`). Bots
  run as user `coordinator` via scoped `sudoers` launchers (`deploy/coordinator/`), never sharing the control plane's
  environment or vault root key.
- **Distinct token scopes.** Owner tokens, coordinator tokens, per-chat pi tokens, per-Dispatch keys, and node tokens
  have distinct privileges checked in Go behind `clientapi`, `agentapi`, and `nodeapi`. Only the owner's token can read
  or answer an Approval or Gate.
- **Profiling stays isolated.** `HYPOMNEMA_PPROF_ADDR` serves `/debug/pprof/` on a separate loopback-only listener and
  mux, never on `HYPOMNEMA_HTTP_ADDR`.
- **Role chain length is a setting.** `HYPOMNEMA_ROLE_CHAIN_MAX` (2 to 20, default 10) bounds how many entries
  `roles routing-apply` takes for one role and Task kind ([role routing](../role-routing.md)).
- **The hand-over of a silent node's work is a setting, off.** `HYPOMNEMA_SILENT_HANDOVER` (`off`, the default, or `on`)
  lets the work of a node silent for 17 minutes go to another node, without proof that the old worker stopped
  ([orchestration](orchestration.md)); only the owner decides to turn it on (issue #2929). It is read when the control
  plane starts.
  - **Before turning it on**: no Dispatch from before migration `00321` (#2962) may still be unsettled. That migration
    left the table `approval_tasks` empty, so a Task that shared another Task's approval before it is not known to share
    it, and its worker could be released too early. A node older than #2957 states nothing and keeps the hour. With the
    switch on, a control plane away for more than 15 minutes also costs the permitted workers: their nodes release them
    ([node and disk](node-and-disk.md)).
  - **Turning it off**: set `off` and restart the control plane. No early ending follows, and each node that beats is
    told to drop its permissions; one out of contact keeps its last ones and may still release those workers. Tasks
    already handed over still keep off the node they left.
  - **Before a rollback to an executable older than #2962**: turn it off with the present one, then let each Task handed
    over start on another node, since the older one does not keep it off the node it left. Then look at the branches of
    Tasks with a Dispatch whose result ends in `(node_silence_handover)` or `(node_silence_cancel)`: the older review
    gate does not know these reasons, so a quick Task that continues such a branch can pass without the review it needs.
- **Contract-first client API.** `api/openapi.yaml` is the source of truth for `clientapi` (`oapi-codegen`),
  `clientcli`, and `web/` (`@hey-api/openapi-ts`). Every owner/coordinator operation added to the client API gets a
  `hypomnema` CLI command in the same change.
- **A module is a feature compiled in from folders of its own** (trial,
  [decision](../decisions/2026-12-30-module-trial.md); issue #3062). Its folder is
  `internal/controlplane/modules/<feature>`: its service, operations, tools, loop, skill, eval cases and tests, and a
  `README.md` with its own rules. The core names it only in `internal/controlplane/modules.go`, one import and one line;
  a repeated ID stops the start. `internal/controlplane/module` is the contract: `serve` opens each module with a Host
  (what the core gives it) and takes its Parts. `Host.Service("muse")` answers the Muse pool or nothing.
  What a control plane registered decides, not a list of names: a tool that is not registered, or that its module does
  not offer now, is neither offered nor called. A skill that requires a tool is not offered where that tool is not
  registered, whatever a Bot's stored switches say; where it is registered and only not offered now (listening with
  every source off), a Bot with access still gets the skill. The binary's tool families are the core's and those of its modules (`agenttool.UseModules`); the node
  links no module and keeps its copy of a family (`InOffer`) for a control plane that sends no line.
- **A module serves its own operations** (issue #3059). They are tagged `[module, <feature>]` in the one contract: the
  core's server (`api/oapi-codegen-server.yaml`) leaves `module` out, and the feature's `oapi-codegen.yaml` generates a
  server of its own. `clientapi.WithFeature` adds it to the same router, behind the same validator, limits and
  permission step. Its policies are beside its handler; an operation without one is refused, and a feature cannot change
  a core operation's.

## Vault, secrets, and masking

- **Envelope encryption (`internal/controlplane/vault`).** Each secret version is encrypted with its own data key
  wrapped by a root key selected by ID from `HYPOMNEMA_VAULT_KEYS` (bound to the secret's identity as associated data).
  Vault crypto uses only Go stdlib and `x/crypto` and never moves to `internal/shared`.
- **Vault values stay inside (`vault_values_stay_inside`).** `clientapi`, `agentapi`, `coordinator`, and `orchestration`
  do not open the vault directly; the root `controlplane` package wires narrow adapters that hand features only what
  they need.
- **Agent vault reads are audited and masked.** Every Bot and worker may read vault secrets through its secret tool or
  `hypomnema secret` ([ADR](../decisions/2026-12-03-agents-read-the-vault.md)); coordinator tokens and nodes may not.
  A script Routine's script gets only the secrets the owner granted it, as environment variables at each run
  ([Routines](messaging-and-bots.md#routines-internalcontrolplaneroutines)).
  Every read is recorded, and `internal/controlplane/secretmask` masks read values as `***` across kept chat messages,
  transcripts, live frames, and logs. Never log or commit secret values.

## Service proxy, Integrations, and agent tools

- **treg.to's key (`internal/controlplane/treg`, issue #3057)** is `HYPOMNEMA_TREG_TOKEN` or, when that is unset, the
  vault's generic secret `treg-api-key`, opened at each call, so adding, changing or removing it needs no restart. With
  neither, or a vault that cannot be read, no `treg_*` tool is listed, and no agent gets the `treg-research` skill or
  the "Tools" block's treg line (`controlplane.WireTreg`, issue #3073). Both follow `treg_call`: one with that tool
  switched off gets neither. Agents call `<id>:free` first; the client sends
  the id it was given once and never turns a free id into a paid one.
- **One MCP tool surface (`internal/shared/toolsmcp` + `internal/controlplane/agentapi`).** Agent capabilities are
  defined once in the control plane and exposed to every agent runtime (pi, Claude Code, Codex, ACP) over Hypomnema's
  stdio MCP server ([ADR](../decisions/2026-11-15-one-tool-for-every-agent.md)).
- **Service proxy (`internal/controlplane/serviceproxy`).** For Integrations (`google`, `lark`, `superset`, `aws`,
  remote MCP), tools hold placeholders and call through the service proxy, which evaluates policies (`ALLOW`, `DENY`,
  `ASK` — fail closed) in Go and attaches the account's real token upstream
  ([ADR](../decisions/2026-11-11-service-proxy-in-the-control-plane.md)).
- **A Bot's `gh` goes through the proxy.** A Bot's pi runs `gh` with a placeholder token; the proxy adds the
  `github.com` Connection's token, or the GitHub App's installation token for a request that names a repository the App
  covers (`serviceproxy/github_app.go`). A Bot whose scope of a `github.com` Connection names repositories
  (`ConnectionScope.Repositories`, set by the owner only: `hypomnema bots set --github-repos default=o/a`) gets, for
  every request, a token of the App limited to them (`repository_ids`, the App's own permissions,
  `githubapp.App.TokenOfRepos`), cached until 15 minutes before its hour ends. A repository the App does not cover, or
  repositories of several installations, refuse the request naming the repository; it never falls back to the
  Connection's token (issue #2237). Bots have no git on github.com; workers get theirs below.
- **Git hosts bypass the proxy.** Git tokens (or short-lived GitHub App installation tokens from `githubapp`) are
  scoped to the Dispatch's repositories without merge rights and passed to the worker environment; git traffic is not
  proxied ([ADR](../decisions/2026-11-13-worker-credentials-in-the-environment.md)). A reviewer's App token is minted
  with read permissions only (`githubapp.ReviewPermissions`), and a fork's read-only review never gets a Connection's
  token; the control plane posts the review itself (issue #2262, [CI runbook](../ci.md#the-hypomnemareview-status)).
  The automatic review of a GitLab merge request no worker made is the one read-only offer that keeps it, by the owner's
  decision ([ADR](../decisions/2026-12-24-review-outside-merge-requests-on-gitlab.md)): the version offered is first
  recorded as read by that Dispatch (`connections.maskOffered`), so its value is masked, after a restart too, and
  without a token or that record the offer waits. No read-only review gets the SSH address or key (`gitssh.go`).
- **Remote MCP servers (`mcpclient`).** Outbound connections pass through SSRF/egress guards (`egress` / `safedial`)
  so untrusted tool endpoints cannot reach private or link-local addresses. OAuth sign-in discovery probes
  `server/discover` (`2026-07-28`), falls back on `400`/`404`/`405`/`406` to legacy `initialize` (`2025-11-25`, then
  without `Mcp-Protocol-Version`) — closing any opened `Mcp-Session-Id` with `DELETE` — and checks RFC 9728
  protected-resource metadata (deduplicated; bounded to at most 6 requests to the resource server for the whole
  discovery, 4 for the probe).
- **A server's page opened from the menu (`agentapi/mcpappviews.go`, issue #3081).** A tool with a `global` entrypoint,
  under `_meta.ui` or `_meta["openai/ui"]` (the **draft** of MCP Apps, "Entrypoints"), is an entry of the owner's menu.
  Opening it calls the tool with `{}` and keeps the page and result once per entry (`mcp_app_views`), in no chat; a
  reload reads them. The page's calls are the owner's (`ownerIn`): the tools the server shows to apps, of that
  Connection at the address the page came from, and no other. They go through the service proxy's judge like any call.
  A card with no chat, Run or Routine is in the Inbox and beside the page; the call is held as usual, and one approved
  after the hold runs once when it is made again.
- **A held MCP call reads the owner's answer again (`agentapi/mcp.go`, `runMCP`).** Before each request to the server,
  after any wait for a card: a tool set to never meanwhile does not run, whoever called it and whatever was approved.
- **So does a held request of the proxy (`serviceproxy/proxy.go`, `ask`, issue #3089).** Once the owner approves, the
  answers of every action the request names are read again before the approval is used: one set to never meanwhile
  refuses it. An action on ask or allow runs as approved.

## Shared browser and egress gate

- **One shared headless Chrome (`internal/controlplane/browser`).** Agents share a pinned `agent-browser` + Chrome
  instance with per-agent sessions and idle cleanup. Control-plane-owned contexts (such as `muse`) stay separate from
  agent sessions.
- **Mandatory SOCKS5 egress gate (`browser/egress`).** Chrome routes all traffic through an in-process SOCKS5 proxy that
  enforces address classes and the owner's allowlist, preventing SSRF into localhost, tailnet, or cloud metadata
  endpoints. `websearch` page fetches apply the same address rules and mark external content as untrusted.

## Operations and self-update

- **`hypomnema doctor` is the live source of truth.** Never trust static docs for deployed versions, nodes, or
  readiness; run `hypomnema doctor [--json]` (`internal/controlplane/doctor`) on the control plane host.
- **Self-update (`internal/controlplane/selfupdate`).** Replaces the binary from verified SHA-256 release manifests
  (`internal/shared/release`), runs migrations, and rolls back on failure.
- **Slow write transactions** (#2902). The database has one writer connection. A transaction started with
  `sqlite.BeginWrite` that holds it for over 1 s logs `sqlite.slow_write` with `operation` (the Go function that
  asked, never data), `held_ms` and `waited_ms` (the wait for the connection, not counted in the hold). A new write
  transaction on the main database starts with `BeginWrite`; single statements outside a transaction are not timed.
