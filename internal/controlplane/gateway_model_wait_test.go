package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// readingCodex is a Codex vendor whose limits call answers, for each account's access token, the windows set last.
type readingCodex struct {
	*refusalVendor
	mu       sync.Mutex
	readings map[string][]subscription.Window
}

func (v *readingCodex) Limits(_ context.Context, token subscription.Token) ([]subscription.Window, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.readings[token.AccessToken], nil
}

// LimitsInHeaders reads an answer's headers as Codex's vendor does.
func (*readingCodex) LimitsInHeaders(h http.Header) []subscription.Window {
	return (&subscription.Codex{}).LimitsInHeaders(h)
}

func (v *readingCodex) set(account string, windows ...subscription.Window) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.readings[account] = windows
}

// codexWaitWorld is a gateway with Codex accounts, each signed in here with its name as its access token, a vendor
// whose limits each test sets, and a backend that answers every request.
type codexWaitWorld struct {
	t *testing.T
	// waits is the gateway's stored model-wide waits, by model, as the scheduler reads them.
	waits func() map[string]int64
	// freedAt is when an account was last marked able to serve again, 0 if never.
	freedAt func(name string) int64
	exec    func(query string, args ...any)
	clock   platform.Clock
	orch    *orchestration.Service
	subs    *subscription.Service
	vendor  *readingCodex
	mux     *http.ServeMux
	key     string
	ids     map[string]string
	mu      sync.Mutex
	bearers []string
	// answered is the headers the backend sets on its answers.
	answered http.Header
}

func newCodexWaitWorld(t *testing.T, names ...string) *codexWaitWorld {
	t.Helper()
	ctx := t.Context()
	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	w := &codexWaitWorld{t: t, clock: platform.SystemClock{}, ids: map[string]string{}}
	w.exec = func(query string, args ...any) {
		_, err := db.ExecContext(ctx, query, args...)
		require.NoError(t, err)
	}
	w.waits = func() map[string]int64 {
		rows, err := db.QueryContext(ctx, "SELECT model, resets_at FROM gateway_model_cooling")
		require.NoError(t, err)
		defer rows.Close() //nolint:errcheck // read only
		out := map[string]int64{}
		for rows.Next() {
			var model string
			var resets int64
			require.NoError(t, rows.Scan(&model, &resets))
			out[model] = resets
		}
		require.NoError(t, rows.Err())
		return out
	}
	w.freedAt = func(name string) int64 {
		var at int64
		require.NoError(t, db.QueryRowContext(ctx, "SELECT coalesce(freed_at, 0) FROM accounts WHERE id = ?",
			w.ids[name]).Scan(&at))
		return at
	}
	logger := slog.New(slog.DiscardHandler)
	var nextID atomic.Int64
	newID := func(prefix string) string { return fmt.Sprintf("%s_%03d", prefix, nextID.Add(1)) }
	w.orch = orchestration.New(db, w.clock, newID)
	keyring, err := vault.ParseKeyring(keygen(t, "test"), "test")
	require.NoError(t, err)
	secrets := vault.New(db, w.clock, newID, keyring, nil)
	for _, name := range names {
		account, err := w.orch.SaveAccountLogin(ctx,
			orchestration.AccountLogin{Runtime: "codex", ExternalID: name, Label: name},
			func(string) string { return vault.Ref(name) })
		require.NoError(t, err)
		_, err = secrets.Create(ctx, vault.NewSecret{
			Name: name, Kind: vault.KindOAuthTokenSet,
			Payload: vault.Payload{vault.KeyAccessToken: name, vault.KeyRefreshToken: "renewal"},
		})
		require.NoError(t, err)
		w.ids[name] = account.ID
	}

	backend := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		w.bearers = append(w.bearers, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		for k, v := range w.answered {
			rw.Header()[k] = v
		}
		w.mu.Unlock()
		rw.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(rw, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"ok\"}}\n\n")
	}))
	t.Cleanup(backend.Close)

	w.vendor = &readingCodex{refusalVendor: &refusalVendor{runtime: "codex"}, readings: map[string][]subscription.Window{}}
	w.subs = subscription.New(w.orch, secrets, w.clock, logger, w.vendor)
	gateway := modelgateway.New(db, w.clock, newID, gatewayProviders(w.orch),
		func(context.Context, string) (string, error) { return "", nil }).
		WithModelServed(gatewayModelServed(w.orch, logger))
	_, w.key, err = gateway.AddKey(ctx, "test", []string{"*"}, nil)
	require.NoError(t, err)
	w.mux = http.NewServeMux()
	modelgateway.NewServer(gateway, logger, modelgateway.Config{
		Subscriptions: gatewayAccounts{subs: w.subs}, CodexBaseURL: backend.URL,
	}).Register(w.mux)

	return w
}

// ask sends one Codex request and returns its answer and the accounts it was sent under.
func (w *codexWaitWorld) ask() (*httptest.ResponseRecorder, []string) {
	w.t.Helper()
	w.mu.Lock()
	w.bearers = nil
	w.mu.Unlock()
	body := `{"model":"codex-subscription/` + codexRefusalModel + `","input":"hi","stream":true}`
	req := httptest.NewRequestWithContext(w.t.Context(), http.MethodPost, "/v1/responses", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+w.key)
	rec := httptest.NewRecorder()
	w.mux.ServeHTTP(rec, req)
	w.mu.Lock()
	defer w.mu.Unlock()
	return rec, append([]string(nil), w.bearers...)
}

func (w *codexWaitWorld) read(name string) {
	w.t.Helper()
	_, err := w.subs.Limits(w.t.Context(), w.ids[name], true)
	require.NoError(w.t, err)
}

func week(used float64, resets time.Time) subscription.Window {
	return subscription.Window{Name: subscription.WindowWeek, UsedPercent: used, ResetsAt: resets}
}

func fiveHours(used float64, resets time.Time) subscription.Window {
	return subscription.Window{Name: subscription.WindowFiveHours, UsedPercent: used, ResetsAt: resets}
}

// Scenario (issue #2401, row 1, seen on zm on 2026-12-08): every Codex account is blocked, one resting on a usage
// limit until two days from now and another whose weekly window reads 100 %, so the gateway writes that the model is
// free again at the earlier reset. Then the second account's weekly quota comes back early: its next reading shows
// every window below 100 %. The model-wide wait ends with that reading, and the next request is served by it.
func TestAModelWideWaitEndsWhenAnAccountReadsUsableAgain(t *testing.T) {
	t.Parallel()

	w := newCodexWaitWorld(t, "chatgpt", "account-b")
	ctx := t.Context()
	limited := w.clock.Now().Add(50 * time.Hour).Truncate(time.Millisecond)
	require.NoError(t, w.orch.CoolAccount(ctx, "codex", w.ids["chatgpt"], limited, "usage_limit",
		"The weekly usage window is used up."))
	w.vendor.set("account-b", fiveHours(0, w.clock.Now().Add(5*time.Hour)), week(100, w.clock.Now().Add(100*time.Hour)))
	w.read("account-b")

	rec, bearers := w.ask()
	require.Equal(t, http.StatusTooManyRequests, rec.Code, rec.Body.String())
	assert.Empty(t, bearers)
	model := "codex-subscription/" + codexRefusalModel
	require.Equal(t, map[string]int64{model: limited.UnixMilli()}, w.waits(), "the earliest reset of every account")

	w.vendor.set("account-b", fiveHours(0, w.clock.Now().Add(5*time.Hour)), week(0, w.clock.Now().Add(170*time.Hour)))
	w.read("account-b")
	assert.Empty(t, w.waits(), "an account serving the model is usable again")

	rec, bearers = w.ask()
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, []string{"account-b"}, bearers)
}

// Scenario (issue #2401, row 1): a request on a model that the gateway had written as resting on every account is
// answered: an account serves it, so the wait written before the request ends with its answer.
func TestAModelWideWaitEndsWhenARequestOnTheModelSucceeds(t *testing.T) {
	t.Parallel()

	w := newCodexWaitWorld(t, "serving")
	model := "codex-subscription/" + codexRefusalModel
	before := w.clock.Now().Add(-time.Minute).UnixMilli()
	w.exec(`INSERT INTO gateway_model_cooling (route, model, observed_at, resets_at)
		VALUES ('/v1/responses', ?, ?, ?), ('/v1/chat/completions', ?, ?, ?)`,
		model, before, w.clock.Now().Add(48*time.Hour).UnixMilli(),
		model, before, w.clock.Now().Add(48*time.Hour).UnixMilli())

	rec, bearers := w.ask()
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, []string{"serving"}, bearers)
	assert.Empty(t, w.waits(), "the model answered: no account-wide wait stands for it on any route")
	assert.NotZero(t, w.freedAt("serving"), "the account that served it is able to serve again for the scheduler too")
}

// Scenario (issue #2401, row 4): a reading shows a Codex account's weekly window used up until its reset. The rest is
// the store's, not only the page's: the scheduler's view of the accounts and `accounts list`, which read the store, show
// it until that reset, with the window it comes from. Its quota back, the rest ends there too.
func TestARestReadFromTheLimitsIsTheStoresRest(t *testing.T) {
	t.Parallel()

	w := newCodexWaitWorld(t, "weekly")
	ctx := t.Context()
	resets := w.clock.Now().Add(100 * time.Hour).Truncate(time.Second)
	w.vendor.set("weekly", fiveHours(10, w.clock.Now().Add(5*time.Hour)), week(100, resets))
	w.read("weekly")

	rest, cooling, err := w.orch.AccountCooldown(ctx, "codex", w.ids["weekly"])
	require.NoError(t, err)
	require.True(t, cooling, "the scheduler and the CLI read the rest from the store")
	assert.Equal(t, resets.UnixMilli(), rest.Until.UnixMilli())
	assert.Equal(t, "usage_limit", rest.Code)
	assert.Equal(t, "The weekly usage window is used up.", rest.Reason, "which window it comes from")

	listed, err := w.orch.ListAccounts(ctx)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	require.NotNil(t, listed[0].CoolingUntil)
	assert.Equal(t, resets.UnixMilli(), listed[0].CoolingUntil.UnixMilli())

	page, err := w.subs.Get(ctx, w.ids["weekly"])
	require.NoError(t, err)
	require.NotNil(t, page.CoolingUntil)
	assert.Equal(t, listed[0].CoolingUntil.UnixMilli(), page.CoolingUntil.UnixMilli(),
		"the page and the store say the same rest")
	assert.Equal(t, rest.Reason, page.CoolingReason)

	w.vendor.set("weekly", fiveHours(10, w.clock.Now().Add(5*time.Hour)), week(0, w.clock.Now().Add(170*time.Hour)))
	w.read("weekly")
	_, cooling, err = w.orch.AccountCooldown(ctx, "codex", w.ids["weekly"])
	require.NoError(t, err)
	assert.False(t, cooling, "the quota is back")
}

// Scenario (issue #2401, row 4, anhpham on zm): no one reads the limits; an answer the gateway serves under a Codex
// account says in its headers that the weekly window is used up. That is the account's rest in the store, as a limits
// reading's is: the scheduler and `accounts list` see it, with its window, as the gateway refuses the next request.
func TestARestHeardOnAnAnswerIsTheStoresRest(t *testing.T) {
	t.Parallel()

	w := newCodexWaitWorld(t, "anhpham")
	ctx := t.Context()
	resets := w.clock.Now().Add(100 * time.Hour).Truncate(time.Second).UTC()
	w.mu.Lock()
	w.answered = http.Header{
		"X-Codex-Secondary-Used-Percent":   {"100"},
		"X-Codex-Secondary-Window-Minutes": {"10080"},
		"X-Codex-Secondary-Reset-At":       {fmt.Sprint(resets.Unix())},
	}
	w.mu.Unlock()

	rec, bearers := w.ask()
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, []string{"anhpham"}, bearers)

	rest, cooling, err := w.orch.AccountCooldown(ctx, "codex", w.ids["anhpham"])
	require.NoError(t, err)
	require.True(t, cooling, "the scheduler and the CLI read the rest from the store")
	assert.Equal(t, resets, rest.Until.UTC())
	assert.Equal(t, "usage_limit", rest.Code)
	assert.Equal(t, "The weekly usage window is used up.", rest.Reason)

	listed, err := w.orch.ListAccounts(ctx)
	require.NoError(t, err)
	require.Len(t, listed, 1)
	require.NotNil(t, listed[0].CoolingUntil)
	assert.Equal(t, resets, listed[0].CoolingUntil.UTC())

	rec, bearers = w.ask()
	require.Equal(t, http.StatusTooManyRequests, rec.Code, rec.Body.String())
	assert.Empty(t, bearers)
}

// Scenario (issue #2401, row 4): the control plane restarts with a Codex account's weekly window stored at 100 % until
// its reset. The rest it restores is the store's too, so the scheduler and `accounts list` do not take the account as
// usable while the gateway refuses it.
func TestARestRestoredAtStartIsTheStoresRest(t *testing.T) {
	t.Parallel()

	w := newCodexWaitWorld(t, "anhpham")
	ctx := t.Context()
	resets := w.clock.Now().Add(100 * time.Hour).Truncate(time.Second).UTC()
	w.subs.LoadLimitHistory(ctx, func(context.Context) ([]subscription.LimitReading, error) {
		return []subscription.LimitReading{
			{AccountID: w.ids["anhpham"], WindowName: subscription.WindowFiveHours, UsedPercent: 20,
				ResetsAt: w.clock.Now().Add(time.Hour), ReadAt: w.clock.Now().Add(-time.Minute)},
			{AccountID: w.ids["anhpham"], WindowName: subscription.WindowWeek, UsedPercent: 100,
				ResetsAt: resets, ReadAt: w.clock.Now().Add(-time.Minute)},
		}, nil
	})

	rest, cooling, err := w.orch.AccountCooldown(ctx, "codex", w.ids["anhpham"])
	require.NoError(t, err)
	require.True(t, cooling, "the scheduler and the CLI read the rest from the store")
	assert.Equal(t, resets, rest.Until.UTC())
	assert.Equal(t, "The weekly usage window is used up.", rest.Reason)
}

// Scenario (issue #2666, second case): one Codex account rests on its 5-hour window for two hours; the other does not
// rest, but its access token is due and the token endpoint does not answer its refresh this once. Without a token its
// list of models cannot be read either when it was never read. Either way the pick leaves it out and the request is
// refused, yet an account of the runtime is free now: the gateway must not write a model-wide wait until the resting
// account's reset, which holds every Task on the model for two hours.
func TestAPassedOverAccountThatDoesNotRestWritesNoModelWideWait(t *testing.T) {
	t.Parallel()
	for _, listKnown := range []bool{false, true} {
		t.Run(fmt.Sprint("its list known: ", listKnown), func(t *testing.T) {
			t.Parallel()
			w := newCodexWaitWorld(t, "resting", "free")
			ctx := t.Context()
			resets := w.clock.Now().Add(2 * time.Hour).Truncate(time.Second)
			require.NoError(t, w.orch.CoolAccount(ctx, "codex", w.ids["resting"], resets, "usage_limit",
				"The 5-hour usage window is used up."))
			if listKnown {
				rec, bearers := w.ask()
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				require.Equal(t, []string{"free"}, bearers)
			}
			w.exec(`UPDATE secret_versions SET access_token_expires_at = ?
				WHERE secret_id = (SELECT id FROM secrets WHERE name = 'free')`, w.clock.Now().Add(time.Second).UnixMilli())
			w.vendor.err = errors.New("the token endpoint answered 503")

			rec, bearers := w.ask()
			require.Equal(t, http.StatusTooManyRequests, rec.Code, rec.Body.String())
			assert.Empty(t, bearers)
			assert.Empty(t, w.waits(), "the account that does not rest may serve the model now")
		})
	}
}
