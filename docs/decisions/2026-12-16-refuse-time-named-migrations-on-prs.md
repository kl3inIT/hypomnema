# Refuse time-named migrations on pull requests

Date: 2026-12-16. Status: accepted by the owner on 2026-12-16 (issue
[#2770](https://github.com/kl3inIT/hypomnema/issues/2770), his decision in the issue's comment); implemented with
it. Supersedes the "stays green with that name while open" part of issue
[#954](https://github.com/kl3inIT/hypomnema/issues/954) (which had no separate file in `docs/decisions/`); steps
1–2 of #954 (`make migration-create` for timestamped authoring and `make migration-fix` for sequential numbering)
stand.

## Context

Issue #954 introduced goose hybrid versioning (`make migration-create` writes a 14-digit timestamped SQL file;
`make migration-fix` renames it to the next 5-digit sequential number) and allowed time-named migrations to stay
green on pull requests (`MIGRATION_TIMESTAMPS=allow` on `pull_request`), refusing them only on pushes to `main`.
Running `make migration-fix` right before merge lived only as a written rule in `AGENTS.md`.

On 2026-12-15, PR #2767 merged into `main` (`750a23dc`) with a time-named migration still unfixed because the
worker turning on auto-merge skipped the `AGENTS.md` step and both `Required` and `migrations-current` were green.
`main`'s push CI then failed. A written rule without a PR gate can be forgotten by both people and auto-merge.

## Decision

- **Refuse time-named migrations on pull requests as well as pushes to `main`.** CI's `Check migrations` step
  (`.github/workflows/ci.yml`) runs `make migration-check` with `MIGRATION_TIMESTAMPS=refuse` on every event
  (`pull_request`, `push`, `workflow_dispatch`), and `Makefile` defaults `MIGRATION_TIMESTAMPS ?= refuse`.
  When any 14-digit timestamped file is present, `migration-check` fails with:
  `migrations named by their time; run make migration-fix after merging main:`.
- **Keep hybrid creation locally, fix before pushing.** `make migration-create NAME=...` stays timestamped so
  local authoring does not collide; the author runs `make migration-fix` (after merging `main` if needed) before
  the first push. If `main` takes that number while the PR is open, the existing `migrations-current` commit status
  (`.github/workflows/migrations-current.yml`, #1263) turns the PR red until `main` is merged and
  `make migration-fix` is run again.

## Alternatives considered

- **Coder's `LATEST` sentinel file** (`coder/coder` `scripts/check_migrations_latest.sh:1-121`). Every migration
  PR rewrites the same `LATEST` file so parallel PRs conflict in git. Left out: an extra tracked file and script
  for what `MIGRATION_TIMESTAMPS=refuse` plus `migrations-current` already enforce.
- **Refuse time-named migrations only when `auto_merge_enabled` is set** (or gate auto-merge in the control plane).
  Left out: no reference does this, and a person merging manually could still land an unfixed migration.

## Consequences

- Neither a person nor auto-merge can land a time-named migration onto `main`: `Required` is red until
  `make migration-fix` is run and pushed.
- Parallel PRs that both add migrations now pick sequential numbers before pushing; when the first merges,
  `migrations-current` turns the second red (as it already did after #1263) and the author merges `main` and runs
  `make migration-fix` again.

## Sources

- [2026-12-16-unfixed-migrations-on-main.md](../research/2026-12-16-unfixed-migrations-on-main.md)
- Omnara (`omnara-ai/omnara@799c4af`): `tools/ci/migrationcheck/checker.go:75-114, 250-263`, `Makefile:105, 180-223`,
  `.github/workflows/ci.yaml:66, 71-75`
- goose (`pressly/goose@816f48e`): `README.md:506-524`, `fix.go:11-50`
- Coder (`coder/coder@4425c4b`): `scripts/check_migrations_latest.sh:1-121`
