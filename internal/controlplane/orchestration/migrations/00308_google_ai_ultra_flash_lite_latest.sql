-- Add gemini-flash-lite-latest to the built-in Google AI Ultra subscription
-- provider (issue #2850, ported from 9router-go 3954d169 registry_models.go).

-- +goose Up
INSERT OR IGNORE INTO models (provider, name)
SELECT 'google-ai-ultra-subscription', 'gemini-flash-lite-latest'
WHERE EXISTS (
    SELECT 1 FROM providers
    WHERE name = 'google-ai-ultra-subscription' AND kind = 'google_ai_ultra_subscription'
);

UPDATE providers
SET source = 'name: google-ai-ultra-subscription
kind: google_ai_ultra_subscription
models: [gemini-4-hydrogen, gemini-4-neon, gemini-4-carbon, gemini-3.5-flash-lite, gemini-flash-lite-latest]
'
WHERE name = 'google-ai-ultra-subscription'
  AND kind = 'google_ai_ultra_subscription'
  AND source = 'name: google-ai-ultra-subscription
kind: google_ai_ultra_subscription
models: [gemini-4-hydrogen, gemini-4-neon, gemini-4-carbon, gemini-3.5-flash-lite]
';

-- +goose Down
DELETE FROM models
WHERE provider = 'google-ai-ultra-subscription'
  AND name = 'gemini-flash-lite-latest'
  AND EXISTS (
      SELECT 1 FROM providers
      WHERE name = 'google-ai-ultra-subscription' AND kind = 'google_ai_ultra_subscription'
  );

UPDATE providers
SET source = 'name: google-ai-ultra-subscription
kind: google_ai_ultra_subscription
models: [gemini-4-hydrogen, gemini-4-neon, gemini-4-carbon, gemini-3.5-flash-lite]
'
WHERE name = 'google-ai-ultra-subscription'
  AND kind = 'google_ai_ultra_subscription'
  AND source = 'name: google-ai-ultra-subscription
kind: google_ai_ultra_subscription
models: [gemini-4-hydrogen, gemini-4-neon, gemini-4-carbon, gemini-3.5-flash-lite, gemini-flash-lite-latest]
';
