-- Tokens a second over the full duration (issue #2594).
--
-- gateway_usage.first_answer_ms is the time to first answer token: from the gateway receiving the request to the
-- first answer delta (content or a tool call) it streamed, recorded only when reasoning deltas came before it
-- (Artificial Analysis methodology v3.0, "Time to First Answer Token"); NULL otherwise and for every row before it.
--
-- gateway_usage_daily.throughput_ms and throughput_tokens are the full duration and the output tokens of a day's
-- answered streams that count toward tokens a second, which is their ratio (Bifrost logstore/rdb.go
-- GetThroughputHistogram). They replace generation_ms and generation_tokens, the time after the first chunk, whose
-- ratio was the old figure: those days keep no tokens a second.

-- +goose Up
ALTER TABLE gateway_usage ADD COLUMN first_answer_ms INTEGER;

ALTER TABLE gateway_usage_daily ADD COLUMN throughput_ms INTEGER NOT NULL DEFAULT 0;
ALTER TABLE gateway_usage_daily ADD COLUMN throughput_tokens INTEGER NOT NULL DEFAULT 0;
ALTER TABLE gateway_usage_daily DROP COLUMN generation_ms;
ALTER TABLE gateway_usage_daily DROP COLUMN generation_tokens;

-- +goose Down
ALTER TABLE gateway_usage_daily ADD COLUMN generation_ms INTEGER NOT NULL DEFAULT 0;
ALTER TABLE gateway_usage_daily ADD COLUMN generation_tokens INTEGER NOT NULL DEFAULT 0;
ALTER TABLE gateway_usage_daily DROP COLUMN throughput_tokens;
ALTER TABLE gateway_usage_daily DROP COLUMN throughput_ms;

ALTER TABLE gateway_usage DROP COLUMN first_answer_ms;
