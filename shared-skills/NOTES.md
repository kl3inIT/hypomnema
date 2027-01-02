# Reading notes for the shared skills of issue #3094

Written 2027-01-02. Not part of any skill. Nothing here has been uploaded or shared.

| Folder | What it is | From | Licence |
|---|---|---|---|
| `property-based-testing` | new skill | trailofbits/skills `c8b882174a4a67ef0ff56ea9eb1f02fd62e764e5` | CC-BY-SA-4.0 |
| `formal-verification` | new skill, one in place of two | cursor/plugins `e58dd043600587dbaf58ba315e7f2b38373eeb43`, pstack `create-formal-verification-skill` and `statechart` | MIT |
| `create-verification-skill` | new skill | same commit, pstack `create-verification-skill` | MIT |
| `test-audit` | the shared skill as a worker has it, one line added | the worker's copy, 2027-01-02; the line after mattpocock/skills `558baad362af1352fb24c7998d758ba15ed8d581` | see "Open points" |

## Decisions

| Decision | Reason | From |
|---|---|---|
| Formal verification is **one** skill; the statechart guide is a reference file in it | The chart is only used to read a TLA+ result, and a second description would cost every worker. The guide is loaded only when a model exists | Task; Agent Skills' references |
| A kept, project-local check is written only when the Task asks for it | #1464 ended with "do not put in CI"; a check must be read again at each change of the covered code | #1464 |
| Java and TLC come from our script `install-tlc`, not mise | mise is not on the node, and upstream's `java@temurin-25` names no exact version and no checksum | TLC version and checksum: upstream `run.ts:67`; the manual install: #1464's trial; checksums: Adoptium |
| `statechart` no longer installs anything; it needs `TLA2TOOLS` and `JAVA` | One visible install step, and no network from a check | upstream's own `TLA2TOOLS` path |
| `create-verification-skill` is its own skill, `flow-audit` stays as it is | See the comparison below | Task |
| `maintain-*` skills are not added; the two rules needed from them (sync commit, see it fail) are in the texts | Each would cost every worker a description; the author's evaluation found "no real gain" in correctness (docs/research/2026-11-30-model-checking-dispatches.md) | that note |

## `flow-audit` compared with `create-verification-skill`

| | `flow-audit` | `create-verification-skill` |
|---|---|---|
| Question | Who can see and do what in each state; do code, spec and tests agree; what is slow | How does an agent start this app, act as a user and prove the result |
| Method | Reads code, schema, specs, tests and logs; fills a role × state × surface table | Starts the app with disposable data and drives it |
| Output | Issues with evidence | `.agents/skills/verify-<app>/` in the project, with a feature map |
| Writes to the repository | No: "Read-only: it files issues with evidence, it does not fix" | Yes: that folder |
| Starting, readiness, teardown, evidence of a run | Not covered | The main part |

They do not overlap: `flow-audit` has no step that starts or drives an app, and its "Do not" list forbids what the other
one produces. Extending it would break its read-only promise, so the new skill is separate, and each description names
the other. `ui-audit` is closer (it takes pictures of a running app), but it expects the repository to have a skill that
runs the app already ("the one that runs the app, for example `run-beyondpilot`"): this skill makes that one.

## What was read

Every file that is shared, and the scripts' sources, were read in full. Not read in full: the statechart test files,
which are not shared (`test/java.ts` and `test/tlc.ts` were read, and the others searched for network and install calls),
and the evals of property-based-testing, which are outside the skill's folder (its two READMEs were read).

"Nothing" in the last column means: no download, no command run, no write outside its folder, nothing sent, and nothing
told to the agent that our rules forbid.

### trailofbits/skills, `property-based-testing`

| File | What it does | Downloads, runs, writes, sends, or conflicts with our rules |
|---|---|---|
| `SKILL.md` | Catalogue of properties, two ways a test proves nothing, which reference to read | Nothing. `effort: low` in the frontmatter lowers the session's effort: removed. Says that a new dependency is the user's decision |
| `references/generating.md` | Designing generators and settings (Hypothesis) | Nothing |
| `references/refactoring.md` | Changes that expose a property | Nothing. Changes to production code are suggested, "their call, not yours" |
| `references/reviewing.md` | Judging existing property tests | `rg` searches, read-only |
| `references/interpreting-failures.md` | Wrong property, unclear spec or real bug | Nothing |
| `references/libraries.md` | Library for each language; Echidna and Medusa | `rg` search, read-only; links to secure-contracts.com |
| `README.md` (left out) | How the authors evaluate the skill | Commands that run `claude` for about $36 a sweep |
| `agents/openai.yaml`, `assets/*.svg` (left out) | Display name, colour and logo | Nothing; the logo is a brand mark |
| `LICENSE` (repository root) | CC-BY-SA-4.0 | Attribution, a notice of changes, and the same licence for adapted copies |

### cursor/plugins, pstack `create-formal-verification-skill`

| File | What it does | Downloads, runs, writes, sends, or conflicts with our rules |
|---|---|---|
| `SKILL.md` | Pick one property and a tool, verify it, write a project skill | No command. `disable-model-invocation`, `/statechart`, `/maintain-formal-verification-skill`: removed. Always writes a project skill: now only when asked |

### cursor/plugins, pstack `statechart`

| File | What it does | Downloads, runs, writes, sends, or conflicts with our rules |
|---|---|---|
| `SKILL.md` | How to write the spec, the view and read the report | "The first run installs TLC and Java with mise and needs the network": **confirmed** |
| `references/render.md` | Draws a chart as SVG with "Pele" | `npm install` of `pele@1.9.0` (MIT, no dependencies, no install script, github.com/obsidianmd/pele). Library on this machine: no chart is sent. Only when an image is asked for |
| `scripts/statechart` | Shell launcher: finds Node, Bun or Deno | Runs `--version` of each, then the script |
| `scripts/statechart.ts` | Command line; stages the output | Writes the `--out` folder (must be new or empty), a hidden stage folder beside it and a folder in `$TMPDIR`; removes both. Starts a worker in its own process group and a small `/bin/sh` that kills the group and removes the two folders if the parent dies. Neither outlives the command |
| `scripts/run.ts` | Runs SANY and TLC, reads the results | **Upstream: `mise install` of Java and TLC** (TLC with SHA-256, Java without). Runs Java several times, one TLC worker; no memory or time limit. Writes only under `$TMPDIR`. Ours: no install |
| `scripts/worker.ts` | Loads the view and writes the files | **Imports the `--view` module, so it runs that code.** The view is the agent's own file |
| `scripts/pipeline.ts`, `scripts/ir.ts` | Joins the steps; shared types and helpers | Nothing |
| `scripts/frontends/config.ts` | Reads the TLC config | Nothing |
| `scripts/frontends/dot.ts` | Reads TLC's graph dump | Nothing |
| `scripts/frontends/marks.ts` | Reads the states that break a rule | Nothing |
| `scripts/frontends/messages.ts` | Reads TLC's tool messages | Nothing |
| `scripts/frontends/spec.ts` | Reads SANY's XML and the rules | Nothing |
| `scripts/frontends/trace.ts` | Reads a counterexample with a loop | Nothing |
| `scripts/frontends/value.ts` | Reads TLA+ values | Nothing |
| `scripts/frontends/verdict.ts` | Which rule broke, how many states | Nothing |
| `scripts/frontends/view.ts` | Checks the view's exports | Calls the view's functions |
| `scripts/backends/cfg.ts` | Writes the config and two helper modules | Returns text only |
| `scripts/backends/mermaid.ts` | Writes the chart, with labels escaped | Nothing |
| `scripts/backends/plain-text.ts` | TLC's messages as plain text | Nothing |
| `scripts/backends/report.ts` | Writes the report | Nothing |
| `scripts/passes/*.ts` (8 files) | Shortest paths, labels, regions, marks, checks that the chart does not lie | Nothing |
| `scripts/package.json`, `tsconfig.json` | Module type; test command; editor settings | `fast-check` for the tests only |
| `scripts/test/` (left out) | 377 files, 2.7 MB: tests and recorded TLC output | The tests install `pele`, `mermaid` and `jsdom` from npm into `~/.cache/statechart` |

Upstream's report does not say when an action never fires, or show TLC's warning (cursor/plugins #1235, still open).
The skill therefore also runs TLC with `-coverage 1 -continue`.

### cursor/plugins, pstack `create-verification-skill`

| File | What it does | Downloads, runs, writes, sends, or conflicts with our rules |
|---|---|---|
| `SKILL.md` | Interview the repo, write the project skill, prove it | Starts the app (its purpose). Writes `.cursor/skills/`: now `.agents/skills/`. "Fix that first" when the app does not build: now only when the Task covers it. tmux: removed, workers may not detach processes |
| `references/feature-map-example/*.md` (3) | An example feature map of a made-up Notes app | Nothing. `/tmp` changed to `$TMPDIR` |

### mattpocock/skills, `tdd`, mock drift only

`skills/engineering/tdd/SKILL.md:32`: take a mock's behaviour from "a recorded response, the dependency's docs or types,
a contract test". `test-audit` had nothing on this: its two mock lines are about a mock that implements the asserted
behaviour, or one mock for different APIs. One line was added to its junk patterns. Three sources are named, as the
issue asks; "a contract test" is left out.

## What was changed

Get the upstream, then run the commands from `shared-skills/`:

```sh
U=$(mktemp -d)
get() { git init -q "$U/$2" && git -C "$U/$2" fetch -q --depth 1 "https://github.com/$1" "$3" && git -C "$U/$2" checkout -q FETCH_HEAD; }
get trailofbits/skills tob c8b882174a4a67ef0ff56ea9eb1f02fd62e764e5
get cursor/plugins cur e58dd043600587dbaf58ba315e7f2b38373eeb43
P=$U/cur/pstack/skills

git diff --no-index "$U/tob/plugins/property-based-testing/skills/property-based-testing" property-based-testing
git diff --no-index "$P/create-formal-verification-skill/SKILL.md" formal-verification/SKILL.md
git diff --no-index "$P/statechart/SKILL.md" formal-verification/references/statechart.md
git diff --no-index "$P/statechart/references/render.md" formal-verification/references/render.md
diff -ru -x test "$P/statechart/scripts" formal-verification/scripts
git diff --no-index "$P/create-verification-skill" create-verification-skill
```

- `property-based-testing`: only the frontmatter (shorter description, `license`, no `effort`). Body and references are
  byte for byte upstream's. `LICENSE` and `NOTICE.md` added.
- `formal-verification/scripts`: `run.ts` without the mise install; `package.json` without the tests; `tsconfig.json` and
  `test/` left out; `install-tlc` is ours.
- `test-audit`, the whole diff:

```diff
 - mocks that implement the asserted behavior, or one identical mock standing in
   for different APIs;
+- a fake whose answers do not come from a recorded real answer, the vendor's documentation or its types;
```

## Proof: the statechart on a node

Node `hn-fci-k8s-aioffice-application` (Linux x86_64, Node 24.23.0), 2027-01-02, as the worker's user, no sudo. Model: a
worker sends one result to a server over a link that can drop once; the bug is that it forgets the result when it is
sent, not when it is saved.

| Command | Result | Time |
|---|---|---|
| `statechart Deliver.tla` with no Java or TLC set | exit 2, names the two variables and `install-tlc` | |
| `install-tlc "$TMPDIR/tlc"` | Temurin JRE 25.0.5.1+2 and TLC 1.7.4, both checksums checked | 6.3 s |
| `statechart Deliver.tla --view view.mjs --out out` | exit 1; 11 states. `SavedAtMostOnce` **holds**; `NeverLost` **breaks** in 3 steps: sends its result, the link drops, forgets it | 4.9 s |
| the same with the guard added (`saved = 1` before forgetting) | exit 0, every rule holds, 8 states | 3.1 s |
| TLC with `-coverage 1 -continue` | each action's count; every action fired | about 1 s |
| `npm install ... pele@1.9.0`, then `render` | an SVG of 8 kB, not looked at as a picture | 1.7 s |

- **Installed:** only the folder given, `$TMPDIR/tlc`, 194 MB. Nothing in `$HOME`, no service, no change to PATH.
- **Remove:** delete that folder. On a node it goes with the Task's `$TMPDIR`. Java also leaves small `hsperfdata_*` files
  in the temporary folder.
- **Network:** `install-tlc` reads github.com, about 65 MB. `statechart` uses none.
- **Other machines:** Linux arm64 and macOS arm64 have their archives' checksums and layout checked, but were not run.
  Any other platform must bring its own Java and TLC.
- **Upstream's tests** on the scripts as shared here, with real TLC 1.7.4 and Node 24: 373 of 373 pass, in 6 minutes. They
  need a full JDK: with the JRE that `install-tlc` installs, the one test that compiles a Java file
  (`config-fuzz.test.ts`) fails and the other 372 pass. The skill itself needs only the JRE.

The shared browser was tried too: `agent_browser_open` opened `https://example.com/` and refused
`http://127.0.0.1:38417/` on the node with `ERR_SOCKS_CONNECTION_FAILED`. The egress gate refuses loopback and private
addresses unless the owner allows them (`internal/controlplane/browser/egress/policy.go`, `Refusal`). So a worker cannot
drive its own dev server with those tools, and the skill sends that case to the project's own harness.

## Upload check

Read with `skillpack.FromArchive`, which the upload calls (`internal/controlplane/clientapi/skills.go:201`), on a zip of
each folder. All four are valid.

| Skill | Zip (limit 25 MiB) | Unpacked (limit 64 MiB) | Files (limit 2000) | Description (limit 1024) |
|---|---|---|---|---|
| `property-based-testing` | 18 kB | 42 kB | 8 | 467 |
| `formal-verification` | 64 kB | 159 kB | 33 | 366 |
| `create-verification-skill` | 10 kB | 20 kB | 5 | 353 |
| `test-audit` | 6 kB | 13 kB | 2 | 221, unchanged |

The zip must keep the executable bit of `scripts/statechart` and `scripts/install-tlc`; a zip made on Windows loses it,
and the two are then run with `sh`.

## Tokens in every worker's context

Counted with the gateway's `/v1/messages/count_tokens` for `claude-opus-5-6`, on the line a Claude Code worker sees
(`- hypomnema:<name>: <description>`), less the count of an empty message. Another model counts differently.

| Skill | Tokens |
|---|---|
| `property-based-testing` | 180 |
| `formal-verification` | 133 |
| `create-verification-skill` | 132 |
| **All three together** | **445** |

`test-audit` adds none: its description did not change.

## Open points

- `property-based-testing` is CC-BY-SA-4.0: whoever passes on a changed copy must keep the licence, the credit and the
  list of changes. Using it to write tests puts no licence on the tests.
- `test-audit` as shared today has no licence or source in its folder, though `flow-audit` says it is OpenClaw's (MIT).
  Left as it is, since only one line was to change.
- `test-audit` names OpenClaw's own tools (`$openclaw-testing`, `scripts/run-vitest.mjs`) that no project here has. Not
  changed, for the same reason.
- Nobody has used these skills on a real repository yet; that is the next part of the issue.
