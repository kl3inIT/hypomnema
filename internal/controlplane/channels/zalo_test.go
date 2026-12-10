package channels_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/channels"
	zalochannel "github.com/kl3inIT/hypomnema/internal/controlplane/channels/zalo"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/channelstore"
)

// The Zalo Channel's world (issue #2267): a bot of the Zalo Bot Platform behind a fake Bot API, which answers as
// MemoryOS's probe of a real bot saw (docs/increments/completed/mem-263-zalo-bot/design.md, "What a real bot
// showed") and OpenClaw's client reads (extensions/zalo/src/api.ts). Every id and token here is a made-up one.
const (
	zaloChannel = "zl"
	zaloToken   = "1234567890:zalo-token-never-printed"
	zaloBotID   = "1234567890"
	zaloBotName = "Hypo Bot"
	zaloOwner   = "u0wner0000000001"
	zaloLinh    = "u1inh00000000002"
	zaloGroup   = "zgr-0000000000000001"
)

// botCall is one call the Channel made of the Bot API: its method and what it sent.
type botCall struct {
	method string
	body   map[string]string
}

// botAPI is the Zalo Bot API at bot-api.zaloplatforms.com/bot<token>/<method>, for one bot.
type botAPI struct {
	t   *testing.T
	srv *httptest.Server

	mu    sync.Mutex
	calls []botCall
	// updates wait for getUpdates, which answers one at a time, as Zalo does.
	updates chan string
	sent    int
	// hold, when set, keeps the first setWebhook waiting until it is closed; held says it is waiting.
	hold, held chan struct{}
	// registered tracks whether the fake Zalo Bot API currently has a webhook registered for the bot.
	registered bool
}

func newBotAPI(t *testing.T) *botAPI {
	api := &botAPI{t: t, updates: make(chan string, 16)}
	api.srv = httptest.NewServer(http.HandlerFunc(api.serve))
	t.Cleanup(api.srv.Close)

	return api
}

func (a *botAPI) answer(rw http.ResponseWriter, status int, body any) {
	rw.Header().Set("Content-Type", "application/json")
	rw.WriteHeader(status)
	if err := json.NewEncoder(rw).Encode(body); err != nil {
		panic(err) // The test's own values: a bug of the test.
	}
}

func (a *botAPI) refuse(rw http.ResponseWriter, code int, description string) {
	a.answer(rw, code, map[string]any{"ok": false, "error_code": code, "description": description})
}

func (a *botAPI) ok(rw http.ResponseWriter, result any) {
	a.answer(rw, http.StatusOK, map[string]any{"ok": true, "result": result})
}

func (a *botAPI) serve(rw http.ResponseWriter, r *http.Request) {
	token, method, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/bot"), "/")
	if r.Method != http.MethodPost || token != zaloToken {
		a.refuse(rw, http.StatusUnauthorized, "Unauthorized")

		return
	}

	var body map[string]string

	if media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); media == "multipart/form-data" {
		// A photo is uploaded in the field photo, beside chat_id (https://docs.zaloplatforms.com/docs/BOT/apis/sendPhoto).
		form, err := r.MultipartReader()
		if err != nil {
			a.refuse(rw, http.StatusBadRequest, "Not a form")

			return
		}

		body = map[string]string{}

		for {
			part, err := form.NextPart()
			if err != nil {
				break
			}

			data, _ := io.ReadAll(io.LimitReader(part, 16<<20))
			body[part.FormName()] = string(data)
		}
	} else {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}

	if method != "getUpdates" {
		a.mu.Lock()
		a.calls = append(a.calls, botCall{method: method, body: body})
		a.mu.Unlock()
	}

	switch method {
	case "getMe":
		a.ok(rw, map[string]any{
			"id": zaloBotID, "account_name": "bot.hypo", "display_name": zaloBotName, "account_type": "BASIC",
			"can_join_groups": true,
		})
	case "setWebhook":
		a.mu.Lock()
		hold, held := a.hold, a.held
		a.hold, a.held = nil, nil
		a.mu.Unlock()

		if hold != nil {
			close(held)

			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
		}

		a.mu.Lock()
		a.registered = true
		a.mu.Unlock()

		a.ok(rw, map[string]any{})
	case "deleteWebhook":
		a.mu.Lock()
		a.registered = false
		a.mu.Unlock()

		a.ok(rw, map[string]any{})
	case "sendChatAction":
		a.ok(rw, map[string]any{})
	case "getUpdates":
		select {
		case u := <-a.updates:
			a.answer(rw, http.StatusOK, json.RawMessage(`{"ok":true,"result":`+u+`}`))
		case <-time.After(50 * time.Millisecond):
			// Nothing waits: Zalo answers 408 at once (MemoryOS MEM-263).
			a.refuse(rw, http.StatusRequestTimeout, "Request timeout")
		case <-r.Context().Done():
		}
	case "sendMessage":
		if len([]rune(body["text"])) > 2000 {
			a.refuse(rw, http.StatusBadRequest, "The text must not exceed 2000 characters")

			return
		}

		a.mu.Lock()
		a.sent++
		id := fmt.Sprintf("bm%d", a.sent)
		a.mu.Unlock()
		a.ok(rw, map[string]any{"message_id": id})
	case "sendPhoto":
		a.ok(rw, map[string]any{"message_id": "bphoto"})
	default:
		a.refuse(rw, http.StatusNotFound, "Not found")
	}
}

// isRegistered reports whether the fake Bot API currently has a webhook registered for the bot.
func (a *botAPI) isRegistered() bool {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.registered
}

// of are the calls made of a method.
func (a *botAPI) of(method string) []botCall {
	a.mu.Lock()
	defer a.mu.Unlock()

	var out []botCall

	for _, c := range a.calls {
		if c.method == method {
			out = append(out, c)
		}
	}

	return out
}

// texts are the messages the bot sent, as "chat: text".
func (a *botAPI) texts() []string {
	var out []string
	for _, c := range a.of("sendMessage") {
		out = append(out, c.body["chat_id"]+": "+c.body["text"])
	}

	return out
}

// zaloUpdate is an update Zalo gives of a message, as its webhook and getUpdates carry it.
func zaloUpdate(id, chat, chatType, from, name, text string) string {
	raw, err := json.Marshal(map[string]any{
		"event_name": "message.text.received",
		"message": map[string]any{
			"message_id": id, "date": 1765000000000, "text": text,
			"from": map[string]any{"id": from, "display_name": name, "is_bot": false},
			"chat": map[string]any{"id": chat, "chat_type": chatType},
		},
	})
	if err != nil {
		panic(err) // The test's own values: a bug of the test.
	}

	return string(raw)
}

func zaloDirect(id, from, text string) string {
	return zaloUpdate(id, from, "PRIVATE", from, "Person "+from[:4], text)
}

// post is Zalo posting an update to the Channel's webhook with a secret, and what the control plane answered.
func (w *world) post(secret, update string) int {
	w.t.Helper()

	req, err := http.NewRequestWithContext(w.t.Context(), http.MethodPost,
		w.hooks.URL+zalochannel.EventsPath+zaloChannel, bytes.NewReader([]byte(update)))
	require.NoError(w.t, err)
	req.Header.Set("X-Bot-Api-Secret-Token", secret)

	resp, err := w.hooks.Client().Do(req)
	require.NoError(w.t, err)
	_ = resp.Body.Close()

	return resp.StatusCode
}

// setUpZalo is the owner pasting the bot's token, naming himself and switching the Channel on, by a webhook when
// the control plane has a public address.
func (w *world) setUpZalo(t *testing.T, webhook bool, mode channelstore.ChannelMode) {
	t.Helper()

	if webhook {
		w.zaloPublic = w.hooks.URL
		w.start()
	}

	on := true
	st, err := w.zaloSvc.Set(t.Context(), zaloChannel, zalochannel.Settings{
		Token: zaloToken, Owner: zaloOwner, Mode: mode, Enabled: &on,
	})
	require.NoError(t, err)
	assert.Equal(t, zaloBotID, st.Channel.AppID, "the bot is named by what getMe answered")
	w.run(zaloChannel)
}

// secret is the webhook's secret the Channel gave Zalo.
func (w *world) secret(t *testing.T) string {
	t.Helper()

	hooks := w.botAPI.of("setWebhook")
	require.Len(t, hooks, 1)
	assert.Equal(t, w.hooks.URL+zalochannel.EventsPath+zaloChannel, hooks[0].body["url"])

	return hooks[0].body["secret_token"]
}

func (w *world) zaloTexts(t *testing.T, n int) []string {
	t.Helper()

	var got []string

	if !assert.Eventually(t, func() bool { got = w.botAPI.texts(); return len(got) >= n }, eventual, tick) {
		t.Fatalf("the bot sent %v, not %d messages", got, n)
	}

	return got
}

// Scenario (issue #2267): the owner pastes the bot's token, which getMe checks; a token Zalo refuses is not kept and
// never shown. The token goes into the vault, not into the Channel's row, and a new Channel answers its owner only.
func TestAZaloChannelChecksItsTokenWithGetMe(t *testing.T) {
	t.Parallel()

	w := newZaloWorld(t)

	_, err := w.zaloSvc.Set(t.Context(), zaloChannel, zalochannel.Settings{Token: "999:wrong-token-never-printed"})
	require.ErrorIs(t, err, orchestration.ErrInvalid)
	assert.Contains(t, err.Error(), "Zalo did not take the bot's token")
	assert.NotContains(t, err.Error(), "wrong-token-never-printed", "the token is not in the error")

	_, err = w.zaloSvc.Status(t.Context(), zaloChannel)
	require.ErrorIs(t, err, orchestration.ErrNotFound, "a refused token keeps nothing")

	st, err := w.zaloSvc.Set(t.Context(), zaloChannel, zalochannel.Settings{Token: zaloToken})
	require.NoError(t, err)
	assert.Equal(t, zaloBotID, st.Channel.AppID)
	assert.Equal(t, channelstore.KindZalo, st.Channel.Kind)
	assert.Equal(t, channelstore.ChannelOwner, st.Channel.Mode)
	assert.Empty(t, st.Channel.OwnerID, "the owner names himself once the bot told him his id")
	assert.True(t, st.Channel.Enabled, "on, it tells whoever writes to it their id, and answers nobody")
	assert.NotContains(t, fmt.Sprintf("%+v", st), "never-printed", "the token is not in the Channel")

	kept, err := w.zaloSvc.Secret(t.Context(), st.Channel)
	require.NoError(t, err)
	assert.Equal(t, zaloToken, kept, "the token is in the vault")

	larks, err := w.svc.List(t.Context())
	require.NoError(t, err)
	assert.Empty(t, larks, "the Lark Channels do not list a Zalo one")
}

// Scenario (issue #2267, review of #2270): the owner pastes the token and nothing else, as the first step of setting
// up; the Channel connects at once, so the owner's first message to the bot is answered with his Zalo user id, which
// he names himself by. Then his messages reach the Bot.
func TestANewZaloChannelTellsItsOwnerHisID(t *testing.T) {
	t.Parallel()

	w := newZaloWorld(t)
	_, err := w.zaloSvc.Set(t.Context(), zaloChannel, zalochannel.Settings{Token: zaloToken})
	require.NoError(t, err)
	w.run(zaloChannel)

	w.botAPI.updates <- zaloDirect("m1", zaloOwner, "hi")
	assert.Equal(t, []string{zaloOwner + ": This bot takes messages from its owner only.\nYour Zalo user id: " +
		zaloOwner}, w.zaloTexts(t, 1), "the owner is told his id")
	assert.Empty(t, w.larkChats(), "and nothing reaches the Bot")

	_, err = w.zaloSvc.Set(t.Context(), zaloChannel, zalochannel.Settings{Owner: zaloOwner})
	require.NoError(t, err)

	w.botAPI.updates <- zaloDirect("m2", zaloOwner, "hello")
	dm := w.chatOf(zaloOwner)
	require.Eventually(t, func() bool { return len(w.texts(dm)) == 1 }, eventual, tick)
	assert.Equal(t, []string{"owner: hello"}, w.texts(dm))
}

// Scenario (review of #2270): a Channel removed and set up again with the same name and bot sets its webhook again,
// with a new secret, and is answered through it; the old secret is refused.
func TestAZaloChannelSetUpAgainAfterItIsRemovedListens(t *testing.T) {
	t.Parallel()

	w := newZaloWorld(t)
	w.setUpZalo(t, true, channelstore.ChannelOwner)
	old := w.secret(t)

	require.NoError(t, w.zaloSvc.Remove(t.Context(), zaloChannel))
	assert.Len(t, w.botAPI.of("deleteWebhook"), 1, "the webhook is taken off at Zalo")
	require.Eventually(t, func() bool { return !w.channels.State(zaloChannel).Connected }, eventual, tick)

	on := true
	_, err := w.zaloSvc.Set(t.Context(), zaloChannel, zalochannel.Settings{
		Token: zaloToken, Owner: zaloOwner, Enabled: &on,
	})
	require.NoError(t, err)
	w.run(zaloChannel)

	var hooks []botCall

	require.Eventually(t, func() bool { hooks = w.botAPI.of("setWebhook"); return len(hooks) == 2 }, eventual, tick,
		"the webhook is set again")

	secret := hooks[1].body["secret_token"]
	assert.NotEqual(t, old, secret)

	hello := zaloDirect("m1", zaloOwner, "hello again")
	assert.Equal(t, http.StatusUnauthorized, w.post(old, hello), "the old secret is refused")
	assert.Equal(t, http.StatusOK, w.post(secret, hello))

	dm := w.chatOf(zaloOwner)
	require.Eventually(t, func() bool { return len(w.texts(dm)) == 1 }, eventual, tick)
	assert.Equal(t, []string{"owner: hello again"}, w.texts(dm))
}

// Scenario (review of #2270): the owner removes a Channel while Zalo has not yet answered the setting of its webhook,
// and sets it up again with the same name and bot. The connection that was being opened is not kept: the Channel
// sets its webhook again with a new secret and is answered through it.
func TestAZaloChannelRemovedWhileItsWebhookIsBeingSetListensWhenSetUpAgain(t *testing.T) {
	t.Parallel()

	w := newZaloWorld(t)
	w.zaloPublic = w.hooks.URL
	w.start()

	hold, held := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(hold) }) }
	t.Cleanup(release)
	w.botAPI.hold, w.botAPI.held = hold, held

	on := true
	settings := zalochannel.Settings{Token: zaloToken, Owner: zaloOwner, Enabled: &on}
	_, err := w.zaloSvc.Set(t.Context(), zaloChannel, settings)
	require.NoError(t, err)

	w.running = true

	go w.runAll()

	select {
	case <-held:
	case <-time.After(eventual):
		t.Fatal("the webhook was never set")
	}

	require.NoError(t, w.zaloSvc.Remove(t.Context(), zaloChannel))
	_, err = w.zaloSvc.Set(t.Context(), zaloChannel, settings)
	require.NoError(t, err)
	release()

	var hooks []botCall

	require.Eventually(t, func() bool { hooks = w.botAPI.of("setWebhook"); return len(hooks) == 2 }, eventual, tick,
		"the webhook is set again")
	require.Eventually(t, func() bool { return w.channels.State(zaloChannel).Connected }, eventual, tick)
	assert.True(t, w.botAPI.isRegistered(), "the new webhook is registered at Zalo")

	secret := hooks[1].body["secret_token"]
	hello := zaloDirect("m1", zaloOwner, "hello again")
	assert.Equal(t, http.StatusUnauthorized, w.post(hooks[0].body["secret_token"], hello),
		"the removed Channel's secret is refused")
	assert.Equal(t, http.StatusOK, w.post(secret, hello))

	dm := w.chatOf(zaloOwner)
	require.Eventually(t, func() bool { return len(w.texts(dm)) == 1 }, eventual, tick)
}

// Scenario (issue #2276): the owner removes a Channel while Zalo has not yet applied its pending setWebhook. When
// Zalo applies that setWebhook after Remove's deleteWebhook, closing the forgotten connection takes the webhook off
// at Zalo so the bot is not left registered.
func TestAZaloChannelRemovedWhileSetWebhookAppliesLateUnregistersAtZalo(t *testing.T) {
	t.Parallel()

	w := newZaloWorld(t)
	w.zaloPublic = w.hooks.URL
	w.start()

	hold, held := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(hold) }) }
	t.Cleanup(release)
	w.botAPI.hold, w.botAPI.held = hold, held

	on := true
	_, err := w.zaloSvc.Set(t.Context(), zaloChannel, zalochannel.Settings{
		Token: zaloToken, Owner: zaloOwner, Enabled: &on,
	})
	require.NoError(t, err)

	w.running = true

	go w.runAll()

	select {
	case <-held:
	case <-time.After(eventual):
		t.Fatal("the webhook was never set")
	}

	require.NoError(t, w.zaloSvc.Remove(t.Context(), zaloChannel))
	release()

	require.Eventually(t, func() bool {
		return len(w.botAPI.of("deleteWebhook")) == 2 && !w.botAPI.isRegistered()
	}, eventual, tick, "closing the late connection unregisters the webhook at Zalo")

	hooks := w.botAPI.of("setWebhook")
	require.Len(t, hooks, 1)

	hello := zaloDirect("m1", zaloOwner, "late update")
	assert.Equal(t, http.StatusNotFound, w.post(hooks[0].body["secret_token"], hello),
		"the removed Channel's local webhook is closed")
	assert.False(t, w.channels.State(zaloChannel).Connected)
}

// Scenario (issue #2267): with a public address, the Channel sets its webhook there with a secret made for it. An
// update with a wrong secret is refused before it is read; one with the right secret is kept before it is answered
// 200, and the same update posted again is answered once. The reply follows typing, as one Zalo message.
func TestAZaloChannelTakesUpdatesByWebhookWithItsSecret(t *testing.T) {
	t.Parallel()

	w := newZaloWorld(t)
	w.setUpZalo(t, true, channelstore.ChannelOwner)

	secret := w.secret(t)
	assert.GreaterOrEqual(t, len(secret), 8, "Zalo takes a secret of 8 to 256 characters")
	assert.LessOrEqual(t, len(secret), 256)
	assert.Empty(t, w.botAPI.of("getUpdates"), "a webhook is not polled")

	hello := zaloDirect("m1", zaloOwner, "hello")

	assert.Equal(t, http.StatusUnauthorized, w.post("wrong-secret", hello), "a wrong secret is refused")
	assert.Equal(t, http.StatusUnauthorized, w.post("", hello), "so is none")
	time.Sleep(200 * time.Millisecond)
	assert.Empty(t, w.larkChats(), "and starts nothing")

	assert.Equal(t, http.StatusOK, w.post(secret, hello))

	first, err := w.orch.Channels().KeepChannelMessage(t.Context(), zaloChannel, "m1", []byte("{}"))
	require.NoError(t, err)
	assert.False(t, first, "the message was kept before the webhook was answered")

	assert.Equal(t, http.StatusOK, w.post(secret, hello), "Zalo posting it again is answered")

	dm := w.chatOf(zaloOwner)
	require.Eventually(t, func() bool { return len(w.texts(dm)) == 1 }, eventual, tick)
	time.Sleep(200 * time.Millisecond)
	assert.Equal(t, []string{"owner: hello"}, w.texts(dm), "the same update is taken once")

	require.Eventually(t, func() bool { return len(w.botAPI.of("sendChatAction")) > 0 }, eventual, tick)
	typing := w.botAPI.of("sendChatAction")[0]
	assert.Equal(t, map[string]string{"chat_id": zaloOwner, "action": "typing"}, typing.body,
		"typing shows while the Bot works")

	w.answer(dm, "Hi, ", "owner.")
	assert.Equal(t, []string{zaloOwner + ": Hi, owner."}, w.zaloTexts(t, 1))

	sent := w.botAPI.of("sendMessage")[0]
	assert.Equal(t, "markdown", sent.body["parse_mode"])
}

// Scenario (issue #2267): with no public address, the Channel takes its webhook off and polls getUpdates; a message
// is answered, and the same update given again is taken once.
func TestAZaloChannelPollsWithoutAPublicAddress(t *testing.T) {
	t.Parallel()

	w := newZaloWorld(t)
	w.setUpZalo(t, false, channelstore.ChannelOwner)

	assert.Empty(t, w.botAPI.of("setWebhook"), "no webhook is set")
	assert.NotEmpty(t, w.botAPI.of("deleteWebhook"), "the webhook is taken off, as polling needs")

	hello := zaloDirect("m1", zaloOwner, "hello")
	w.botAPI.updates <- hello
	w.botAPI.updates <- hello

	dm := w.chatOf(zaloOwner)
	require.Eventually(t, func() bool { return len(w.texts(dm)) == 1 }, eventual, tick)
	require.Eventually(t, func() bool { return len(w.botAPI.updates) == 0 }, eventual, tick)
	time.Sleep(200 * time.Millisecond)
	assert.Equal(t, []string{"owner: hello"}, w.texts(dm), "the update polled twice is taken once")

	w.answer(dm, "Polled.")
	assert.Equal(t, []string{zaloOwner + ": Polled."}, w.zaloTexts(t, 1))
}

// Scenario (issue #2267): who is answered follows the Channel's mode, by Zalo user id, as the WhatsApp Channel's:
// owner only, then the people the owner added, then everyone. Someone refused is told their Zalo user id, which the
// owner adds them by.
func TestAZaloChannelAnswersWhomItsModeLets(t *testing.T) {
	t.Parallel()

	w := newZaloWorld(t)
	w.setUpZalo(t, false, channelstore.ChannelOwner)

	w.botAPI.updates <- zaloDirect("m1", zaloLinh, "hi")
	assert.Equal(t, []string{zaloLinh + ": This bot takes messages from its owner only.\nYour Zalo user id: " +
		zaloLinh}, w.zaloTexts(t, 1), "a stranger is refused and told their id")
	assert.Empty(t, w.larkChats(), "and starts no chat")

	allow := channelstore.ChannelAllowlist
	_, err := w.zaloSvc.Set(t.Context(), zaloChannel, zalochannel.Settings{Mode: allow})
	require.NoError(t, err)

	w.botAPI.updates <- zaloDirect("m2", zaloLinh, "hi again")
	assert.Equal(t, zaloLinh+": This bot takes messages from its owner and the people he added.\nYour Zalo user "+
		"id: "+zaloLinh, w.zaloTexts(t, 2)[1])

	_, err = w.zaloSvc.AddPerson(t.Context(), zaloChannel, "not an id")
	require.ErrorIs(t, err, orchestration.ErrInvalid)

	p, err := w.zaloSvc.AddPerson(t.Context(), zaloChannel, " "+zaloLinh+" ")
	require.NoError(t, err)
	assert.Equal(t, zaloLinh, p.PersonID)

	w.botAPI.updates <- zaloDirect("m3", zaloLinh, "now?")
	linh := w.chatOf(zaloLinh)
	require.Eventually(t, func() bool { return len(w.texts(linh)) == 1 }, eventual, tick)

	require.NoError(t, w.zaloSvc.RemovePerson(t.Context(), zaloChannel, zaloLinh))

	everyone := channelstore.ChannelEveryone
	_, err = w.zaloSvc.Set(t.Context(), zaloChannel, zalochannel.Settings{Mode: everyone})
	require.NoError(t, err)

	const stranger = "u5tranger0000003"

	w.botAPI.updates <- zaloDirect("m4", stranger, "anyone home?")
	w.chatOf(stranger)
	assert.Len(t, w.botAPI.texts(), 2, "everyone is answered, refused by no notice")
}

// Scenario (issue #2267, review of #2270): a group is off until the owner switches it on; Zalo lists no groups, so the
// first message naming the bot puts it on his list, off, unanswered. Zalo posts a group's message only when it names
// the bot or quotes one of its messages (https://docs.zaloplatforms.com/docs/BOT/best-practices/build-bot-interaction-with-group.md),
// and the update says neither: once the group is on, each is answered, a named one without the mention.
func TestAZaloGroupIsAnsweredOnlyOnceOn(t *testing.T) {
	t.Parallel()

	w := newZaloWorld(t)
	w.setUpZalo(t, false, channelstore.ChannelOwner)

	w.botAPI.updates <- zaloUpdate("g1", zaloGroup, "GROUP", zaloOwner, "Owner", "@Hypo Bot status?")

	var groups []channelstore.ChannelGroup

	require.Eventually(t, func() bool {
		st, err := w.zaloSvc.Status(t.Context(), zaloChannel)
		groups = st.Groups

		return err == nil && len(groups) == 1
	}, eventual, tick)
	assert.Equal(t, zaloGroup, groups[0].ChatID)
	assert.False(t, groups[0].Enabled, "a group is off until the owner switches it on")
	time.Sleep(200 * time.Millisecond)
	assert.Empty(t, w.botAPI.texts(), "and is not answered")
	assert.Empty(t, w.larkChats())

	g, err := w.zaloSvc.SetGroup(t.Context(), zaloChannel, zaloGroup, true)
	require.NoError(t, err)
	assert.True(t, g.Enabled)

	w.botAPI.updates <- zaloUpdate("g2", zaloGroup, "GROUP", zaloOwner, "Owner", "@hypo bot why?")

	chat := w.chatOf(zaloGroup)
	require.Eventually(t, func() bool { return len(w.texts(chat)) == 1 }, eventual, tick)
	assert.Equal(t, []string{"owner: [Owner]: why?"}, w.texts(chat), "named, the bot is asked, without the mention")

	w.answer(chat, "A test failed.")
	assert.Equal(t, []string{zaloGroup + ": A test failed."}, w.zaloTexts(t, 1))

	// A member quotes the bot's answer: Zalo posts it without the bot's name.
	w.botAPI.updates <- zaloUpdate("g3", zaloGroup, "GROUP", zaloOwner, "Owner", "which one?")
	require.Eventually(t, func() bool { return len(w.texts(chat)) == 3 }, eventual, tick,
		"a quote of the bot's message is answered")
	assert.Equal(t, "owner: [Owner]: which one?", w.texts(chat)[2])

	group, err := w.orch.Channels().IsChannelGroupChat(t.Context(), chat)
	require.NoError(t, err)
	assert.True(t, group, "the group's chat runs without the Bot's memory")
}

// Scenario (issue #2267): a reply longer than Zalo's 2,000 characters goes in blocks, cut at a paragraph's end
// rather than at a later line's.
func TestAZaloReplyGoesInBlocksOf2000Characters(t *testing.T) {
	t.Parallel()

	w := newZaloWorld(t)
	w.setUpZalo(t, false, channelstore.ChannelOwner)

	w.botAPI.updates <- zaloDirect("m1", zaloOwner, "tell me everything")
	dm := w.chatOf(zaloOwner)

	first := strings.Repeat("a", 1200)
	second := strings.Repeat("b", 500)
	third := strings.Repeat("c", 900)
	w.answer(dm, first+"\n\n"+second+"\n"+third)

	got := w.zaloTexts(t, 2)
	assert.Equal(t, []string{zaloOwner + ": " + first, zaloOwner + ": " + second + "\n" + third}, got,
		"the first block ends at the paragraph, not at the later line")
}

// Scenario (issue #2267): a Routine's output is posted through the Zalo Channel of its Bot: the text as messages,
// a file the Bot API cannot send as its name and a link that downloads it, and an image as a photo it uploads. A
// Routine of another Bot cannot post through it.
func TestARoutinePostsThroughAZaloChannel(t *testing.T) {
	t.Parallel()

	w := newZaloWorld(t)
	w.setUpZalo(t, true, channelstore.ChannelOwner)

	err := w.channels.Post(t.Context(), channelstore.KindZalo, "someone-else", zaloChannel, zaloGroup, "x", nil)
	require.ErrorIs(t, err, orchestration.ErrInvalid, "a Routine of another Bot does not post through it")

	err = w.channels.Post(t.Context(), channelstore.KindWhatsApp, orchestration.DefaultBotID, zaloChannel, zaloGroup,
		"x", nil)
	require.ErrorIs(t, err, orchestration.ErrNotFound, "nor does a destination of another kind")

	require.NoError(t, w.channels.Post(t.Context(), channelstore.KindZalo, orchestration.DefaultBotID, zaloChannel,
		zaloGroup, "Daily report: all green.", nil))
	assert.Equal(t, []string{zaloGroup + ": Daily report: all green."}, w.zaloTexts(t, 1))

	csv := []byte("day,builds\nmon,12\n")
	require.NoError(t, w.channels.Post(t.Context(), channelstore.KindZalo, orchestration.DefaultBotID, zaloChannel,
		zaloGroup, "", &channels.Attachment{Name: "report.csv", Data: csv}))

	got := w.zaloTexts(t, 2)[1]
	prefix := zaloGroup + ": 📎 report.csv (18 bytes): " + w.hooks.URL + zalochannel.FilesPath
	require.True(t, strings.HasPrefix(got, prefix), "a file goes as its name and a link: %s", got)

	resp, err := w.hooks.Client().Do(get(t, strings.TrimPrefix(got, zaloGroup+": 📎 report.csv (18 bytes): ")))
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, csv, body, "the link downloads the file")
	assert.Contains(t, resp.Header.Get("Content-Disposition"), "report.csv")

	resp, err = w.hooks.Client().Do(get(t, w.hooks.URL+zalochannel.FilesPath+"no-such-file"))
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusNotFound, resp.StatusCode, "a made-up link finds nothing")

	png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0}, 64)...)
	require.NoError(t, w.channels.Post(t.Context(), channelstore.KindZalo, orchestration.DefaultBotID, zaloChannel,
		zaloGroup, "", &channels.Attachment{Name: "chart.png", Data: png}))

	photos := w.botAPI.of("sendPhoto")
	require.Len(t, photos, 1, "an image goes as a photo")
	assert.Equal(t, map[string]string{"chat_id": zaloGroup, "photo": string(png)}, photos[0].body,
		"uploaded, not linked")
	assert.Len(t, w.botAPI.texts(), 2, "and no message")
	assert.False(t, slices.ContainsFunc(w.botAPI.texts(), func(s string) bool {
		return strings.Contains(s, "never-printed")
	}), "no message carries the token")
}

// Scenario (review of #2270): a Channel that polls, as one does when the control plane has no public address, sends
// a Routine's image all the same, by uploading it, a WebP as well.
func TestARoutinePostsAnImageThroughAZaloChannelThatPolls(t *testing.T) {
	t.Parallel()

	w := newZaloWorld(t)
	w.setUpZalo(t, false, channelstore.ChannelOwner)

	webp := append([]byte("RIFF\x00\x00\x00\x00WEBPVP8 "), bytes.Repeat([]byte{0}, 80)...)
	require.NoError(t, w.channels.Post(t.Context(), channelstore.KindZalo, orchestration.DefaultBotID, zaloChannel,
		zaloGroup, "", &channels.Attachment{Name: "chart.webp", Data: webp}))

	photos := w.botAPI.of("sendPhoto")
	require.Len(t, photos, 1)
	assert.Equal(t, map[string]string{"chat_id": zaloGroup, "photo": string(webp)}, photos[0].body)
}

// get is a GET of an address, as a person's phone fetches a link the bot sent.
func get(t *testing.T, address string) *http.Request {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, address, nil)
	require.NoError(t, err)

	return req
}

// newZaloWorld is a world with Zalo's Bot API and the control plane's address Zalo posts to. Only a Zalo test
// starts them: a test in a synctest bubble cannot wait on a real network listener.
func newZaloWorld(t *testing.T) *world {
	t.Helper()

	w := newWorld(t)
	w.botAPI = newBotAPI(t)
	w.hooks = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.zaloMux.Load().ServeHTTP(rw, r)
	}))
	t.Cleanup(w.hooks.Close)
	w.start()

	return w
}
