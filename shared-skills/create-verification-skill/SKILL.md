---
name: create-verification-skill
description: "Write a project's own skill, .agents/skills/verify-<app>/, that starts its app, drives it as a user does and captures proof, for a web app, CLI or service. Use when asked to make or extend such a skill. Not for checking one change, when the project already has such a skill or harness, nor for finding what is wrong across an app (flow-audit, ui-audit)."
license: MIT
---

# Create a verification skill

Every serious project needs a scripted way to drive the real app and prove behavior: launch it, exercise a feature the way a user would, and capture evidence. This skill generates that as a project-local skill (`.agents/skills/verify-<app>/`) tailored to the repo. You write the generator's output for the next agent, not for a human: it will be read cold, mid-task, by an agent that has never seen the app.

"The user" below is whoever gave you the Task. The Task that asks for this skill covers starting the app on this machine with disposable data, and writing the skill's own folder. It does not cover changing product code, adding a dependency to the project, or touching a deployed environment: ask first, or report what is missing. Never use real users' data, a production address or the owner's keys. When the repo already has a skill or documented harness that does this, extend it instead of writing a second one.

## 1. Interview the repo, not the user

Answer these from the codebase and only ask the user what you cannot observe:

- **Surface:** what does a user actually touch? A web UI, a CLI/TUI, a desktop app, an API, a mobile app, a library? A repo can have several; pick the primary one and note the rest.
- **Run:** how does the app start locally? Prefer the repo's own documented dev command (package scripts, Makefile, README quickstart). Note ports, env vars, seed data, auth.
- **Drive:** how can an agent interact with it programmatically? Existing harnesses first — Playwright/Cypress specs, expect scripts, PTY helpers, curl-able endpoints, a debug port. Only then pick a generic recipe: the browser for web (see "Drive a web app" below), a PTY harness for CLI/TUI, plain HTTP for services.
- **Observe:** what evidence can be captured? Screenshots, terminal transcripts, response bodies, logs, exit codes, DB state.
- **Isolate:** can two instances run side by side (ports, data dirs, profiles)? If not, say so in the generated skill: refusing to double-drive a shared instance beats corrupting the user's session.

If the checkout doesn't build or start as-is, report precisely what fails and stop, or fix it first when the Task covers that; a skill written against a broken base teaches wrong steps. When an irrelevant missing asset blocks startup (a static dir the API never serves, a sample config), the generated skill may create it, clearly marked as verification scaffolding, and remove it in cleanup.

### Drive a web app

Hypomnema's `agent_browser_*` tools drive a browser that every agent shares, on another machine. It opens public addresses. It refuses this machine's `localhost` and private networks (`ERR_SOCKS_CONNECTION_FAILED`), so which harness fits depends on where the app runs:

- **The app runs at an address that browser can open**, such as a preview or a staging site the Task names: use the tools. `agent_browser_open` the page; `agent_browser_snapshot` for the accessibility tree and its `@ref`s; `agent_browser_click`, `agent_browser_fill` and `agent_browser_press` to act; `agent_browser_wait_for_text` for the result, never a fixed sleep; `agent_browser_get_text` to read it; `agent_browser_screenshot` with `save_to` to keep it. A `@ref` lives only until the page changes, so the generated skill names each control by role and accessible name, and the agent finds its `@ref` in a fresh snapshot. A sign-in there is shared by every agent: use the project's test account, and say in the skill how to sign out.
- **The app runs on this machine's `localhost`**, as a dev server does: use the browser harness the repo already has, such as its Playwright or Cypress setup, with its locators by role and name. When it has none, say so and ask; do not add one, open a tunnel, or listen on a public address to get around the refusal.

Write in the generated skill which of the two it uses, and at what address.

## 2. Generate the skill

Write `.agents/skills/verify-<app>/SKILL.md` with YAML frontmatter (`name: verify-<app>` and a `description` that names the app, the surface, and when to reach for it — without frontmatter the skill never registers; the description also says that it is for proving behavior in the running app when a Task asks for it, not for every change) and these sections, each grounded in what the interview actually found (no placeholders left):

- **Launch:** the exact command that starts the app for verification, and how to tell it's ready (a log line, a prompt). Launch must reach a usable state from an empty data dir, including any migrations and seed data. Ready means usable, not just that a process answers. A database health check can pass while its init scripts are still running. Include teardown. For a short-lived CLI or TUI there is no server to keep alive: launch means build the binary (or install deps) once, then start each drive in its own isolated PTY session. Start a server as a child of the run that keeps its PID, never as a detached daemon.
- **Doctor:** one read-only check that answers "is this instance worth driving?" — process up, right version/build, port owned by us, auth valid. An agent runs this first whenever anything looks off.
- **Drive:** the harness recipe with real selectors/commands from this repo, not examples. Prefer stable handles (ARIA labels, data attributes, prompt strings, route paths) over coordinates and tab order.
- **Evidence:** what to capture for a proof and where it goes. State the proof standards: exercise the real user path, not internal setters or test-only endpoints; capture the action and the resulting state, not just the final screen; verify side effects (files written, rows inserted, messages sent) alongside what's visible; mocks only where a production boundary already isolates the external system. When the safe path is a dry-run or test mode, verify what it actually skips by observing (files, network, git refs) rather than trusting its name: some dry-runs still touch the network or open a browser.
- **Cleanup:** how to tear down instances the run created. Never kill by process name; kill what you started. Cleanup removes instances and scratch state, never the evidence: proof artifacts survive the teardown, in a location the skill names that Git ignores. A worker's `$TMPDIR` goes away with its Task, so what the reader must see goes into the pull request or the report.
- **Helpers:** any script the skill ships is executable and its invocation is shown in the skill body. A helper the reader has to reverse-engineer is not a helper.

## 3. Seed the feature map

Create `.agents/skills/verify-<app>/features/README.md` plus one file per user-facing feature you can identify (aim for the top 3-5 to start, from routes, commands, menus, or docs). Follow the shape in [`references/feature-map-example/`](references/feature-map-example/), with a README index and one file per feature. Each file answers, from the user's point of view: what the feature is, how to reach it, how to drive it with the harness, and what observable end state proves it works. The four H2s are `Sub-features`, `How to get to it (user POV)`, `Driving it with <harness>`, and `Gotchas`. If the seed data lacks a precondition that a journey needs, the journey reports a failure and the reason goes in that feature's `Gotchas`. Never weaken the journey to make it pass. The map is the repo's maintained verification source; a proof that drives one convenient entry point is incomplete when the map lists others.

## 4. Prove the generated skill before handing it over

Run its own instructions end to end once: launch, doctor, drive ONE mapped feature (one is enough; the map exists so later runs can cover the rest), capture evidence, clean up. After cleanup, confirm the evidence still exists at the named location — a cleanup that eats the proof fails this step. Fix what fails, and run the generated cleanup after every failed iteration too, so broken attempts don't strand processes and ports. A generated skill that was never executed is a draft, not a deliverable. If you proved it in a stand-in for the real target (a container in place of a fresh VM, a local stack in place of a remote one), list every setup step the stand-in did that the target will not. Those steps stay unverified until a run on the real target covers them.

Then see the journey fail: in a scratch copy, break the feature it covers, run it again, and check that it fails for that reason. Drop the break and never commit it. A journey that passes on a broken feature proves nothing; fix the journey.

## 5. Keep it true

Write in the generated skill that a change which alters a mapped feature updates that feature's file in the same change. In your report, name what you ran, where the evidence is, which mapped features you did not drive, and the break the journey caught. Claude Code reads `.claude/skills`: when the repo has no link from there to `.agents/skills`, say so in the report.

## Source

Adapted from `create-verification-skill` of pstack, cursor/plugins at commit e58dd043600587dbaf58ba315e7f2b38373eeb43 (MIT, Copyright (c) 2026 Lauren Tan, see LICENSE). The browser part is Hypomnema's; seeing each journey fail comes from cursor/plugins issue #1271.
