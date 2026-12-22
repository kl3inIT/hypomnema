package modelgateway_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// Issue #2868: a combo is a gateway-table model with a bare name whose targets are OpenCode Free and then OpenCode
// Go. The gateway moves from Free to Go before the first byte, inside the same request.

// comboWires is the wire OpenCode's lists name for each model of the tests: Muse Ember on Responses alone, both
// free (#2580) and on Go (GET https://opencode.ai/inference/go/v1/models, read 2026-12-19), DeepSeek on chat.
var comboWires = map[string]string{
	"deepseek-v4.1-flash-free": "chat-completions", "deepseek-v4.1-flash": "chat-completions",
	"muse-ember-1.1-free": "responses", "muse-ember-1.1": "responses",
	"minimax-m3.1-flash-free": "chat-completions", "minimax-m3.1-flash": "chat-completions",
}

type comboGateway struct {
	chatGateway

	clock *testClock
	free  *goBackend
	goAPI *goBackend
}

// newComboGateway serves the built-in OpenCode Free and OpenCode Go providers, as their migrations seed them, through
// stand-ins for the Free relay and for Go, with one Go account, and applies each combo.
func newComboGateway(t *testing.T, free, goAPI http.HandlerFunc, combos ...string) comboGateway {
	t.Helper()

	ctx := t.Context()

	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	orch := orchestration.New(db, platform.SystemClock{}, platform.NewID)

	_, err = orch.Profiles().AddProviderModels(ctx, "opencode-free",
		[]string{"deepseek-v4.1-flash-free", "muse-ember-1.1-free", "minimax-m3.1-flash-free"})
	require.NoError(t, err)
	_, err = orch.Profiles().ApplyProvider(ctx, "",
		"name: opencode-go\nkind: opencode_go\nmodels: [deepseek-v4.1-flash, muse-ember-1.1, minimax-m3.1-flash]\n")
	require.NoError(t, err)

	clock := newTestClock()
	svc := modelgateway.New(db, clock, platform.NewID,
		func(ctx context.Context, name string) (modelgateway.ProviderInfo, error) {
			p, err := orch.Profiles().GetProvider(ctx, name)
			if err != nil {
				return modelgateway.ProviderInfo{}, fmt.Errorf("%w: %w", modelgateway.ErrNotFound, err)
			}

			return modelgateway.ProviderInfo{
				Name: p.Name, Kind: p.Kind, BaseURL: p.BaseURL, APIKeyRef: p.APIKeyRef, Models: p.Models,
			}, nil
		},
		func(_ context.Context, ref string) (string, error) { return "sk-of-" + ref, nil }).
		WithKeyVault(testKeyVault(t, db)).
		WithServedWire(func(_ context.Context, kind, upstream string) (string, bool) {
			wire, ok := comboWires[upstream]

			return wire, ok && (kind == profilestore.ProviderOpenCodeGo || kind == profilestore.ProviderOpenCodeFree)
		})

	for _, combo := range combos {
		_, err = svc.ApplyModel(ctx, combo)
		require.NoError(t, err)
	}

	_, key, err := svc.AddKey(ctx, "omp", []string{modelgateway.AllModels}, nil)
	require.NoError(t, err)

	freeBackend, goBackend := newGoBackend(t, free), newGoBackend(t, goAPI)

	mux := http.NewServeMux()
	server := modelgateway.NewServer(svc, platform.NewLogger(t.Output(), platform.LogConfig{}, "test"),
		modelgateway.Config{
			Subscriptions: &accounts{clock: clock.Now}, OpenCodeGoBaseURL: goBackend.URL,
			OpenCodeFreeRelayURL: freeBackend.URL,
		})
	server.Register(mux)

	return comboGateway{
		chatGateway: chatGateway{db: db, svc: svc, server: server, mux: mux, key: key},
		clock:       clock, free: freeBackend, goAPI: goBackend,
	}
}

const (
	deepSeekCombo = "name: deepseek-v4.1-flash\ntargets:\n" +
		"  - {provider: opencode-free, model: deepseek-v4.1-flash-free}\n" +
		"  - {provider: opencode-go, model: deepseek-v4.1-flash}\n"
	museCombo = "name: muse-ember-1.1\ntargets:\n" +
		"  - {provider: opencode-free, model: muse-ember-1.1-free}\n" +
		"  - {provider: opencode-go, model: muse-ember-1.1}\n"
	freeRefused = `{"type":"error","error":{"type":"FreeUsageLimitError","message":"Rate limit exceeded."}}`
	askCombo    = `{"model":%q,"messages":[{"role":"user","content":"hi"}],"stream":true}`
)

var (
	goChatAnswer = stream(
		"data: "+`{"id":"c1","choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":"stop"}]}`+"\n\n",
		"data: "+`{"id":"c1","choices":[],"usage":{"prompt_tokens":1000,"completion_tokens":100,`+
			`"total_tokens":1100}}`+"\n\n",
		"data: [DONE]\n\n")
	goResponsesAnswer = stream(
		"event: response.created\ndata: "+`{"type":"response.created","response":{"id":"resp_1"}}`+"\n\n",
		"data: "+`{"type":"response.output_text.delta","item_id":"msg_1","delta":"hi"}`+"\n\n",
		"data: "+`{"type":"response.completed","response":{"usage":{"input_tokens":1000,"output_tokens":100,`+
			`"total_tokens":1100}}}`+"\n\n")
)

// answerOnItsWire answers a stream in the shape of the wire the request came on: Responses or chat completions.
func answerOnItsWire(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/responses") {
		goResponsesAnswer(w, r)

		return
	}

	goChatAnswer(w, r)
}

// Scenario (#2868, test a): Free refuses a combo's request with its 429 FreeUsageLimitError, on chat completions
// (DeepSeek) and on Responses (Muse Ember, which both OpenCode lists serve on Responses alone). The same request
// streams 200 from Go, which serves the client's chat completions on the model's wire; the row says two attempts,
// Go's provider and a cost above 0 where the price book has Go's price. While Free rests, the next call skips it and
// goes to Go at once; once the rest ends, the call starts at Free again.
func TestAComboMovesFromARefusedFreeTargetToGoInTheSameRequest(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name, combo, model, free, goPath string
		priced                           bool
	}{
		{"chat completions", deepSeekCombo, "deepseek-v4.1-flash", "/inference/v1/chat/completions",
			"/openai/v1/chat/completions", true},
		// The price book has no row for Go's muse-ember-1.1 yet: a paid target with no price is unpriced, never 0.
		{"responses", museCombo, "muse-ember-1.1", "/inference/openai/v1/responses", "/openai/v1/responses", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			var freeServes atomic.Bool

			g := newComboGateway(t, func(w http.ResponseWriter, r *http.Request) {
				if freeServes.Load() {
					answerOnItsWire(w, r)

					return
				}

				plain(http.StatusTooManyRequests, freeRefused)(w, r)
			}, answerOnItsWire, c.combo)

			status, _, body := g.call(t, g.key, fmt.Sprintf(askCombo, c.model))
			require.Equal(t, http.StatusOK, status, body)
			assert.Contains(t, body, `"content":"hi"`)
			assert.Equal(t, c.free, g.free.lastPath(t))
			assert.Equal(t, c.goPath, g.goAPI.lastPath(t))

			u := g.lastUsage(t)
			assert.Equal(t, c.model, u.Model)
			assert.Equal(t, 2, u.Attempts)
			assert.Equal(t, "opencode-go", u.Provider)
			assert.Equal(t, c.model, u.UpstreamModel)
			assert.Equal(t, modelgateway.OutcomeOK, u.Outcome)
			assert.Equal(t, modelgateway.CoolingUsageLimit, u.CoolingCode)
			assert.Contains(t, u.MovedOnReason, "HTTP 429 (usage_limit): Rate limit exceeded.")
			if c.priced {
				require.NotNil(t, u.CostMicros)
				assert.Positive(t, *u.CostMicros)
			} else {
				assert.Nil(t, u.CostMicros, "Go's price is not in the book: unpriced, not 0")
			}

			status, _, body = g.call(t, g.key, fmt.Sprintf(askCombo, c.model))
			require.Equal(t, http.StatusOK, status, body)
			assert.Equal(t, 1, g.free.got.calls(), "Free rests: it is skipped")
			assert.Equal(t, 2, g.goAPI.got.calls())
			u = g.lastUsage(t)
			assert.Equal(t, 2, u.Attempts, "the resting target counts as an attempt")
			assert.Equal(t, "opencode-go", u.Provider)

			g.clock.Advance(3 * time.Minute)
			freeServes.Store(true)

			status, _, body = g.call(t, g.key, fmt.Sprintf(askCombo, c.model))
			require.Equal(t, http.StatusOK, status, body)
			assert.Equal(t, 2, g.free.got.calls(), "the rest ended: Free is tried first again")
			assert.Equal(t, 2, g.goAPI.got.calls())
			u = g.lastUsage(t)
			assert.Equal(t, 1, u.Attempts)
			assert.Equal(t, "opencode-free", u.Provider)
		})
	}
}

// Scenario (#2868, test c): a combo named like a free model, ending in -free, whose free target refused, is served by
// its paid Go target. The row is priced at the Go model that served it, not at the book's 0 for the combo's name.
// A paid target the book has no price for is unpriced, not 0.
func TestAFreeNamedComboServedByAPaidTargetIsPricedAtThePaidUpstream(t *testing.T) {
	t.Parallel()

	g := newComboGateway(t, plain(http.StatusTooManyRequests, freeRefused), answerOnItsWire,
		"name: minimax-m3.1-flash-free\ntargets:\n"+
			"  - {provider: opencode-free, model: minimax-m3.1-flash-free}\n"+
			"  - {provider: opencode-go, model: minimax-m3.1-flash}\n",
		"name: muse-ember-1.1-free\ntargets:\n"+
			"  - {provider: opencode-free, model: muse-ember-1.1-free}\n"+
			"  - {provider: opencode-go, model: muse-ember-1.1}\n")

	status, _, body := g.call(t, g.key, fmt.Sprintf(askCombo, "minimax-m3.1-flash-free"))
	require.Equal(t, http.StatusOK, status, body)

	u := g.lastUsage(t)
	assert.Equal(t, "opencode-go", u.Provider)
	require.NotNil(t, u.CostMicros)
	assert.Positive(t, *u.CostMicros)
	assert.Equal(t, "minimax-m3.1-flash", u.PricedModel, "the book's 0 for minimax-m3.1-flash-free is not taken")

	status, _, body = g.call(t, g.key, fmt.Sprintf(askCombo, "muse-ember-1.1-free"))
	require.Equal(t, http.StatusOK, status, body)

	u = g.lastUsage(t)
	assert.Equal(t, "opencode-go", u.Provider)
	assert.Nil(t, u.CostMicros, "a paid target with no price is unpriced, not 0")
}

// Scenario (#2868, D1): a new combo takes a bare name; one with a slash would read as "<provider>/<model>" to a
// worker's wire (profilestore.ModelAPITx), so it is refused. A name the table already holds with a slash stays.
func TestANewComboTakesABareName(t *testing.T) {
	t.Parallel()

	g := newComboGateway(t, plain(http.StatusTooManyRequests, freeRefused), answerOnItsWire)

	_, err := g.svc.ApplyModel(t.Context(), "name: oc/deepseek\ntargets:\n"+
		"  - {provider: opencode-go, model: deepseek-v4.1-flash}\n")
	require.ErrorIs(t, err, modelgateway.ErrInvalid)

	slashedTableModel(t, g.db, "oc/kept", "opencode-go", "deepseek-v4.1-flash")

	_, err = g.svc.ApplyModel(t.Context(), "name: oc/kept\ntargets:\n"+
		"  - {provider: opencode-free, model: deepseek-v4.1-flash-free}\n"+
		"  - {provider: opencode-go, model: deepseek-v4.1-flash}\n")
	require.NoError(t, err, "an existing name with a slash stays valid")
}

// slashedTableModel stores a gateway model's row as one made before #2868 was: a name with a slash, which ApplyModel
// now refuses for a new name.
func slashedTableModel(t *testing.T, db *sql.DB, name, provider, upstream string) {
	t.Helper()

	_, err := db.ExecContext(t.Context(), `
		INSERT INTO gateway_models (name, capability, source, created_at, updated_at) VALUES (?1, 'chat', ?4, 0, 0);
		INSERT INTO gateway_model_targets (model, position, provider, upstream_model) VALUES (?1, 0, ?2, ?3)`,
		name, provider, upstream,
		fmt.Sprintf("name: %s\ntargets: [{provider: %s, model: %s}]\n", name, provider, upstream))
	require.NoError(t, err)
}

// Scenario (#2872): a combo named like a model the book prices is served by a paid target the book has no row for. The
// request is unpriced: the alias's row is another model's price.
func TestAComboIsNotPricedAtItsAliasWhenItsServedModelHasNoRow(t *testing.T) {
	t.Parallel()

	g := newComboGateway(t, plain(http.StatusTooManyRequests, freeRefused), answerOnItsWire,
		"name: deepseek-v4.1-flash\ntargets: [{provider: opencode-go, model: muse-ember-1.1}]\n")

	status, _, body := g.call(t, g.key, fmt.Sprintf(askCombo, "deepseek-v4.1-flash"))
	require.Equal(t, http.StatusOK, status, body)

	u := g.lastUsage(t)
	assert.Equal(t, "muse-ember-1.1", u.UpstreamModel)
	assert.Nil(t, u.CostMicros)
	assert.Empty(t, u.PricedModel)

	m, err := g.svc.GetModel(t.Context(), "deepseek-v4.1-flash")
	require.NoError(t, err)
	r, err := g.svc.Resolve(t.Context(), m)
	require.NoError(t, err)
	assert.Nil(t, r.Price, "the model's settings show no price either")
}

// Scenario (#2872): the owner deletes a combo while its paid target answers. The request is priced as the combo it
// asked for: at the combo's own price, and at none when the target has no row, though the combo's name ends in -free.
func TestAComboDeletedWhileItAnswersIsStillPricedAsACombo(t *testing.T) {
	t.Parallel()

	const target = "\ntargets: [{provider: opencode-go, model: muse-ember-1.1}]\n"

	for _, c := range []struct {
		name, price string
		cost        *int64
	}{
		{"unpriced", "", nil},
		// 1000 tokens in at $1 and 100 out at $10 per million.
		{"its own price", "price: {input: 1, output: 10}\n", new(int64(2000))},
	} {
		for _, wire := range []struct{ name, path, body string }{
			{"chat", "/v1/chat/completions", askCombo},
			{"responses", "/v1/responses", `{"model":%q,"input":[{"role":"user","content":"hi"}],"stream":true}`},
			{"messages", "/v1/messages",
				`{"model":%q,"max_tokens":64,"messages":[{"role":"user","content":"hi"}],"stream":true}`},
			{"in process", "", `{"model":%q,"messages":[{"role":"user","content":"hi"}]}`},
		} {
			t.Run(c.name+"/"+wire.name, func(t *testing.T) {
				t.Parallel()

				var g comboGateway

				g = newComboGateway(t, plain(http.StatusTooManyRequests, freeRefused),
					func(w http.ResponseWriter, r *http.Request) {
						assert.NoError(t, g.svc.DeleteModel(r.Context(), "muse-ember-1.1-free"))
						answerOnItsWire(w, r)
					}, "name: muse-ember-1.1-free"+target+c.price)

				body := fmt.Sprintf(wire.body, "muse-ember-1.1-free")
				if wire.path == "" {
					keys, err := g.svc.ListKeys(t.Context())
					require.NoError(t, err)
					_, err = g.server.Complete(t.Context(), keys[0].ID, []byte(body))
					require.NoError(t, err)
				} else {
					req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, wire.path, strings.NewReader(body))
					req.Header.Set("Authorization", "Bearer "+g.key)
					rec := httptest.NewRecorder()
					g.mux.ServeHTTP(rec, req)
					require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				}

				u := g.lastUsage(t)
				assert.Equal(t, "opencode-go", u.Provider)
				assert.Equal(t, int64(1000), u.Tokens.Prompt)
				assert.Equal(t, c.cost, u.CostMicros)
			})
		}
	}
}

// Scenario (#2872): a new combo's name is the approved one (#2868), ^[a-zA-Z0-9_.-]+$, of at most the 100 characters
// the API takes.
func TestANewCombosNameMayStartWithADotADashOrAnUnderscore(t *testing.T) {
	t.Parallel()

	g := newComboGateway(t, plain(http.StatusTooManyRequests, freeRefused), answerOnItsWire)
	targets := []modelgateway.Target{{Provider: "opencode-go", UpstreamModel: "deepseek-v4.1-flash"}}

	for _, name := range []string{"_fast", ".fast", "-fast", "fast_1.2-x", strings.Repeat("a", 100)} {
		m, err := g.svc.SetTargets(t.Context(), name, targets)
		require.NoError(t, err, name)
		assert.Equal(t, name, m.Name)
	}

	for _, name := range []string{"", ".", "..", "a/b", "a:b", "a b", "é", "a\n", strings.Repeat("a", 101)} {
		_, err := g.svc.SetTargets(t.Context(), name, targets)
		require.ErrorIs(t, err, modelgateway.ErrInvalid, "%q", name)
	}
}

// Scenario (#2872): whatever name a new combo may have, the keys that name a model take it too: an owner's key limited
// to it, a benchmark's, a chat's and a Dispatch's. Each calls the combo.
func TestAComboIsUsableByEveryKeyWhateverItsNameStartsWith(t *testing.T) {
	t.Parallel()

	for i, name := range []string{"_fast", ".fast", "-fast"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			g := newComboGateway(t, plain(http.StatusTooManyRequests, freeRefused), answerOnItsWire)
			_, err := g.svc.SetTargets(ctx, name,
				[]modelgateway.Target{{Provider: "opencode-go", UpstreamModel: "deepseek-v4.1-flash"}})
			require.NoError(t, err)

			chat := fmt.Sprintf("cht_%d", i)
			chatFor(t, g.db, chat, "")

			for kind, add := range map[string]func() (string, error){
				"owner": func() (string, error) {
					_, secret, err := g.svc.AddKey(ctx, "laptop", []string{name}, nil)

					return secret, err
				},
				"benchmark": func() (string, error) {
					_, secret, err := g.svc.AddBenchmarkKey(ctx, "bench", []string{name}, nil)

					return secret, err
				},
				"chat": func() (string, error) {
					_, secret, err := g.svc.AddChatKey(ctx, chat, "", name)

					return secret, err
				},
				"dispatch": func() (string, error) { return g.svc.AddDispatchKey(ctx, "dsp_1", name) },
			} {
				secret, err := add()
				if !assert.NoError(t, err, kind) {
					continue
				}

				status, _, body := g.call(t, secret, fmt.Sprintf(askCombo, name))
				assert.Equal(t, http.StatusOK, status, "%s: %s", kind, body)
			}
		})
	}
}

// Scenario (#2872): a model's YAML names a value once, with an anchor in the part an edit replaces, and uses it in the
// part the edit keeps. The edit is stored, and the kept part keeps its values and its anchor.
func TestAnEditKeepsTheAnchorsTheRestOfTheYAMLUses(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	g := newComboGateway(t, plain(http.StatusTooManyRequests, freeRefused), answerOnItsWire,
		"targets: [{provider: opencode-go, model: &n minimax-m3.1-flash}]\nname: *n\n"+
			"context_window: &w 1000\nmax_output: *w\n")

	m, err := g.svc.SetTargets(ctx, "minimax-m3.1-flash",
		[]modelgateway.Target{{Provider: "opencode-go", UpstreamModel: "deepseek-v4.1-flash"}})
	require.NoError(t, err)
	assert.Equal(t, []modelgateway.Target{{Provider: "opencode-go", UpstreamModel: "deepseek-v4.1-flash"}}, m.Targets)
	assert.Contains(t, m.Source, "name: &n minimax-m3.1-flash")
	assert.Contains(t, m.Source, "context_window: &w 1000")
	assert.Contains(t, m.Source, "max_output: *w")
	assert.Equal(t, int64(1000), *m.Attributes.MaxOutput)

	_, err = g.svc.ApplyModel(ctx, "efforts: [&l high]\nname: *l\n"+
		"targets: [{provider: opencode-go, model: deepseek-v4.1-flash}]\n")
	require.NoError(t, err)

	window := int64(2000)
	m, err = g.svc.SetAttributes(ctx, "high", modelgateway.Attributes{ContextWindow: &window})
	require.NoError(t, err)
	assert.Equal(t, window, *m.Attributes.ContextWindow)
	assert.Contains(t, m.Source, "name: &l high")
	assert.Empty(t, m.Attributes.Efforts)
}

// Scenario (#2872): two edits of one combo overlap, the second stored after the first read the YAML and before it
// writes. Both are kept.
func TestOverlappingEditsOfAComboAreBothKept(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	g := newComboGateway(t, plain(http.StatusTooManyRequests, freeRefused), answerOnItsWire, deepSeekCombo)

	// overlapped is the service with another edit stored once, as the first edit checks its targets.
	overlapped := func(edit func() error) *modelgateway.Service {
		var once atomic.Bool

		return modelgateway.New(g.db, g.clock, platform.NewID,
			func(_ context.Context, name string) (modelgateway.ProviderInfo, error) {
				if once.CompareAndSwap(false, true) {
					if err := edit(); err != nil {
						return modelgateway.ProviderInfo{}, err
					}
				}

				return modelgateway.ProviderInfo{Name: name, Kind: "opencode_go",
					Models: []string{"deepseek-v4.1-flash", "deepseek-v4.1-flash-free", "minimax-m3.1-flash"}}, nil
			}, nil)
	}
	window, output := int64(9000), int64(800)
	goOnly := []modelgateway.Target{{Provider: "opencode-go", UpstreamModel: "deepseek-v4.1-flash"}}

	m, err := overlapped(func() error {
		_, err := g.svc.SetAttributes(ctx, "deepseek-v4.1-flash", modelgateway.Attributes{ContextWindow: &window})

		return err
	}).SetTargets(ctx, "deepseek-v4.1-flash", goOnly)
	require.NoError(t, err)
	assert.Equal(t, goOnly, m.Targets)
	require.NotNil(t, m.Attributes.ContextWindow, "the attributes set meanwhile are kept")
	assert.Equal(t, window, *m.Attributes.ContextWindow)

	other := []modelgateway.Target{{Provider: "opencode-go", UpstreamModel: "minimax-m3.1-flash"}}
	m, err = overlapped(func() error {
		_, err := g.svc.SetTargets(ctx, "deepseek-v4.1-flash", other)

		return err
	}).SetAttributes(ctx, "deepseek-v4.1-flash", modelgateway.Attributes{MaxOutput: &output})
	require.NoError(t, err)
	assert.Equal(t, other, m.Targets, "the targets set meanwhile are kept")
	assert.Equal(t, output, *m.Attributes.MaxOutput)
}
