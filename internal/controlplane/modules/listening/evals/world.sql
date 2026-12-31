-- The Bot eval's control plane: the owner agreed to every signed-in source's consent card, so listen_search lists every
-- source.
INSERT INTO listening_sources (source, consented_at, updated_at)
SELECT value, 1, 1 FROM json_each('["x", "linkedin", "tiktok", "zhihu", "weibo", "douyin", "xiaohongshu"]')
WHERE true
ON CONFLICT (source) DO UPDATE SET off = 0, consented_at = 1;
