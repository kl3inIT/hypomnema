-- name: SetChatConsult :exec
-- The chat is a work chat that answers another Bot's question (issue #2250): set when it is made, never cleared.
UPDATE chats SET consult = 1 WHERE id = @id;

-- name: InsertBotAskLine :one
-- A line of the control plane about a Bot's question or its answer (issue #2250): a wake-up for the chat's pi
-- (to_coordinator = 1) that is nobody's own words, wake_by 'bot' so the turn it starts is not the owner's. text is what
-- pi reads; display_text is what the owner reads.
INSERT INTO chat_messages (chat_id, role, kind, text, display_text, to_coordinator, wake_by, created_at)
VALUES (@chat_id, 'system', 'wake', @text, @display_text, 1, 'bot', @now)
RETURNING seq;

-- name: InsertBotAsk :exec
INSERT INTO bot_asks (id, from_bot, from_chat, to_bot, work_chat, question, asked_seq, chain_seq, created_at)
VALUES (@id, @from_bot, @from_chat, @to_bot, @work_chat, @question, @asked_seq, @chain_seq, @now);

-- name: GetBotAsk :one
SELECT * FROM bot_asks WHERE id = @id;

-- name: GetPendingBotAskOfPair :one
SELECT * FROM bot_asks WHERE from_chat = @from_chat AND to_bot = @to_bot AND state = 'pending';

-- name: GetPendingBotAskOfWorkChat :one
SELECT * FROM bot_asks WHERE work_chat = @work_chat AND state = 'pending';

-- name: WorkChatOfPair :one
-- The work chat of an asking chat and an asked Bot: one for the pair, kept for each later ask (issue #2250).
SELECT work_chat FROM bot_asks WHERE from_chat = @from_chat AND to_bot = @to_bot AND work_chat <> ''
ORDER BY created_at DESC, id DESC LIMIT 1;

-- name: ListPendingBotAsks :many
SELECT * FROM bot_asks WHERE state = 'pending' ORDER BY created_at, id;

-- name: CountPendingBotAsksOfChat :one
SELECT count(*) FROM bot_asks WHERE from_chat = @from_chat AND state = 'pending';

-- name: CountBotAsksOfChain :one
SELECT count(*) FROM bot_asks WHERE from_chat = @from_chat AND chain_seq = @chain_seq;

-- name: LatestChainInput :one
-- The seq of the latest input of a chat's pi that is not an answer to one of its asks (issue #2250): a message of the
-- owner or a person, an Inbox wake-up (wake_todo), a Run's event. The asks made since it are one chain; the next such input starts
-- another. 0 when the chat has none.
SELECT CAST(coalesce(max(m.seq), 0) AS INTEGER) AS seq
FROM chat_messages m
WHERE m.chat_id = @chat_id
  AND (m.role = 'owner' OR m.event_seq IS NOT NULL OR m.wake_todo IS NOT NULL)
  AND m.kind <> 'continued'
  AND m.seq NOT IN (SELECT a.answer_seq FROM bot_asks a WHERE a.from_chat = @chat_id AND a.answer_seq IS NOT NULL);

-- name: SettleBotAsk :execrows
-- The ask ends once: only a pending ask changes (a guarded transition).
UPDATE bot_asks SET state = @state, answer = @answer, settled_at = @now
WHERE id = @id AND state = 'pending';

-- name: SetBotAskAnswerSeq :exec
UPDATE bot_asks SET answer_seq = @answer_seq WHERE id = @id;

-- name: ChatTurnState :one
-- What the follower reads of a work chat: whether a turn is open and when the last one settled.
SELECT CAST(turn_started_at IS NOT NULL AS INTEGER) AS open, last_turn_at FROM chats WHERE id = @id;

-- name: MessageDeliveredAt :one
SELECT delivered_at FROM chat_messages WHERE chat_id = @chat_id AND seq = @seq;

-- name: ListLinesAfter :many
-- The lines of a chat after a seq, oldest first (the follower reads an answer from them).
SELECT seq, role, kind, text, created_at FROM chat_messages WHERE chat_id = @chat_id AND seq > @after ORDER BY seq LIMIT @lim;

-- name: LatestBotAskOfWorkChat :one
-- The latest ask a work chat answered, settled or not (issue #2250): who asked, for the text of a cut.
SELECT * FROM bot_asks WHERE work_chat = @work_chat ORDER BY created_at DESC, id DESC LIMIT 1;

-- name: IsConsultChat :one
SELECT consult FROM chats WHERE id = @id;

-- name: InsertBotAskRow :one
-- The row of an ask in the asking chat (issue #2250, part 3), and its notice in the asked Bot's main chat (issue #2454):
-- a line pi is never given (to_coordinator = 0) that the web shows as the ask, with its state as it is now
-- (ListChatMessages joins bot_asks on row_seq and notice_seq).
INSERT INTO chat_messages (chat_id, role, kind, text, display_text, to_coordinator, created_at)
VALUES (@chat_id, 'system', 'wake', @text, @display_text, 0, @now)
RETURNING seq;

-- name: SetBotAskRowSeq :exec
UPDATE bot_asks SET row_seq = @row_seq WHERE id = @id;

-- name: SetBotAskNoticeSeq :exec
UPDATE bot_asks SET notice_seq = @notice_seq WHERE id = @id;

-- name: DetachBotAsksOfWorkChat :exec
-- A deleted work chat leaves its asks, with no chat (issue #2250): the asking chat's row keeps its state.
UPDATE bot_asks SET work_chat = '' WHERE work_chat = @work_chat;

-- name: ListChatBotAskLines :many
-- The lines of a chat that show an ask, each with the ask as it stands now (issue #2250): the rows of the asks made from
-- the chat, the question lines of the asks it answers and the notices of the asks to its Bot. The stream sends them again when an ask changes. Each half
-- starts from bot_asks by its own index, so a long chat is not read.
SELECT sqlc.embed(chat_messages),
       bot_asks.id         AS ask_id,
       bot_asks.from_bot   AS ask_from_bot,
       bot_asks.from_chat  AS ask_from_chat,
       bot_asks.to_bot     AS ask_to_bot,
       bot_asks.work_chat  AS ask_work_chat,
       bot_asks.state      AS ask_state,
       bot_asks.question   AS ask_question,
       bot_asks.answer     AS ask_answer,
       bot_asks.settled_at AS ask_settled_at
FROM bot_asks
JOIN chat_messages ON chat_messages.chat_id = bot_asks.from_chat AND chat_messages.seq = bot_asks.row_seq
WHERE bot_asks.from_chat = @chat_id
UNION ALL
SELECT sqlc.embed(chat_messages),
       bot_asks.id         AS ask_id,
       bot_asks.from_bot   AS ask_from_bot,
       bot_asks.from_chat  AS ask_from_chat,
       bot_asks.to_bot     AS ask_to_bot,
       bot_asks.work_chat  AS ask_work_chat,
       bot_asks.state      AS ask_state,
       bot_asks.question   AS ask_question,
       bot_asks.answer     AS ask_answer,
       bot_asks.settled_at AS ask_settled_at
FROM bot_asks
JOIN chat_messages ON chat_messages.chat_id = bot_asks.work_chat AND chat_messages.seq = bot_asks.asked_seq
WHERE bot_asks.work_chat = @chat_id
UNION ALL
SELECT sqlc.embed(chat_messages),
       bot_asks.id         AS ask_id,
       bot_asks.from_bot   AS ask_from_bot,
       bot_asks.from_chat  AS ask_from_chat,
       bot_asks.to_bot     AS ask_to_bot,
       bot_asks.work_chat  AS ask_work_chat,
       bot_asks.state      AS ask_state,
       bot_asks.question   AS ask_question,
       bot_asks.answer     AS ask_answer,
       bot_asks.settled_at AS ask_settled_at
FROM bot_asks
JOIN chat_messages ON chat_messages.chat_id = @chat_id AND chat_messages.seq = bot_asks.notice_seq
WHERE bot_asks.to_bot = (SELECT chats.bot_id FROM chats WHERE chats.id = @chat_id)
ORDER BY 1;
