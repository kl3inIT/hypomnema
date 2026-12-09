-- A video request's hash (issue #2474, row 4): a chat that asks again for what one of its open jobs asks for gets
-- that job, as OpenClaw's duplicate guard answers the task of the same request key in the same session
-- (src/agents/tools/video-generate-tool.ts). Empty for a row made before it, which no repeat matches. A chat has at
-- most one open job of a request.

-- +goose Up
ALTER TABLE video_generations ADD COLUMN request_hash TEXT NOT NULL DEFAULT '';

CREATE UNIQUE INDEX video_generations_open_request ON video_generations (chat_id, request_hash)
    WHERE state IN ('queued', 'running') AND chat_id <> '' AND request_hash <> '';

-- +goose Down
DROP INDEX video_generations_open_request;
ALTER TABLE video_generations DROP COLUMN request_hash;
