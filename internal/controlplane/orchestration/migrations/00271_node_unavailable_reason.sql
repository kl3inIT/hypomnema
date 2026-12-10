-- Why a node is marked unavailable (issue #2261): 'expired' when it let its Dispatches expire in a row, 'start_failed'
-- when the starts of three Tasks in a row failed on it and those Tasks then started on another node. NULL while it is
-- not marked. A node marked before this migration was marked for expiries, the only mark there was.

-- +goose Up
ALTER TABLE nodes ADD COLUMN unavailable_reason TEXT CHECK (unavailable_reason IN ('expired', 'start_failed'));
UPDATE nodes SET unavailable_reason = 'expired' WHERE unavailable_at IS NOT NULL;

-- +goose Down
ALTER TABLE nodes DROP COLUMN unavailable_reason;
