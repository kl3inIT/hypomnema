# Try one feature as a compiled-in module

Date: 2026-12-30. Status: accepted by the owner on 2026-12-30 (issue
[#2964](https://github.com/kl3inIT/hypomnema/issues/2964), its
[design, version 3](https://github.com/kl3inIT/hypomnema/issues/2964#issuecomment-8214806092) and the
[decision](https://github.com/kl3inIT/hypomnema/issues/2964#issuecomment-8215472204)); a trial, not a rule.

## Context

The goal is a light core: a feature can be added or deleted without touching much else. Today the core's central lists
and tests name features. Deleting Social listening in a scratch copy of `d5537ee95` took 34 files edited by hand
outside its folders; 28 with its files only moved together; 11 as a module.

## Decision

Try the module form on one feature, Social listening: compiled into the same binary, in its own folders, named by the
core in one list. The trial is numbers 1 to 6 of the design:

1. Record the goal, the trial and its stop.
2. Split its API and move its handler and tests.
3. Move its web route folder and add its `module.ts`.
4. Send its tool text in the offer to nodes.
5. Add the module contract, the list and the boundary checks, with Social listening as the first user.
6. The deletion drill: delete it in a scratch copy and count. Nothing is merged.

The way of counting is fixed before the trial starts:

- **Files:** every file outside the feature's folders that the drill edits by hand so that build, type check, the web
  client's lint, tests, prompt tests and browser tests pass and no document is left wrong. That includes the node's copy
  of the tool text and any file changed to keep stored permissions. Files deleted whole and generated files are not
  counted.
- **Lines:** those that numbers 2 to 5 together add to shared code and settings, that is outside the feature's own
  files, without generated code, tests, documents and moved lines.

The stop: more than 13 files edited by hand, or one core test that names the feature, or more than 600 lines added to
shared code and settings over numbers 2 to 5. Then numbers 5, 4, 3 and 2 are reverted, newest first.

The rule for new features (number 7) and switching a feature on and off (number 8) go back to the owner with the
drill's result.

## Alternatives considered

- **Change nothing.** Sound if few features will be added or removed: for one deletion the module form does not pay.
- **Only move the files together.** It saves 6 of the 34 edits, and the central lists and core tests still name the
  feature.
- **Load plugins at run time.** Such hosts solve third-party code, which Hypomnema does not have, and are large.

## Consequences

The scratch version added about 470 lines to shared code and settings without number 4, and about 150 to shared tests.
The program gets no smaller or faster. Until the drill passes, the module is not a pattern to copy
([conventions](../conventions.md#reference-based-design-and-scope-control)).

## Sources

The [design](https://github.com/kl3inIT/hypomnema/issues/2964#issuecomment-8214806092) compares how octo-server,
Sailry, Caddy, Pi Roam and others do it, with paths, revisions and the scratch measurements.
