package zalo

import (
	"context"
	"fmt"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/channels"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/channelstore"
)

// The owner's side of the Zalo Channels: what every kind has (channels.Service), and how a bot and a person are
// named. A Channel is set up with its bot's token, which getMe checks and names the bot by, as MemoryOS verifies a
// Zalo bot (MEM-263, "verify calls getMe") and the Lark Channels check an app; the token goes into the vault.

// vaultPrefix starts the name of the vault secret that holds a Channel's token: each Channel has its own.
const vaultPrefix = "zalo-channel-"

// maxToken bounds what the owner pastes.
const maxToken = 1024

// Settings are what the owner sets of a Zalo Channel. A field left empty, or nil, keeps what the Channel had.
type Settings struct {
	// Token is the bot's token from Zalo Bot Creator, <bot id>:<secret>; needed for a new Channel.
	Token string
	// Owner is the owner's Zalo user id, which the bot tells him when he first writes to it.
	Owner string
	// Bot is the Bot the Channel talks to; the main Bot for a new Channel that names none.
	Bot     string
	Mode    channelstore.ChannelMode
	Enabled *bool
	WebLink *bool
}

// Service is the owner's side of the Zalo Channels.
type Service struct {
	*channels.Service

	webhook bool
}

// NewService returns the settings of the Zalo Channels over the settings every kind shares: a Channel of another
// kind is not found through it. kind is the Channel of kind zalo, whose address says how updates come.
func NewService(shared *channels.Service, kind *ZaloChannel) *Service {
	return &Service{Service: shared.Of(channelstore.KindZalo), webhook: kind.cfg.PublicURL != ""}
}

// Webhook says updates come by a webhook at the control plane's public address, not by polling.
func (s *Service) Webhook() bool { return s.webhook }

// person is a Zalo user id as the owner typed it.
func person(who string) (string, error) {
	who = strings.TrimSpace(who)
	if !channelstore.ValidZaloID(who) {
		return "", fmt.Errorf("%w: name a person by their Zalo user id, which the bot tells them when they write "+
			"to it", orchestration.ErrInvalid)
	}

	return who, nil
}

// Set sets a Channel up or changes it. The first time it needs the bot's token, and the Channel is on unless Enabled
// says otherwise; after that each field is kept unless given. A token is checked with Zalo's getMe, which names the bot; a bot that is another Channel's and a Bot
// that does not exist are refused before the token is kept.
func (s *Service) Set(ctx context.Context, name string, set Settings) (channels.Status, error) {
	ch, fresh, err := s.Load(ctx, name)
	if err != nil {
		return channels.Status{}, err
	}

	set.Token, set.Bot, set.Owner = strings.TrimSpace(set.Token), strings.TrimSpace(set.Bot), strings.TrimSpace(set.Owner)

	switch {
	case !channelstore.ValidChannelName(name):
		return channels.Status{}, fmt.Errorf("%w: a channel's name is lowercase letters, digits and dashes, "+
			"starting with a letter, at most %d characters", orchestration.ErrInvalid, channelstore.MaxChannelName)
	case len(set.Token) > maxToken || strings.ContainsAny(set.Token, " \t\r\n"):
		return channels.Status{}, fmt.Errorf("%w: the bot's token is one line without spaces", orchestration.ErrInvalid)
	case fresh && set.Token == "":
		return channels.Status{}, fmt.Errorf("%w: a new Zalo channel needs its bot's token, from Zalo Bot Creator",
			orchestration.ErrInvalid)
	case set.Mode != "" && !channelstore.ValidChannelMode(set.Mode):
		return channels.Status{}, fmt.Errorf("%w: the mode is owner, allowlist or everyone", orchestration.ErrInvalid)
	}

	if set.Owner != "" {
		if set.Owner, err = person(set.Owner); err != nil {
			return channels.Status{}, err
		}
	}

	if fresh {
		ch = channelstore.Channel{
			Name: name, Kind: channelstore.KindZalo, Bot: orchestration.DefaultBotID, Mode: channelstore.ChannelOwner,
			Secret: vaultPrefix + name,
		}

		// A new Channel is on unless the owner says otherwise, as an OpenClaw Zalo account is (accounts.ts, enabled
		// !== false): with no owner named it answers nobody and tells whoever writes to it their Zalo user id, which
		// is how the owner learns his own.
		if set.Enabled == nil {
			on := true
			set.Enabled = &on
		}
	}

	if set.Bot != "" {
		ch.Bot = set.Bot
	}

	if set.Owner != "" {
		ch.OwnerID = set.Owner
	}

	if err := s.Refused(ctx, ch, ""); err != nil {
		return channels.Status{}, err
	}

	if set.Token != "" {
		if ch.AppID, err = s.botOf(ctx, ch, set.Token); err != nil {
			return channels.Status{}, err
		}

		if err := s.Refused(ctx, ch, ch.AppID); err != nil {
			return channels.Status{}, err
		}
	}

	return s.Save(ctx, ch, fresh, channels.Settings{Mode: set.Mode, Enabled: set.Enabled, WebLink: set.WebLink},
		set.Token)
}

// botOf is the id of the bot a token is of, as Zalo's getMe answers it. What Zalo says never holds the token.
func (s *Service) botOf(ctx context.Context, ch channelstore.Channel, token string) (string, error) {
	conn, err := s.Connect(ctx, ch, token)
	if err != nil {
		return "", err
	}

	id, err := conn.Self(ctx)
	if err != nil {
		return "", fmt.Errorf("%w: Zalo did not take the bot's token: %w", orchestration.ErrInvalid, err)
	}

	if !channelstore.ValidZaloID(id) {
		return "", fmt.Errorf("%w: Zalo named the bot %q, which is not an id", orchestration.ErrInvalid, id)
	}

	return id, nil
}

// Remove forgets a Channel and its token, and takes its webhook off at Zalo, so that Zalo stops posting its
// updates; a webhook that cannot be taken off is left, its updates refused.
func (s *Service) Remove(ctx context.Context, name string) error {
	st, err := s.Status(ctx, name)
	if err != nil {
		return err
	}

	token, tokenErr := s.Secret(ctx, st.Channel)

	if err := s.Service.Remove(ctx, name); err != nil {
		return err
	}

	// A connected Channel's webhook was taken off by Close (via Forget); otherwise take it off here in case a webhook
	// was set in an earlier run.
	if !st.State.Connected && tokenErr == nil {
		if opened, err := s.Connect(ctx, st.Channel, token); err == nil {
			if c, ok := opened.(*conn); ok {
				_ = c.api.deleteWebhook(ctx)
			}
		}
	}

	return nil
}

// AddPerson adds someone who may talk through a Channel when its mode is the allowlist, by their Zalo user id.
func (s *Service) AddPerson(ctx context.Context, channel, who string) (channelstore.ChannelPerson, error) {
	id, err := person(who)
	if err != nil {
		return channelstore.ChannelPerson{}, err
	}

	_, conn, err := s.Open(ctx, channel)
	if err != nil {
		return channelstore.ChannelPerson{}, err
	}

	return s.Service.AddPerson(ctx, channel, conn, id, "")
}

// RemovePerson takes someone off a Channel's list, by their Zalo user id.
func (s *Service) RemovePerson(ctx context.Context, channel, who string) error {
	id, err := person(who)
	if err != nil {
		return err
	}

	return s.Service.RemovePerson(ctx, channel, id)
}
