-- name: UpsertSubscriptionPin :exec
INSERT INTO subscription_pins (runtime, kind, pin_key, account_id, used_at)
VALUES (sqlc.arg(runtime), sqlc.arg(kind), sqlc.arg(pin_key), sqlc.arg(account_id), sqlc.arg(used_at))
ON CONFLICT (runtime, kind, pin_key) DO UPDATE
SET account_id = excluded.account_id, used_at = excluded.used_at
WHERE excluded.used_at >= subscription_pins.used_at;

-- name: ListSubscriptionPins :many
SELECT runtime, kind, pin_key, account_id, used_at
FROM subscription_pins;

-- name: DeleteSubscriptionPinsBefore :exec
DELETE FROM subscription_pins
WHERE kind = sqlc.arg(kind) AND used_at < sqlc.arg(before);
