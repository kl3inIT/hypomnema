package clientcli

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/channels"
	zalochannel "github.com/kl3inIT/hypomnema/internal/controlplane/channels/zalo"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/channelstore"
)

// zaloChannelSettings stands in for the Zalo Channels' settings: one Channel, set up by its token, whose bot was
// named in one group. Its ids and token are made up.
type zaloChannelSettings struct {
	mu     sync.Mutex
	st     *channels.Status
	token  string
	people []channelstore.ChannelPerson
}

func (s *zaloChannelSettings) List(context.Context) ([]channels.Status, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.st == nil {
		return nil, nil
	}

	return []channels.Status{*s.st}, nil
}

func (s *zaloChannelSettings) Status(_ context.Context, channel string) (channels.Status, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.st == nil || s.st.Channel.Name != channel {
		return channels.Status{}, orchestration.ErrNotFound
	}

	st := *s.st
	st.People = s.people

	return st, nil
}

func (s *zaloChannelSettings) Set(ctx context.Context, channel string, set zalochannel.Settings,
) (channels.Status, error) {
	s.mu.Lock()

	if s.st == nil {
		if set.Token == "" {
			s.mu.Unlock()

			return channels.Status{}, orchestration.ErrInvalid
		}

		s.st = &channels.Status{
			Channel: channelstore.Channel{
				Name: channel, Kind: channelstore.KindZalo, Bot: orchestration.DefaultBotID, AppID: "1234567890",
				Mode: channelstore.ChannelOwner,
			},
			Groups: []channelstore.ChannelGroup{{ChatID: "zgr-0000000000000001"}},
		}
	}

	if set.Token != "" {
		s.token = set.Token
	}

	if set.Owner != "" {
		s.st.Channel.OwnerID = set.Owner
	}

	if set.Enabled != nil {
		s.st.Channel.Enabled, s.st.State.Connected = *set.Enabled, *set.Enabled
	}

	s.mu.Unlock()

	return s.Status(ctx, channel)
}

func (s *zaloChannelSettings) Remove(context.Context, string) error { return nil }

func (s *zaloChannelSettings) AddPerson(_ context.Context, _, who string) (channelstore.ChannelPerson, error) {
	p := channelstore.ChannelPerson{PersonID: who}

	s.mu.Lock()
	s.people = append(s.people, p)
	s.mu.Unlock()

	return p, nil
}

func (s *zaloChannelSettings) RemovePerson(context.Context, string, string) error { return nil }

func (s *zaloChannelSettings) SetGroup(_ context.Context, _, chatID string, enabled bool,
) (channelstore.ChannelGroup, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	g := &s.st.Groups[0]
	if g.ChatID != chatID {
		return channelstore.ChannelGroup{}, orchestration.ErrNotFound
	}

	g.Enabled = enabled

	return *g, nil
}

func (s *zaloChannelSettings) Webhook() bool { return true }

// Scenario (issue #2267): the owner sets a Zalo Channel up from the terminal with the bot's token on standard input,
// never as an argument; the Channel answers nobody until he names his own Zalo user id, which the printout tells
// him how to find. He switches it on, switches a group on and lets someone in by their user id. A coordinator cannot
// set a Channel up.
func TestSettingAZaloChannelUpFromTheCLI(t *testing.T) {
	t.Parallel()

	settings := &zaloChannelSettings{}
	w := newWorldWith(t, nil, func(s *clientapi.Server) { s.WithZaloChannels(settings) })
	w.login(t, bearertoken.Owner)

	_, err := w.cmd(t, "channels", "zalo", "set", "zl", "--token", "1234567890:abc")
	require.Error(t, err, "the token is never an argument")

	out, err := w.cmdIn(t, "1234567890:zalo-token-never-printed\n", "channels", "zalo", "set", "zl",
		"--token-file", "-")
	require.NoError(t, err)
	assert.Equal(t, "zl\tbot coordinator\tzalo bot 1234567890\toff\tmode owner\tweb link off\t"+
		"no owner yet: write to the bot, which tells you your Zalo user id\n"+
		"group zgr-0000000000000001\toff\n", out)
	assert.Equal(t, "1234567890:zalo-token-never-printed", settings.token, "the token is read whole, trimmed")
	assert.NotContains(t, out, "never-printed")

	out, err = w.cmd(t, "channels", "zalo", "set", "zl", "--owner", "u0wner0000000001", "--on")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(out, "zl\tbot coordinator\tzalo bot 1234567890\ton, connected by webhook\t"+
		"mode owner\tweb link off\towner u0wner0000000001\n"), out)

	_, err = w.cmd(t, "channels", "zalo", "group", "zl", "zgr-0000000000000001")
	require.ErrorContains(t, err, "--on or --off")

	out, err = w.cmd(t, "channels", "zalo", "group", "zl", "zgr-0000000000000001", "--on")
	require.NoError(t, err)
	assert.Equal(t, "group zgr-0000000000000001\ton, answers a mention\n", out)

	out, err = w.cmd(t, "channels", "zalo", "allow", "zl", "u1inh00000000002")
	require.NoError(t, err)
	assert.Equal(t, "u1inh00000000002 may talk through Zalo channel zl\n", out)

	out, err = w.cmd(t, "channels", "zalo", "list")
	require.NoError(t, err)
	assert.Equal(t, "zl\tbot coordinator\tzalo bot 1234567890\ton, connected by webhook\tmode owner\t"+
		"web link off\n", out)

	w.login(t, bearertoken.Coordinator)

	_, err = w.cmdIn(t, "x:y", "channels", "zalo", "set", "other", "--token-file", "-")
	require.Error(t, err, "only the owner sets a Channel up")
}
