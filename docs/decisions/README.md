# Decisions

Architecture decision records. Record a decision only after it is accepted and its implementation has started.

- Name each file `YYYY-MM-DD-short-slug.md`, so parallel sessions never collide on a number.
- Sections: Context, Decision, Alternatives considered, Consequences, Sources.
- Records are append-only. To change a decision, write a new record that supersedes the old one and add one line at
  the top of the old one pointing to it.

Decisions agreed but not yet implemented live in [vision.md](../vision.md) and the
[research](../research/2026-11-06-platform.md).

| Record | Decision |
|---|---|
| [2026-11-07-two-deployables.md](2026-11-07-two-deployables.md) | Two binaries in one module, the vault inside the control plane, three enforced boundaries |
| [2026-11-07-sqlite.md](2026-11-07-sqlite.md) | SQLite for the control plane: one file, one connection, WAL, private permissions |
| [2026-11-07-build-not-adopt-omnigent.md](2026-11-07-build-not-adopt-omnigent.md) | Build Hypomnema for one owner rather than adopt Omnigent; read its code as a reference |
| [2026-11-09-coordinator-cli-and-skill.md](2026-11-09-coordinator-cli-and-skill.md) | Coordinators drive orchestration with the `hypomnema` CLI and a skill, not MCP; pi keeps its own tools |
| [2026-11-10-model-gateway.md](2026-11-10-model-gateway.md) | The model gateway serves a declared model table, subscriptions included; vendor CLIs go straight to their vendor |
| [2026-11-10-owner-reads-secret-values.md](2026-11-10-owner-reads-secret-values.md) | The owner's token can read a secret's value, one at a time and recorded; an agent never can (the agent part superseded on 2026-12-03) |
| [2026-11-11-service-proxy-in-the-control-plane.md](2026-11-11-service-proxy-in-the-control-plane.md) | One service proxy in the control plane holds an account's token and asks the owner before a write; no proxy on a node for Integrations |
| [2026-11-13-worker-credentials-in-the-environment.md](2026-11-13-worker-credentials-in-the-environment.md) | A worker's Claude and git host tokens stay in its Dispatch's environment; no proxy on the node, no credential sessions (the Claude part superseded on 2026-11-14) |
| [2026-11-14-claude-code-workers-only-through-the-gateway.md](2026-11-14-claude-code-workers-only-through-the-gateway.md) | A Claude Code worker runs only through the model gateway with its Dispatch's key; the subscription token never leaves the control plane |
| [2026-11-15-one-tool-for-every-agent.md](2026-11-15-one-tool-for-every-agent.md) | A capability an agent uses is one tool in the control plane, reaching Bots and workers over one MCP server; a skill only teaches method; a CLI command is an optional door |
| [2026-12-03-agents-read-the-vault.md](2026-12-03-agents-read-the-vault.md) | Every Bot and worker reads every vault secret with its secret tool or `hypomnema secret`; each read recorded, its value masked as `***` in what the control plane keeps |
| [2026-12-16-refuse-time-named-migrations-on-prs.md](2026-12-16-refuse-time-named-migrations-on-prs.md) | Refuse time-named migrations on pull requests as well as pushes to `main` (supersedes the PR-allowance part of issue #954) |
| [2026-12-24-review-outside-merge-requests-on-gitlab.md](2026-12-24-review-outside-merge-requests-on-gitlab.md) | The automatic reviewer of a GitLab merge request no worker made reads with the repository's Connection token, which can write; the existing read-only mode and its instructions stand between, and no new guard is built |
| [2026-12-30-module-trial.md](2026-12-30-module-trial.md) | Try Social listening as a module compiled into the binary, with a counted stop; no rule until its deletion drill passes |
