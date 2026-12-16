# Unfixed time-named migrations reaching main (issue #2770)

Date: 2026-12-16. Question: how do references prevent timestamped or conflicting migrations from landing on `main`
when PRs use hybrid or sequential migration numbering?

## Context

Under issue #954, Hypomnema allowed 14-digit timestamped migrations to stay green on pull requests
(`MIGRATION_TIMESTAMPS=allow` on `pull_request` in `.github/workflows/ci.yml`), relying on `AGENTS.md` to remind
authors and workers to run `make migration-fix` right before merge. PR #2767 merged into `main` (`750a23dc`) with
`20261215033809_task_attempts.sql` still named by its time, turning `main`'s push CI red.

## What was read

Clones in `$TMPDIR/refs` (shallow, sparse), at the revisions named.

| Reference | Rev | What it does | Where |
|---|---|---|---|
| goose | `pressly/goose@816f48e` | Hybrid versioning: `goose create` uses the current timestamp during development; `goose fix` renames timestamped files to 5-digit sequential numbers (`%05v`) preserving timestamp order. Docs recommend running `fix` in CI when ready for production (and note opt-in out-of-order execution via `-allow-missing` / `goose.WithAllowMissing()`, added in 2021 v3.3.0). | `README.md:506-524`, `fix.go:11-50` |
| Omnara | `omnara-ai/omnara@799c4af` | `make migration-create` runs `goose create` (timestamped); `make migration-fix` runs `goose fix` and pads to 6 digits (`NNNNNN_name.sql`). On every PR and push, `make verify-static` runs `make migration-check`, and `make compatibility-check` (`pull_request \|\| push`) runs `migration-compat-check`: both call `checkSnapshot`, which rejects non-6-digit names (`validateMigrationPath`) and any gap/wrong number with `"%s must be migration %06d; run make migration-fix after rebasing"`. | `tools/ci/migrationcheck/checker.go:54-58, 75-114, 250-263`, `Makefile:105, 180-223`, `.github/workflows/ci.yaml:66, 71-75` |
| Coder | `coder/coder@4425c4b` | Sequential 6-digit migrations plus a tracked `coderd/database/migrations/LATEST` file naming the newest migration. Every migration PR edits the same line in `LATEST`, turning parallel migration PRs into git merge conflicts even if CI passed; `check_migrations_latest.sh` rejects duplicate numbers and stale `LATEST`, pointing authors to `coderd/database/migrations/fix_migration_numbers.sh`. | `scripts/check_migrations_latest.sh:1-121` (purpose and `--write` `:1-82`, duplicate and `LATEST` checks `:84-121`) |

## Decisions (approved by the owner, 2026-12-16)

| Decision | From |
|---|---|
| Run `make migration-check` with `MIGRATION_TIMESTAMPS=refuse` on pull requests too (and as the `Makefile` default), failing with `"run make migration-fix after merging main"`. | Omnara `tools/ci/migrationcheck/checker.go:86-111, 250-263`, `.github/workflows/ci.yaml:66, 71-75` |
| Keep `make migration-create` (timestamp while writing) and run `make migration-fix` before the first push; rely on the existing `migrations-current` status when `main` takes the number while the PR is open. | goose hybrid versioning (`README.md:506-524`, `fix.go:11-50`); #954 steps 1–2; #1263 |
| Supersede the "stays green with that name while open" part of #954 in a new ADR, `AGENTS.md`, `docs/ci.md`, `docs/conventions.md`, `docs/internals/orchestration.md`, and the comment in `internal/node/runner/prompt.go:341-345`. | `AGENTS.md` "Changing an earlier decision" |

Left out:
- Coder's `LATEST` file (adds a tracked sentinel file and script for what `MIGRATION_TIMESTAMPS=refuse` + `migrations-current` already block).
- Refusing time-named migrations only on `auto_merge_enabled` (no reference does it; a manual merge could still land an unfixed migration).
