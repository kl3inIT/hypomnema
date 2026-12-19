package modelgateway_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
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
