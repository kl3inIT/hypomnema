---
name: formal-verification
description: "Model-check one promise of the code, in TLA+ by default, and show the result as a statechart. Use when events can come in a bad order and a loss is costly: concurrency, retries, leases, crashes between two writes, messages delivered twice. Not for ordinary changes, a single transaction, CRUD or UI work, nor for wrong results on some input (property-based-testing)."
license: MIT
---

# Formal verification of one property

A test checks the cases that someone thought to write. Formal verification checks every case in a stated scope: every order of steps in a model, every input up to a bound, or every input. This skill finds the part of the repo where that matters most and verifies one property of it. The reader must be able to trust the result and act on it without learning the verification language.

"The user" below is whoever gave you the Task. Stay inside that Task: do not change product code, add a dependency to the project, start a service or put the check in CI unless it asks for that. Scratch files, the tools and broken variants of the code stay in `$TMPDIR` and are never committed.

## When not to

Stop and say so, and use ordinary tests, when:

- the change is ordinary: one caller, one transaction, no retry, no crash window, nothing that two actors write;
- a wrong order is possible but costs little: a refresh or a second click repairs it;
- the question is whether one function is right for every input: that is the `property-based-testing` skill;
- you cannot state the promise and the harm in one plain sentence each.

## Choose the target from the code

Answer from the codebase, and ask the user only what you cannot observe. If the user named an area or a bug, start there.

A good target is a promise the code makes, where a break harms users and tests rarely reach the case that breaks it. Choose the strongest such target in the scope you were given, not the one that is easiest to verify. Take one property. Write it in the user's words first, and say how you read each word in the model; when a reading decides whether something counts as a break, ask.

## Let the question choose the tool

Pick the tool that answers the question at the lowest cost: a model checker, a proof assistant, an SMT-backed verifier, or another tool. Whether events can happen in a bad order usually suits a model checker over a small model of the design, and TLA+ is the default for that in any language. Whether the code itself behaves for every input, as with memory safety, overflow, or a data-structure invariant, usually suits a verifier that runs on the code. If no verifier runs on this language, say so, and test the real code with generated inputs, not a hand model of the function. A property that must hold at every size, where a bound is not enough, can need a proof. Prefer a tool that the repo's developers can install and run, and tell the user why you chose it.

For TLA+, install the pinned Java and TLC, without administrator rights:

```sh
<skill dir>/scripts/install-tlc "$TMPDIR/tlc"   # about 65 MB from github.com, checked against SHA-256
. "$TMPDIR/tlc/env"                             # sets TLA2TOOLS and JAVA; source it in each new shell
```

To remove them, delete that folder.

## What makes it good

- **True to the code.** Every part of the model or proof points to code that a reviewer can open. Names come from this repo. Note the commit you read.
- **The code's real step boundaries.** What the model treats as one indivisible step is one indivisible step in the code: one transaction, one message handled, one write to disk. Where the code does two, the model has two, and a crash or another actor can come between them. Merging them hides exactly the bugs you are looking for. Check these, which a model of ours got wrong:
  - an answer handled, a row written and a process started are three steps, not one;
  - what the code sends again on a reconnect or a restart can happen again in the model, not only in `Init`;
  - an outcome counts when it has happened, not when it has been scheduled: "a retry is set" is not "it ran again".
- **Able to fail.** A check that you have never seen fail proves nothing. List the guards the property rests on, such as a check, a lock or an order of two writes. Break each one alone, in a scratch copy of the code and in the model, and see the check fail for that reason. A guard whose break the check misses goes in the report as missed. Run the existing tests on each broken copy too: a break that they miss and the model catches is worth a test.
- **Nothing passes because nothing happened.** A rule can hold because the step that could break it never fires. Read TLC's own output, its warnings included, and run it once with `-coverage 1` (see below): explain each action that never fired. Say whether the search reached its bound.
- **Findings stay findings.** When the current code breaks the property, report it with the counterexample in the code's terms. Do not weaken the property or the model until it passes.
- **Replayed on the real code.** A counterexample is a lead until each of its steps has happened in the real code, as a test or a live repro. If a step cannot happen, the model is wrong: fix it and say what was wrong.
- **Honest about scope.** Say what is verified, under which bounds and assumptions, and what is left out. A pass covers the model or the bound, not the whole system. Ask for a review that compares the model with the code step by step, not only one that reads the result.
- **Readable without the tool.** State the property and the harm in one plain sentence each. Tell a counterexample as a short sequence of steps in the code's words.
- **Cheap to rerun.** One command, a reproducible tool version, and a run short enough that the next agent will use it on every relevant change.

## Read a TLA+ result

Read every result of a TLA+ model with [references/statechart.md](references/statechart.md): `scripts/statechart` checks the rules, shows each violation as its shortest path in plain words, and draws how the system moves between states. It does not show TLC's coverage, so also run TLC itself once:

```sh
"$JAVA" -cp "$TLA2TOOLS" tlc2.TLC -workers 1 -coverage 1 -continue -metadir "$TMPDIR/tlc-states" -config SPEC.cfg SPEC.tla
```

Each action has a line such as `<LinkDrops line 11 ...>: 2:3`, new states and then all steps; `0:0` is an action that never fired. Without `-continue`, TLC stops at the first break and the counts are not complete.

## Keep the check, only when the Task asks for it

A kept check has to be read again each time the covered code changes. When the Task asks only for an answer, report it and stop here.

When it asks to keep the check, write a project-local skill, `.agents/skills/verify-<area>/SKILL.md`, with frontmatter that names the area and says when to use it. Write it for an agent who reads it cold, mid-change, and has never seen your work. From the skill alone, that agent must be able to tell whether a change touches the verified code, run the check, tell a real bug from a modeling error, and update the verification when a change is intended. Use this repo's real commands, paths, and nouns, and leave no placeholders.

- Record which files and functions each check covers, and the sync commit: the commit at which you last confirmed that the verification describes them. The next agent reads every change to the covered code since then, and moves the sync commit forward only after it confirms that the verification describes the code at the new commit.
- Pin the tool: copy `scripts/install-tlc` beside the model, or name the same versions and checksums.
- Name this skill, `formal-verification`, for reading a result as a statechart. Its commands, options and paths change between releases and machines, so copy none of them.

Prove it before you hand off: follow the generated skill once, as the next agent would, on a scratch change that breaks the property in the real code. It must catch the break. Then drop the scratch change and confirm that the check is back where it started: passing, or failing only on the findings you will report. If the skill misses the break or a step does not run, fix the skill or the verification, not the scratch change.

## Hand off

Tell the user what you verified, which tool you used and why, the bounds, what the check found in plain words, each guard you broke and whether the check caught it, how to run it, and what it does not cover. Suggest a second target only if you found a close one.

## Source

Adapted from `create-formal-verification-skill` and `statechart` of pstack, cursor/plugins at commit e58dd043600587dbaf58ba315e7f2b38373eeb43 (MIT, Copyright (c) 2026 Lauren Tan, see LICENSE). The step boundaries, the guards broken one by one and the actions that never fire come from Hypomnema's own trial (issue #1464) and from cursor/plugins PR #1221 and issue #1235.
