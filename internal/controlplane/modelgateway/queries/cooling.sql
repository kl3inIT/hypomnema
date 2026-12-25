-- name: RecordModelCooling :exec
INSERT INTO gateway_model_cooling (route, model, observed_at, resets_at, reason)
VALUES (@route, @model, @observed_at, @resets_at, @reason)
ON CONFLICT (route, model) DO UPDATE SET
    observed_at = excluded.observed_at, resets_at = excluded.resets_at,
    reason = excluded.reason
WHERE excluded.observed_at >= gateway_model_cooling.observed_at;

-- name: EndModelCooling :execrows
-- A model answered a request begun at @started: an account serves it, so no wait found before then stands for it on
-- any route (issue #2401).
DELETE FROM gateway_model_cooling WHERE model = @model AND observed_at < @started;
