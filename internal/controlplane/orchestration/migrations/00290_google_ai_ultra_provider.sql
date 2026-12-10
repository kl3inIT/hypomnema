-- Google AI Ultra as a built-in subscription provider (issue #2533), as antigravity-subscription (00027) and
-- qoder (00226) are: the owner signs in on the Models page or via `hypomnema accounts login google-ai-ultra`, and
-- the gateway serves the fixed 4-model catalog as google-ai-ultra-subscription/<model> over Google's Interactions
-- API (internal/controlplane/modelgateway/google_ai_ultra_adapter.go), completely separate from Antigravity.
--
-- A provider the owner already named google-ai-ultra-subscription, of another kind, is left as it is and nothing
-- is seeded, as for qoder (00226).

-- +goose Up
INSERT INTO providers (name, kind, source, created_at, updated_at)
SELECT 'google-ai-ultra-subscription', 'google_ai_ultra_subscription',
       'name: google-ai-ultra-subscription
kind: google_ai_ultra_subscription
models: [gemini-4-hydrogen, gemini-4-neon, gemini-4-carbon, gemini-3.5-flash-lite]
', 0, 0
WHERE NOT EXISTS (
    SELECT 1 FROM providers
    WHERE kind = 'google_ai_ultra_subscription' OR name = 'google-ai-ultra-subscription'
);

INSERT OR IGNORE INTO models (provider, name)
SELECT 'google-ai-ultra-subscription', m.name
FROM (SELECT 'gemini-4-hydrogen' AS name
      UNION ALL SELECT 'gemini-4-neon'
      UNION ALL SELECT 'gemini-4-carbon'
      UNION ALL SELECT 'gemini-3.5-flash-lite') AS m
WHERE EXISTS (
    SELECT 1 FROM providers
    WHERE name = 'google-ai-ultra-subscription' AND kind = 'google_ai_ultra_subscription'
);

-- +goose Down
-- Clean up references to the seeded Google AI Ultra provider before removing it, as 00226 does for Qoder.
UPDATE tasks SET model = NULL
WHERE substr(model, 1, 29) = 'google-ai-ultra-subscription/'
  AND EXISTS (
      SELECT 1 FROM providers
      WHERE name = 'google-ai-ultra-subscription' AND kind = 'google_ai_ultra_subscription'
  );

UPDATE profile_versions SET provider = NULL, model = NULL
WHERE provider = 'google-ai-ultra-subscription'
  AND EXISTS (
      SELECT 1 FROM providers
      WHERE name = 'google-ai-ultra-subscription' AND kind = 'google_ai_ultra_subscription'
  );

UPDATE bots SET provider = NULL, model = NULL
WHERE provider = 'google-ai-ultra-subscription'
  AND EXISTS (
      SELECT 1 FROM providers
      WHERE name = 'google-ai-ultra-subscription' AND kind = 'google_ai_ultra_subscription'
  );

WITH RECURSIVE parts (id, n, part, rest) AS (
    SELECT id, 0, NULL, fallbacks || ',' FROM bots WHERE instr(fallbacks, 'google-ai-ultra-subscription/') > 0
    UNION ALL
    SELECT id, n + 1, substr(rest, 1, instr(rest, ',') - 1), substr(rest, instr(rest, ',') + 1)
    FROM parts WHERE rest <> ''
)
UPDATE bots
SET fallbacks = coalesce((
    SELECT group_concat(part, ',') FROM (
        SELECT part FROM parts
        WHERE parts.id = bots.id AND n > 0 AND part <> ''
          AND substr(part, 1, 29) <> 'google-ai-ultra-subscription/'
        ORDER BY n)), '')
WHERE instr(fallbacks, 'google-ai-ultra-subscription/') > 0
  AND EXISTS (
      SELECT 1 FROM providers
      WHERE name = 'google-ai-ultra-subscription' AND kind = 'google_ai_ultra_subscription'
  );

UPDATE chats SET provider = NULL, model = NULL
WHERE provider = 'google-ai-ultra-subscription'
  AND EXISTS (
      SELECT 1 FROM providers
      WHERE name = 'google-ai-ultra-subscription' AND kind = 'google_ai_ultra_subscription'
  );

DELETE FROM gateway_models
WHERE name IN (SELECT model FROM gateway_model_targets WHERE provider = 'google-ai-ultra-subscription')
  AND NOT EXISTS (
      SELECT 1 FROM gateway_model_targets t
      WHERE t.model = gateway_models.name AND t.provider <> 'google-ai-ultra-subscription'
  )
  AND EXISTS (
      SELECT 1 FROM providers
      WHERE name = 'google-ai-ultra-subscription' AND kind = 'google_ai_ultra_subscription'
  );

DELETE FROM gateway_model_targets
WHERE provider = 'google-ai-ultra-subscription'
  AND EXISTS (
      SELECT 1 FROM providers
      WHERE name = 'google-ai-ultra-subscription' AND kind = 'google_ai_ultra_subscription'
  );

DELETE FROM models
WHERE provider = 'google-ai-ultra-subscription'
  AND EXISTS (
      SELECT 1 FROM providers
      WHERE name = 'google-ai-ultra-subscription' AND kind = 'google_ai_ultra_subscription'
  );

DELETE FROM providers
WHERE name = 'google-ai-ultra-subscription' AND kind = 'google_ai_ultra_subscription';
