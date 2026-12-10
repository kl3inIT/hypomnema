-- What a node measured of its own workers, and its last heartbeats' measurements, for placing by measured load (issue
-- #2287 part 5):
-- - workers_cpu_percent and workers_memory_bytes are its workers' slice's use at its last heartbeat (cpu.stat's
--   usage_usec over the time since the heartbeat before, as a share of all CPUs; memory.stat's inactive_anon +
--   active_anon + unevictable, leaving out page cache). NULL for a node that does not run its workers in the slice
--   (macOS, Windows, no systemd) or older than this.
-- - recent_stats is a JSON array of the heartbeats' measurements of the last StatsWindow, oldest first, which placement
--   averages. NULL until the node's next heartbeat.

-- +goose Up
ALTER TABLE nodes ADD COLUMN workers_cpu_percent REAL;
ALTER TABLE nodes ADD COLUMN workers_memory_bytes INTEGER;
ALTER TABLE nodes ADD COLUMN recent_stats TEXT;

-- +goose Down
ALTER TABLE nodes DROP COLUMN recent_stats;
ALTER TABLE nodes DROP COLUMN workers_memory_bytes;
ALTER TABLE nodes DROP COLUMN workers_cpu_percent;
