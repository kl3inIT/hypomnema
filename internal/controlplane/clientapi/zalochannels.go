package clientapi

import (
	"context"
	"fmt"

	"github.com/kl3inIT/hypomnema/internal/controlplane/channels"
	zalochannel "github.com/kl3inIT/hypomnema/internal/controlplane/channels/zalo"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/channelstore"
)

// The Zalo Channels (issue #2267): a bot of the Zalo Bot Platform each, named by its token. Only the owner reads or
// changes them, as the Lark and WhatsApp Channels; a token is never in an answer.

// ZaloChannels is what the API asks of the Zalo Channels' settings.
type ZaloChannels interface {
	List(ctx context.Context) ([]channels.Status, error)
	Status(ctx context.Context, channel string) (channels.Status, error)
	Set(ctx context.Context, channel string, set zalochannel.Settings) (channels.Status, error)
	Remove(ctx context.Context, channel string) error
	AddPerson(ctx context.Context, channel, who string) (channelstore.ChannelPerson, error)
	RemovePerson(ctx context.Context, channel, who string) error
	SetGroup(ctx context.Context, channel, chatID string, enabled bool) (channelstore.ChannelGroup, error)
	// Webhook says updates come by a webhook at the control plane's public address, not by polling.
	Webhook() bool
}

// WithZaloChannels sets the Zalo Channels' settings.
func (s *Server) WithZaloChannels(c ZaloChannels) *Server {
	s.zaloChannels = c

	return s
}

// errNoZaloChannels answers when the control plane wired no Zalo Channels.
var errNoZaloChannels = fmt.Errorf("%w: this control plane runs no Zalo channels", orchestration.ErrUnavailable)

func toZaloChannelPerson(p channelstore.ChannelPerson) openapi.ZaloChannelPerson {
	return openapi.ZaloChannelPerson{UserId: p.PersonID, Name: p.Name, CreatedAt: p.CreatedAt}
}

func toZaloChannelGroup(g channelstore.ChannelGroup) openapi.ZaloChannelGroup {
	return openapi.ZaloChannelGroup{
		ChatId: g.ChatID, Name: g.Name, Enabled: g.Enabled, AskedAt: g.AskedAt, CreatedAt: g.CreatedAt,
	}
}

func (s *Server) toZaloChannel(st channels.Status) openapi.ZaloChannel {
	out := openapi.ZaloChannel{
		Name: st.Channel.Name, Bot: st.Channel.Bot, BotId: st.Channel.AppID,
		Mode: openapi.ZaloChannelMode(st.Channel.Mode), Owner: st.Channel.OwnerID,
		Enabled: st.Channel.Enabled, WebLink: st.Channel.WebLink, Connected: st.State.Connected,
		Webhook: s.zaloChannels.Webhook(), CreatedAt: st.Channel.CreatedAt, UpdatedAt: st.Channel.UpdatedAt,
		People: make([]openapi.ZaloChannelPerson, 0, len(st.People)),
		Groups: make([]openapi.ZaloChannelGroup, 0, len(st.Groups)),
	}

	if st.State.Connected && st.State.AppID != st.Channel.AppID {
		out.ConnectedBotId = &st.State.AppID
	}

	if st.State.LastError != "" {
		out.LastError = &st.State.LastError
	}

	for _, p := range st.People {
		out.People = append(out.People, toZaloChannelPerson(p))
	}

	for _, g := range st.Groups {
		out.Groups = append(out.Groups, toZaloChannelGroup(g))
	}

	return out
}

func zaloSettings(body *openapi.ZaloChannelSettings) zalochannel.Settings {
	if body == nil {
		return zalochannel.Settings{}
	}

	set := zalochannel.Settings{
		Token: val(body.Token), Owner: val(body.Owner), Bot: val(body.Bot), Enabled: body.Enabled,
		WebLink: body.WebLink,
	}
	if body.Mode != nil {
		set.Mode = channelstore.ChannelMode(*body.Mode)
	}

	return set
}

// ListZaloChannels returns the Zalo Channels.
func (s *Server) ListZaloChannels(ctx context.Context, _ openapi.ListZaloChannelsRequestObject,
) (openapi.ListZaloChannelsResponseObject, error) {
	if s.zaloChannels == nil {
		return nil, errNoZaloChannels
	}

	all, err := s.zaloChannels.List(ctx)
	if err != nil {
		return nil, err
	}

	out := openapi.ZaloChannelList{Data: make([]openapi.ZaloChannel, 0, len(all))}
	for _, st := range all {
		out.Data = append(out.Data, s.toZaloChannel(st))
	}

	return openapi.ListZaloChannels200JSONResponse(out), nil
}

// GetZaloChannel returns one Zalo Channel.
func (s *Server) GetZaloChannel(ctx context.Context, req openapi.GetZaloChannelRequestObject,
) (openapi.GetZaloChannelResponseObject, error) {
	if s.zaloChannels == nil {
		return nil, errNoZaloChannels
	}

	st, err := s.zaloChannels.Status(ctx, req.Channel)
	if err != nil {
		return nil, err
	}

	return openapi.GetZaloChannel200JSONResponse(s.toZaloChannel(st)), nil
}

// PutZaloChannel sets a Zalo Channel up or changes it.
func (s *Server) PutZaloChannel(ctx context.Context, req openapi.PutZaloChannelRequestObject,
) (openapi.PutZaloChannelResponseObject, error) {
	if s.zaloChannels == nil {
		return nil, errNoZaloChannels
	}

	st, err := s.zaloChannels.Set(ctx, req.Channel, zaloSettings(req.Body))
	if err != nil {
		return nil, err
	}

	return openapi.PutZaloChannel200JSONResponse(s.toZaloChannel(st)), nil
}

// DeleteZaloChannel forgets a Zalo Channel.
func (s *Server) DeleteZaloChannel(ctx context.Context, req openapi.DeleteZaloChannelRequestObject,
) (openapi.DeleteZaloChannelResponseObject, error) {
	if s.zaloChannels == nil {
		return nil, errNoZaloChannels
	}

	if err := s.zaloChannels.Remove(ctx, req.Channel); err != nil {
		return nil, err
	}

	return openapi.DeleteZaloChannel204Response{}, nil
}

// AddZaloChannelPerson adds someone who may talk through a Zalo Channel.
func (s *Server) AddZaloChannelPerson(ctx context.Context, req openapi.AddZaloChannelPersonRequestObject,
) (openapi.AddZaloChannelPersonResponseObject, error) {
	if s.zaloChannels == nil {
		return nil, errNoZaloChannels
	}

	p, err := s.zaloChannels.AddPerson(ctx, req.Channel, req.Body.Who)
	if err != nil {
		return nil, err
	}

	return openapi.AddZaloChannelPerson200JSONResponse(toZaloChannelPerson(p)), nil
}

// RemoveZaloChannelPerson takes someone off a Zalo Channel's list.
func (s *Server) RemoveZaloChannelPerson(ctx context.Context, req openapi.RemoveZaloChannelPersonRequestObject,
) (openapi.RemoveZaloChannelPersonResponseObject, error) {
	if s.zaloChannels == nil {
		return nil, errNoZaloChannels
	}

	if err := s.zaloChannels.RemovePerson(ctx, req.Channel, req.Person); err != nil {
		return nil, err
	}

	return openapi.RemoveZaloChannelPerson204Response{}, nil
}

// SetZaloChannelGroup switches a Zalo group on or off.
func (s *Server) SetZaloChannelGroup(ctx context.Context, req openapi.SetZaloChannelGroupRequestObject,
) (openapi.SetZaloChannelGroupResponseObject, error) {
	if s.zaloChannels == nil {
		return nil, errNoZaloChannels
	}

	g, err := s.zaloChannels.SetGroup(ctx, req.Channel, req.Group, req.Body.Enabled)
	if err != nil {
		return nil, err
	}

	return openapi.SetZaloChannelGroup200JSONResponse(toZaloChannelGroup(g)), nil
}
