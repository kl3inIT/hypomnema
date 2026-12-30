package listeningmodule

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/module"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modules/listening"
	"github.com/kl3inIT/hypomnema/internal/controlplane/muse"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/treg"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/controlplane/websearch"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/skillpack"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// host gives the module a control plane that has nothing: no database, vault, browser, Muse or treg key.
func host(t *testing.T) module.Host {
	t.Helper()

	return module.Host{
		Logger: slog.New(slog.DiscardHandler), DataDir: t.TempDir(),
		Getenv:    func(name string) string { return map[string]string{"HYPOMNEMA_YTDLP": "0"}[name] },
		Treg:      treg.New(treg.Config{}),
		Web:       noWeb{},
		TellOwner: func(context.Context, string, string, string, string) {},
		Service:   func(string) any { return nil },
	}
}

func migrated(t *testing.T) *sql.DB {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	return db
}

func opened(t *testing.T, h module.Host) module.Parts {
	t.Helper()

	parts, err := Module().Open(t.Context(), h)
	require.NoError(t, err)
	require.Len(t, parts.Tools, 1)

	return parts
}

// searched is the coverage of one source after a search of it alone.
func searched(t *testing.T, parts module.Parts, source string) listening.Coverage {
	t.Helper()

	text, isError, err := parts.Tools[0].Call(t.Context(), agentapi.ModuleCall{
		Who:       agentapi.Who{ChatID: "chat_1"},
		Arguments: json.RawMessage(`{"subqueries":[{"query":"VETC"}],"sources":["` + source + `"]}`),
	})
	require.NoError(t, err)
	require.False(t, isError, text)

	var answer struct {
		Coverage []listening.Coverage `json:"coverage"`
	}

	require.NoError(t, json.Unmarshal([]byte(text), &answer))
	require.Len(t, answer.Coverage, 1)

	return answer.Coverage[0]
}

func spoken(t *testing.T, c listening.Coverage) string {
	t.Helper()

	raw, err := json.Marshal(c)
	require.NoError(t, err)

	return string(raw)
}

// A node does not link the module, and an older control plane sends it no line: its own copy of the family says the
// same words (issue #3061).
func TestTheFamilyIsTheNodesCopy(t *testing.T) {
	t.Parallel()

	i := slices.IndexFunc(agenttool.ToolFamilies, func(f agenttool.ToolFamily) bool { return f.Name == family.Name })
	require.GreaterOrEqual(t, i, 0)
	assert.Equal(t, agenttool.ToolFamilies[i], Module().Family)
}

// Scenario: the skill is offered to a Bot that may use the tool, once the module registered it, and not to one it is
// switched off for or where the module is not compiled in, whatever its stored list allows.
func TestTheSkillFollowsTheTool(t *testing.T) {
	t.Parallel()

	skill, err := skillpack.FromFS(Module().Skill, func(string) bool { return false })
	require.NoError(t, err)
	assert.Equal(t, "social-listening", skill.Name)
	assert.Equal(t, []string{"tool:" + ToolListenSearch}, skill.Requires)

	w := newWorld(t, nil)
	ctx := t.Context()
	_, err = w.svc.PublishBuiltinSkills(ctx, []skillpack.Skill{skill}, "builtin:v1")
	require.NoError(t, err)

	bot, err := w.svc.PutBot(ctx, orchestration.Bot{Name: "asker", Tools: []string{"listen_*"},
		Skills: []string{skill.Name}})
	require.NoError(t, err)

	given := func() []string {
		skills, err := w.svc.BotSkills(ctx, bot.ID)
		require.NoError(t, err)

		out := []string{}
		for _, sk := range skills {
			out = append(out, sk.Name)
		}

		return out
	}

	assert.Empty(t, given(), "the module is not compiled in")

	w.svc.WithModuleTools(opened(t, host(t)).Tools[0].Name)
	assert.Equal(t, []string{skill.Name}, given())

	bot.Tools, bot.ToolsOff = nil, []string{"listening"}
	_, err = w.svc.PutBot(ctx, bot)
	require.NoError(t, err)
	assert.Empty(t, given(), "explicitly adding the skill does not give the Bot its tool")
}

// Scenario: a Bot the family is switched off for is neither offered listen_search nor may call it.
func TestABotItIsSwitchedOffForMayNotListen(t *testing.T) {
	t.Parallel()

	w := newWorld(t, nil)
	l := newFakeListening()
	w.api.WithModuleTools(tool(l, slog.New(slog.DiscardHandler)))
	ctx := t.Context()

	_, _, err := w.svc.AddToken(ctx, "pi", bearertoken.Coordinator)
	require.NoError(t, err)
	chat, err := w.svc.CreateChat(ctx, "", "")
	require.NoError(t, err)
	pi, err := w.svc.AddBotToken(ctx, "pi", chat.ID, orchestration.DefaultBotID)
	require.NoError(t, err)
	require.Contains(t, w.allNames(pi), ToolListenSearch)

	bot, err := w.svc.GetBot(ctx, orchestration.DefaultBotID)
	require.NoError(t, err)
	bot.ToolsOff = []string{"listening"}
	_, err = w.svc.PutBot(ctx, bot)
	require.NoError(t, err)

	assert.NotContains(t, w.allNames(pi), ToolListenSearch)
	_, body := w.call(http.MethodPost, agenttool.PathToolsCall, pi, agenttool.BrowserCall{
		Tool: ToolListenSearch, Arguments: json.RawMessage(`{"subqueries":[{"query":"VETC"}]}`)})
	assert.NotContains(t, string(body), "coverage")
	assert.Empty(t, l.who, "nothing was searched")
}

// noWeb is the agents' web with no search provider.
type noWeb struct{}

func (noWeb) Search(context.Context, agentapi.Who, string, int, string) (websearch.Answer, error) {
	return websearch.Answer{}, websearch.ErrFailed
}

func (noWeb) Fetch(context.Context, agentapi.Who, string) (websearch.Page, error) {
	return websearch.Page{}, websearch.ErrFailed
}

type fakePool struct{ asked atomic.Int32 }

func (p *fakePool) ToolsOn(context.Context) (bool, error) { return true, nil }

func (p *fakePool) Ask(context.Context, muse.Question) (muse.Result, error) {
	p.asked.Add(1)

	return muse.Result{Outcome: "answered", Answer: "NO POSTS FOUND"}, nil
}

// Scenario: Facebook is read through the Muse pool the host answers for "muse"; with none the module opens all the
// same and says the control plane has no Muse; a service under that name that cannot be asked stops the start.
func TestItWorksWithAndWithoutMuse(t *testing.T) {
	t.Parallel()

	without := searched(t, opened(t, host(t)), listening.SourceFacebook)
	assert.Equal(t, listening.StateNotRead, without.State)
	assert.Contains(t, spoken(t, without), "this control plane has no Muse")

	pool := &fakePool{}
	h := host(t)
	h.Service = func(id string) any {
		if id == "muse" {
			return pool
		}

		return nil
	}

	with := searched(t, opened(t, h), listening.SourceFacebook)
	assert.NotEqual(t, listening.StateNotRead, with.State, spoken(t, with))
	assert.Positive(t, pool.asked.Load())

	h.Service = func(string) any { return "not a pool" }
	_, err := Module().Open(t.Context(), h)
	require.ErrorContains(t, err, "the service muse is a string")
}

// Scenario: X is read through the host's one treg.to client: with a key the call goes out with it, and without one
// nothing is sent to treg.to and the coverage says what is missing.
func TestItReadsThroughTheHostsTregClient(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		key   bool
		calls int32
	}{"with a key": {true, 1}, "without a key": {false, 0}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var calls atomic.Int32

			h := host(t)
			h.DB = migrated(t)
			_, err := h.DB.ExecContext(t.Context(), `INSERT INTO listening_sources (source, consented_at, updated_at)
				VALUES (?, 1, 1)`, listening.SourceX)
			require.NoError(t, err)

			entry, err := vault.GenerateKey("k1")
			require.NoError(t, err)
			keys, err := vault.ParseKeyring(entry, "k1")
			require.NoError(t, err)

			h.Vault = vault.New(h.DB, platform.SystemClock{}, platform.NewID, keys, nil)
			if tc.key {
				_, err := h.Vault.Create(t.Context(), vault.NewSecret{Name: treg.KeySecret, Kind: vault.KindGeneric,
					Payload: vault.Payload{vault.KeyValue: "tk_test"}})
				require.NoError(t, err)
			}

			h.Treg = treg.New(treg.Config{Secrets: h.Vault, HTTPClient: &http.Client{
				Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
					calls.Add(1)
					assert.Equal(t, "tk_test", r.Header.Get("X-Treg-Token"))

					return &http.Response{StatusCode: http.StatusBadGateway, Header: http.Header{},
						Body: io.NopCloser(strings.NewReader(`{}`)), Request: r}, nil
				}),
			}})

			got := searched(t, opened(t, h), listening.SourceX)
			assert.Equal(t, listening.StateNotRead, got.State)
			assert.Equal(t, tc.calls, calls.Load())
		})
	}
}

// Issue #1290, "the owner is told once when a source breaks": the service's one call becomes a line in the main chat
// and a card, saying the source, its code and the one step that fixes it.
func TestABrokenSourceIsToldToTheOwner(t *testing.T) {
	t.Parallel()

	var told []string

	h := host(t)
	h.TellOwner = func(_ context.Context, title, text, failMsg, failEvent string) {
		told = append(told, title, text, failMsg, failEvent)
	}
	fix := listening.Fix(listening.SourceReddit, listening.CodeBroken, time.Time{})

	tellBroken(h)(t.Context(), listening.Broken{
		Source: listening.SourceReddit, Code: listening.CodeBroken, Detail: "a page, not JSON", Fix: fix,
	})

	assert.Equal(t, []string{
		"Reddit stopped working for social listening",
		"Reddit could not be read (broken: a page, not JSON). " + fix + " Settings → Gateway → Social listening shows it.",
		"the main chat was not told of a broken listening source", "controlplane.listening_broken_failed",
	}, told)
}

// Scenario: the tool goes with the last source the owner switches off, over the real store, and the loop ends with its
// context.
func TestTheToolFollowsTheStoredSwitchesAndTheLoopStops(t *testing.T) {
	t.Parallel()

	h := host(t)
	h.DB = migrated(t)
	parts := opened(t, h)

	def, offered := parts.Tools[0].Definition(t.Context())
	require.True(t, offered)
	assert.Equal(t, ToolListenSearch, def.Name)

	_, err := h.DB.ExecContext(t.Context(), `INSERT INTO listening_sources (source, off, updated_at)
		SELECT value, 1, 1 FROM json_each(?)`, allSources(t))
	require.NoError(t, err)

	_, offered = parts.Tools[0].Definition(t.Context())
	assert.False(t, offered)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})

	go func() { parts.Run(ctx); close(done) }()
	cancel()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the loop did not stop")
	}
}

func allSources(t *testing.T) string {
	t.Helper()

	raw, err := json.Marshal(listening.New(listening.Config{}).SourceNames())
	require.NoError(t, err)

	return string(raw)
}
