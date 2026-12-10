package clientcli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

// The Zalo Channels, from the terminal (issue #2267): a bot of the Zalo Bot Platform each, named by its token from
// Zalo Bot Creator. The token is read from a file or standard input and is never an argument, as a Lark app's
// secret: arguments show in the shell's history and in the process list.

func zaloChannelState(c *openapi.ZaloChannel) string {
	transport := "polling"
	if c.Webhook {
		transport = "webhook"
	}

	switch {
	case c.Enabled && c.Connected:
		return "on, connected by " + transport
	case c.Enabled && c.LastError != nil:
		return "on, not connected: " + *c.LastError
	case c.Enabled:
		return "on, not connected yet"
	default:
		return "off"
	}
}

func zaloChannelLink(c *openapi.ZaloChannel) string {
	if c.WebLink {
		return "web link on"
	}

	return "web link off"
}

func zaloChannelOwner(c *openapi.ZaloChannel) string {
	if c.Owner == "" {
		return "no owner yet: write to the bot, which tells you your Zalo user id"
	}

	return "owner " + c.Owner
}

func zaloGroupState(g openapi.ZaloChannelGroup) string {
	if g.Enabled {
		return "on, answers a mention"
	}

	return "off"
}

func printZaloChannel(e *env, c *openapi.ZaloChannel, bots map[string]string) {
	e.printf("%s\tbot %s\tzalo bot %s\t%s\tmode %s\t%s\t%s\n", c.Name, nameOf(bots, c.Bot), c.BotId,
		zaloChannelState(c), c.Mode, zaloChannelLink(c), zaloChannelOwner(c))

	if c.ConnectedBotId != nil {
		e.printf("connected as zalo bot %s until the control plane starts again\n", *c.ConnectedBotId)
	}

	for _, p := range c.People {
		e.printf("%s\t%s\n", p.UserId, p.Name)
	}

	for _, g := range c.Groups {
		e.printf("group %s\t%s\n", g.ChatId, zaloGroupState(g))
	}
}

func zaloChannelsList(ctx context.Context, e *env, fs *flag.FlagSet) error {
	resp, err := e.api.ListZaloChannelsWithResponse(ctx)
	if err != nil {
		return fmt.Errorf("listing the Zalo channels: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("listing the Zalo channels", resp.StatusCode(), resp.JSONDefault)
	}

	bots := botNames(ctx, e)

	return e.print(fs, resp.JSON200, func() {
		for i := range resp.JSON200.Data {
			c := &resp.JSON200.Data[i]
			e.printf("%s\tbot %s\tzalo bot %s\t%s\tmode %s\t%s\n", c.Name, nameOf(bots, c.Bot), c.BotId,
				zaloChannelState(c), c.Mode, zaloChannelLink(c))
		}
	})
}

func zaloChannelShow(ctx context.Context, e *env, fs *flag.FlagSet) error {
	channel := fs.Arg(0)

	resp, err := e.api.GetZaloChannelWithResponse(ctx, channel)
	if err != nil {
		return fmt.Errorf("reading Zalo channel %s: %w", channel, err)
	}

	if resp.JSON200 == nil {
		return apiError("reading Zalo channel "+channel, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() { printZaloChannel(e, resp.JSON200, botNames(ctx, e)) })
}

// zaloSettingsOf reads the settings flags; only those given change the Channel.
func zaloSettingsOf(ctx context.Context, e *env, fs *flag.FlagSet) (openapi.ZaloChannelSettings, error) {
	var set openapi.ZaloChannelSettings

	if file := str(fs, "token-file"); file != "" {
		raw, err := e.read(file)
		if err != nil {
			return set, err
		}

		token := strings.TrimSpace(raw)
		if token == "" {
			return set, errors.New("the token file is empty")
		}

		set.Token = &token
	}

	if ref := str(fs, "bot"); ref != "" {
		bot, err := botIDOf(ctx, e, ref)
		if err != nil {
			return set, err
		}

		set.Bot = &bot
	}

	if owner := str(fs, "owner"); owner != "" {
		set.Owner = &owner
	}

	if mode := str(fs, "mode"); mode != "" {
		m := openapi.ZaloChannelMode(mode)
		set.Mode = &m
	}

	on, off := boolean(fs, "on"), boolean(fs, "off")

	switch {
	case on && off:
		return set, errors.New("pass --on or --off, not both")
	case on || off:
		set.Enabled = &on
	}

	fs.Visit(func(f *flag.Flag) {
		if f.Name == "web-link" {
			link := boolean(fs, "web-link")
			set.WebLink = &link
		}
	})

	return set, nil
}

func zaloChannelSet(ctx context.Context, e *env, fs *flag.FlagSet) error {
	channel := fs.Arg(0)

	set, err := zaloSettingsOf(ctx, e, fs)
	if err != nil {
		return err
	}

	resp, err := e.api.PutZaloChannelWithResponse(ctx, channel, set)
	if err != nil {
		return fmt.Errorf("setting Zalo channel %s: %w", channel, err)
	}

	if resp.JSON200 == nil {
		return apiError("setting Zalo channel "+channel, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() { printZaloChannel(e, resp.JSON200, botNames(ctx, e)) })
}

func zaloChannelRemove(ctx context.Context, e *env, fs *flag.FlagSet) error {
	channel := fs.Arg(0)

	resp, err := e.api.DeleteZaloChannelWithResponse(ctx, channel)
	if err != nil {
		return fmt.Errorf("forgetting Zalo channel %s: %w", channel, err)
	}

	if resp.StatusCode() != 204 {
		return apiError("forgetting Zalo channel "+channel, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, map[string]string{"removed": channel}, func() {
		e.printf("Zalo channel %s is forgotten with its token\n", channel)
	})
}

func zaloChannelPersonAdd(ctx context.Context, e *env, fs *flag.FlagSet) error {
	channel, who := fs.Arg(0), fs.Arg(1)

	resp, err := e.api.AddZaloChannelPersonWithResponse(ctx, channel, openapi.NewZaloChannelPerson{Who: who})
	if err != nil {
		return fmt.Errorf("adding %s to Zalo channel %s: %w", who, channel, err)
	}

	if resp.JSON200 == nil {
		return apiError("adding "+who+" to Zalo channel "+channel, resp.StatusCode(), resp.JSONDefault)
	}

	p := resp.JSON200

	return e.print(fs, p, func() { e.printf("%s may talk through Zalo channel %s\n", p.UserId, channel) })
}

func zaloChannelPersonRemove(ctx context.Context, e *env, fs *flag.FlagSet) error {
	channel, who := fs.Arg(0), fs.Arg(1)

	resp, err := e.api.RemoveZaloChannelPersonWithResponse(ctx, channel, who)
	if err != nil {
		return fmt.Errorf("removing %s from Zalo channel %s: %w", who, channel, err)
	}

	if resp.StatusCode() != 204 {
		return apiError("removing "+who+" from Zalo channel "+channel, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, map[string]string{"removed": who}, func() {
		e.printf("%s is off the list of Zalo channel %s\n", who, channel)
	})
}

// zaloChannelGroup switches a group on or off.
func zaloChannelGroup(ctx context.Context, e *env, fs *flag.FlagSet) error {
	channel, group := fs.Arg(0), fs.Arg(1)

	on, off := boolean(fs, "on"), boolean(fs, "off")
	if on == off {
		return errors.New("pass --on or --off")
	}

	resp, err := e.api.SetZaloChannelGroupWithResponse(ctx, channel, group,
		openapi.ZaloChannelGroupSettings{Enabled: on})
	if err != nil {
		return fmt.Errorf("setting group %s of Zalo channel %s: %w", group, channel, err)
	}

	if resp.JSON200 == nil {
		return apiError("setting group "+group+" of Zalo channel "+channel, resp.StatusCode(), resp.JSONDefault)
	}

	g := resp.JSON200

	return e.print(fs, g, func() { e.printf("group %s\t%s\n", g.ChatId, zaloGroupState(*g)) })
}

// zaloChannelFlags are the settings a change gives.
func zaloChannelFlags(fs *flag.FlagSet) {
	fs.String("token-file", "", "a file holding the bot's token from Zalo Bot Creator, or - for standard input; "+
		"needed for a new channel")
	fs.String("bot", "", "the bot the channel talks to, by id or name; the main bot for a new channel")
	fs.String("owner", "", "your own Zalo user id, which the bot tells you when you write to it")
	fs.String("mode", "", "who may talk through the channel: owner, allowlist or everyone; owner for a new one")
	fs.Bool("on", false, "switch the channel on")
	fs.Bool("off", false, "switch the channel off")
	fs.Bool("web-link", false, "end a direct chat's reply with a link to the chat in the web client; "+
		"-web-link=false takes it off")
}

func zaloChannelsCommands() []command {
	return []command{
		{
			name: "channels zalo list", summary: "the Zalo channels: each a bot of the Zalo Bot Platform, the bot it " +
				"talks to and whether it is connected (owner)",
			flags: jsonFlag, run: zaloChannelsList,
		},
		{
			name: "channels zalo show", args: "<channel>", min: 1, max: 1,
			summary: "a Zalo channel, who may talk through it, its groups and whether it is connected (owner)",
			flags:   jsonFlag, run: zaloChannelShow,
		},
		{
			name: "channels zalo set", args: "<channel>", min: 1, max: 1,
			summary: "set a Zalo channel up with its bot's token from Zalo Bot Creator, never your own Zalo, or " +
				"change it: the bot it talks to, your Zalo user id, who may talk through it, whether it is on, and " +
				"whether a reply ends with a link to the web client (owner)",
			flags: func(fs *flag.FlagSet) {
				zaloChannelFlags(fs)
				jsonFlag(fs)
			},
			run: zaloChannelSet,
		},
		{
			name: "channels zalo rm", args: "<channel>", min: 1, max: 1,
			summary: "forget a Zalo channel, its people and its token, and take its webhook off (owner)",
			flags:   jsonFlag, run: zaloChannelRemove,
		},
		{
			name: "channels zalo allow", args: "<channel> <user id>", min: 2, max: 2,
			summary: "add someone, by their Zalo user id, which the bot tells them when they write to it, who may " +
				"talk through a Zalo channel when its mode is allowlist (owner)",
			flags: jsonFlag, run: zaloChannelPersonAdd,
		},
		{
			name: "channels zalo disallow", args: "<channel> <user id>", min: 2, max: 2,
			summary: "take someone off a Zalo channel's list (owner)",
			flags:   jsonFlag, run: zaloChannelPersonRemove,
		},
		{
			name: "channels zalo group", args: "<channel> <group>", min: 2, max: 2,
			summary: "switch a Zalo group on or off; a group is listed, off, once someone names the bot there, and " +
				"when on the bot answers a message that names it or quotes it (owner)",
			flags: func(fs *flag.FlagSet) {
				fs.Bool("on", false, "answer in the group")
				fs.Bool("off", false, "say nothing in the group")
				jsonFlag(fs)
			},
			run: zaloChannelGroup,
		},
	}
}
