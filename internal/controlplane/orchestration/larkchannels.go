package orchestration

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/channelstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// Channels (issues #136, #169 and #404) are kept by the domain store
// channelstore, reached through Channels(). What stays here is what also
// starts a chat, a write of the chats' domain.

// ChannelChatFor returns the chat that a person's direct chat with a
// Channel's account is, starting one with the Channel's Bot the first time.
func (s *Service) ChannelChatFor(ctx context.Context, channel, externalChatID, personID, title string,
) (channelstore.ChannelChat, error) {
	return s.channelChatFor(ctx, channel, externalChatID, personID, title, false)
}

// ChannelGroupChatFor returns the chat that a group is, the whole group's
// one, starting one with the Channel's Bot the first time.
func (s *Service) ChannelGroupChatFor(ctx context.Context, channel, externalChatID, title string,
) (channelstore.ChannelChat, error) {
	return s.channelChatFor(ctx, channel, externalChatID, "", title, true)
}

func (s *Service) channelChatFor(ctx context.Context, channel, externalChatID, personID, title string, group bool,
) (channelstore.ChannelChat, error) {
	ch, err := s.channels.Channel(ctx, channel)
	if err != nil {
		return channelstore.ChannelChat{}, err
	}

	bot := ch.Bot
	if bot == "" {
		bot = DefaultBotID
	}

	known, err := s.channels.ChannelChat(ctx, channel, externalChatID)
	if err == nil {
		if known.Bot == bot {
			return known, nil
		}

		// The Channel's Bot changed (issue #2423): start a new chat with the current Bot and replace the mapping,
		// leaving the old chat as history of the old Bot (OpenClaw puts the agent in the session key).
		return s.rebindChannelChat(ctx, channel, externalChatID, title)
	}

	if !errors.Is(err, ErrNotFound) {
		return channelstore.ChannelChat{}, err
	}

	chat, err := s.CreateChat(ctx, ch.Bot, title)
	if err != nil {
		return channelstore.ChannelChat{}, err
	}

	c := channelstore.ChannelChat{
		Channel: channel, ExternalChatID: externalChatID, PersonID: personID, ChatID: chat.ID, Bot: chat.Bot,
		Group: group,
	}

	if err := s.write(ctx, func(q *store.Queries, now int64) error {
		return channelstore.RecordChannelChatTx(ctx, q, c, now)
	}); err != nil {
		return channelstore.ChannelChat{}, fmt.Errorf("recording Lark chat %s: %w", externalChatID, err)
	}

	return c, nil
}

func (s *Service) rebindChannelChat(ctx context.Context, channel, externalChatID, title string,
) (channelstore.ChannelChat, error) {
	title, err := channelChatTitle(title)
	if err != nil {
		return channelstore.ChannelChat{}, err
	}

	var out channelstore.ChannelChat

	if err := s.write(ctx, func(q *store.Queries, now int64) error {
		ch, err := q.GetChannel(ctx, channel)
		if err != nil {
			return err
		}

		bot := ch.BotID
		if bot == "" {
			bot = DefaultBotID
		}

		row, err := q.GetChannelChat(ctx, store.GetChannelChatParams{
			Channel: channel, ExternalChatID: externalChatID,
		})
		if err != nil {
			return err
		}

		existing, err := q.GetChat(ctx, row.ChatID)
		if err != nil {
			return err
		}

		group := existing.ChannelGroup != 0
		if existing.BotID == bot {
			out = channelstore.ChannelChat{
				Channel: row.Channel, ExternalChatID: row.ExternalChatID, PersonID: row.PersonID,
				ChatID: row.ChatID, Bot: existing.BotID, SentSeq: row.SentSeq, Group: group,
			}

			return nil
		}

		chatID, _, err := s.createChatTx(ctx, q, now, "", bot, title, ChatModel{}, notMain)
		if err != nil {
			return err
		}

		if err := channelstore.ResetChannelChatTx(ctx, q, channel, externalChatID, chatID, group); err != nil {
			return err
		}

		out = channelstore.ChannelChat{
			Channel: channel, ExternalChatID: externalChatID, PersonID: row.PersonID,
			ChatID: chatID, Bot: bot, Group: group,
		}

		return nil
	}); err != nil {
		return channelstore.ChannelChat{}, fmt.Errorf("rebinding channel chat %s: %w", externalChatID, err)
	}

	return out, nil
}

func channelChatTitle(title string) (string, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		title = untitled
	}

	if len(title) > 200 {
		return "", fmt.Errorf("%w: a chat title is at most 200 characters", ErrInvalid)
	}

	return title, nil
}

// ResetChannelChat gives a chat at a Channel a new chat with its Channel's
// Bot: the person's /new, or a group's conversation that was idle too long.
// The chat it had stays, on the web. ErrNotFound when the chat at the
// Channel has none yet. from, when set, is the Channel's pending message that
// asked for it, /new, which is marked done in the write that starts the chat
// over (issue #1171), so it starts it over once; ErrChannelMessageDone when
// it is not pending.
func (s *Service) ResetChannelChat(ctx context.Context, channel, externalChatID, title string,
	from *ChannelMessageRef,
) (channelstore.ChannelChat, error) {
	old, err := s.channels.ChannelChat(ctx, channel, externalChatID)
	if err != nil {
		return channelstore.ChannelChat{}, err
	}

	ch, err := s.channels.Channel(ctx, channel)
	if err != nil {
		return channelstore.ChannelChat{}, err
	}

	bot := ch.Bot
	if bot == "" {
		bot = DefaultBotID
	}

	title, err = channelChatTitle(title)
	if err != nil {
		return channelstore.ChannelChat{}, err
	}

	var chatID string

	if err := s.write(ctx, func(q *store.Queries, now int64) error {
		if err := finishFrom(ctx, q, from); err != nil {
			return err
		}

		var err error
		if chatID, _, err = s.createChatTx(ctx, q, now, "", bot, title, ChatModel{}, notMain); err != nil {
			return err
		}

		return channelstore.ResetChannelChatTx(ctx, q, channel, externalChatID, chatID, old.Group)
	}); err != nil {
		return channelstore.ChannelChat{}, fmt.Errorf("starting Lark chat %s over: %w", externalChatID, err)
	}

	return channelstore.ChannelChat{
		Channel: channel, ExternalChatID: externalChatID, PersonID: old.PersonID, ChatID: chatID, Bot: bot,
		Group: old.Group,
	}, nil
}
