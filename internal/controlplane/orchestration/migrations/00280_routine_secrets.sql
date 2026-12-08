-- The vault secrets the owner grants a script Routine (issue #2422): their names, comma-joined, which its script gets
-- as environment variables at each run, as a GitHub Actions workflow gets only the secrets its author names. A change
-- of the script by anyone but the owner clears them. A read for a run is kept with the Routine and its run.

-- +goose Up
ALTER TABLE routines ADD COLUMN secrets TEXT NOT NULL DEFAULT '';
ALTER TABLE secret_reads ADD COLUMN routine_id TEXT NOT NULL DEFAULT '';
ALTER TABLE secret_reads ADD COLUMN routine_run_id TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE secret_reads DROP COLUMN routine_run_id;
ALTER TABLE secret_reads DROP COLUMN routine_id;
ALTER TABLE routines DROP COLUMN secrets;
