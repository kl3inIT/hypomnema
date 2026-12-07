-- What a Dispatch's worker used over its run, read by its shim from its scope's cgroup as it ended (issue #2287):
-- memory.peak in bytes, and cpu.stat's usage_usec, user_usec and system_usec. NULL when the node could not read
-- the value (no scope of its own, macOS, Windows, a kernel before 5.19 for memory.peak), when the node is older
-- than this, and for every Dispatch before this column.

-- +goose Up
ALTER TABLE dispatches ADD COLUMN memory_peak_bytes INTEGER;
ALTER TABLE dispatches ADD COLUMN cpu_usec INTEGER;
ALTER TABLE dispatches ADD COLUMN cpu_user_usec INTEGER;
ALTER TABLE dispatches ADD COLUMN cpu_system_usec INTEGER;

-- +goose Down
ALTER TABLE dispatches DROP COLUMN cpu_system_usec;
ALTER TABLE dispatches DROP COLUMN cpu_user_usec;
ALTER TABLE dispatches DROP COLUMN cpu_usec;
ALTER TABLE dispatches DROP COLUMN memory_peak_bytes;
