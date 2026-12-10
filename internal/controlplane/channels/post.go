package channels

import (
	"context"
	"fmt"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// Post sends what a Routine delivers into a chat at the service through a Channel of the Routine's Bot (issue
// #2267), as a Routine delivers through the owner's own account (issue #1890): the text, cut at the service's
// longest message, then the file, when one is given. The Channel must be of the kind the destination names, talk to
// the Routine's Bot, be on and be connected.
func (c *Channels) Post(ctx context.Context, kind Kind, bot, channel, chatID, text string, file *Attachment) error {
	ch, err := c.store.Channel(ctx, channel)
	if err != nil {
		return err
	}

	switch {
	case ch.Kind != kind:
		return fmt.Errorf("%w: no %s channel is named %q", orchestration.ErrNotFound, kind, channel)
	case ch.Bot != bot:
		return fmt.Errorf("%w: channel %s talks to bot %s, not to the routine's bot %s", orchestration.ErrInvalid,
			channel, ch.Bot, bot)
	case !ch.Enabled:
		return fmt.Errorf("%w: channel %s is off", orchestration.ErrUnavailable, channel)
	}

	c.mu.Lock()
	cn := c.conns[channel]
	c.mu.Unlock()

	if cn == nil {
		return fmt.Errorf("%w: channel %s is not connected", orchestration.ErrUnavailable, channel)
	}

	if strings.TrimSpace(text) != "" {
		for _, part := range split(text, cn.caps.MaxText) {
			sendCtx, cancel := context.WithTimeout(ctx, sendTimeout)
			err := cn.conn.Notice(sendCtx, chatID, part)

			cancel()

			if err != nil {
				return err
			}
		}
	}

	if file == nil {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, mediaTimeout)
	defer cancel()

	return cn.conn.SendFile(ctx, chatID, *file)
}
