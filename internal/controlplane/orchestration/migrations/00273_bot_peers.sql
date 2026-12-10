-- The Bots a Bot may ask (issue #2250): Bot ids separated by commas. The empty list, the default, is no Bot; NULL is
-- every other Bot, as the lists of Connections and workers read NULL. Only the owner sets it.
-- +goose Up
ALTER TABLE bots ADD COLUMN peers TEXT DEFAULT '';

-- +goose Down
ALTER TABLE bots DROP COLUMN peers;
