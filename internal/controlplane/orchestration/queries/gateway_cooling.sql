-- name: ListGatewayModelCooling :many
SELECT * FROM gateway_model_cooling WHERE resets_at > @now;

-- name: GetGatewayModelCooling :one
SELECT * FROM gateway_model_cooling WHERE route = @route AND model = @model;

-- name: ListGatewayModelCoolingBefore :many
-- The waits still to come that were found before a moment.
SELECT * FROM gateway_model_cooling WHERE resets_at > @now AND observed_at < @before ORDER BY route, model;

-- name: DeleteGatewayModelCoolingBefore :execrows
DELETE FROM gateway_model_cooling WHERE route = @route AND model = @model AND observed_at < @before;

-- name: ListGatewayModelTargetKinds :many
-- The targets of a model of the gateway's own table, in order, with the kind of each one's provider.
SELECT t.provider, t.upstream_model, p.kind FROM gateway_model_targets t JOIN providers p ON p.name = t.provider
WHERE t.model = @model ORDER BY t.position;

-- name: GatewayModelExists :one
SELECT count(*) FROM gateway_models WHERE name = @name;
