-- Offer Claude Opus 5.6 and Sonnet 5.6 under the built-in Claude subscription (issue #2890), so that a Bot's default
-- model is one the gateway serves, as 00308 added a model to Google AI Ultra. Where the owner added them already,
-- nothing changes; a provider whose YAML the owner edited keeps it.

-- +goose Up
INSERT OR IGNORE INTO models (provider, name)
SELECT p.name, m.name
FROM providers p
JOIN (SELECT 'claude-opus-5-6' AS name UNION ALL SELECT 'claude-sonnet-5-6') AS m
WHERE p.name = 'claude-subscription' AND p.kind = 'claude_subscription';

UPDATE providers
SET source = 'name: claude-subscription
kind: claude_subscription
models: [claude-opus-5-6, claude-sonnet-5-6, claude-opus-5-5, claude-sonnet-5-5, claude-haiku-5-5]
'
WHERE name = 'claude-subscription'
  AND kind = 'claude_subscription'
  AND source = 'name: claude-subscription
kind: claude_subscription
models: [claude-opus-5-5, claude-sonnet-5-5, claude-haiku-5-5]
';

-- +goose Down
-- Only where the YAML is this migration's: elsewhere the owner may have added the models.
DELETE FROM models
WHERE provider = 'claude-subscription'
  AND name IN ('claude-opus-5-6', 'claude-sonnet-5-6')
  AND EXISTS (
      SELECT 1 FROM providers
      WHERE name = 'claude-subscription' AND kind = 'claude_subscription'
        AND source = 'name: claude-subscription
kind: claude_subscription
models: [claude-opus-5-6, claude-sonnet-5-6, claude-opus-5-5, claude-sonnet-5-5, claude-haiku-5-5]
'
  );

UPDATE providers
SET source = 'name: claude-subscription
kind: claude_subscription
models: [claude-opus-5-5, claude-sonnet-5-5, claude-haiku-5-5]
'
WHERE name = 'claude-subscription'
  AND kind = 'claude_subscription'
  AND source = 'name: claude-subscription
kind: claude_subscription
models: [claude-opus-5-6, claude-sonnet-5-6, claude-opus-5-5, claude-sonnet-5-5, claude-haiku-5-5]
';
