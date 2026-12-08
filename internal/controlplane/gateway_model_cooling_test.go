package controlplane

import (
	"context"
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

// Scenario (issue #2401, cause 1): the gateway cools a Codex model for every key only when every account that serves
// it rests, and then until the first of them is free. One account at its weekly limit while another serves leaves
// nothing written and the other account answers; with both at their limits the model rests until the earlier reset,
// never the later one.
func TestCodexModelCoolsOnlyWhenEveryAccountRestsUntilTheFirstIsFree(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	clock, logger := platform.SystemClock{}, slog.New(slog.DiscardHandler)
	var nextID atomic.Int64
	newID := func(prefix string) string { return fmt.Sprintf("%s_%03d", prefix, nextID.Add(1)) }
	orch := orchestration.New(db, clock, newID)
	keyring, err := vault.ParseKeyring(keygen(t, "test"), "test")
	require.NoError(t, err)
	secrets := vault.New(db, clock, newID, keyring, nil)

	ids := map[string]string{}
	for _, name := range []string{"limited", "serving"} {
		account, err := orch.SaveAccountLogin(ctx,
			orchestration.AccountLogin{Runtime: "codex", ExternalID: name, Label: name},
			func(string) string { return vault.Ref(name) })
		require.NoError(t, err)
		_, err = secrets.Create(ctx, vault.NewSecret{
			Name: name, Kind: vault.KindOAuthTokenSet,
			Payload: vault.Payload{vault.KeyAccessToken: name, vault.KeyRefreshToken: "renewal"},
		})
		require.NoError(t, err)
		ids[name] = account.ID
	}

	var (
		mu   sync.Mutex
		sent []string
	)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sent = append(sent, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"ok\"}}\n\n")
	}))
	t.Cleanup(backend.Close)

	subs := subscription.New(orch, secrets, clock, logger, &refusalVendor{runtime: "codex"})
	gateway := modelgateway.New(db, clock, newID, gatewayProviders(orch),
		func(context.Context, string) (string, error) { return "", nil })
	_, key, err := gateway.AddKey(ctx, "test", []string{"*"}, nil)
	require.NoError(t, err)
	mux := http.NewServeMux()
	modelgateway.NewServer(gateway, logger, modelgateway.Config{
		Subscriptions: gatewayAccounts{subs: subs}, CodexBaseURL: backend.URL,
	}).Register(mux)

	ask := func() (*httptest.ResponseRecorder, []string) {
		mu.Lock()
		sent = nil
		mu.Unlock()
		body := `{"model":"codex-subscription/` + codexRefusalModel + `","input":"hi","stream":true}`
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/responses", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+key)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		mu.Lock()
		defer mu.Unlock()
		return rec, append([]string(nil), sent...)
	}
	cooling := func() (n int, resetsAt int64) {
		require.NoError(t, db.QueryRowContext(ctx,
			"SELECT count(*), coalesce(max(resets_at), 0) FROM gateway_model_cooling").Scan(&n, &resetsAt))
		return n, resetsAt
	}

	later := clock.Now().Add(50 * time.Hour).Truncate(time.Millisecond)
	require.NoError(t, orch.CoolAccount(ctx, "codex", ids["limited"], later, "usage_limit",
		"The weekly usage window is used up."))

	rec, bearers := ask()
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, []string{"serving"}, bearers, "the account not at its limit serves")
	n, _ := cooling()
	assert.Zero(t, n, "one account's limit does not cool the model for every account")

	earlier := clock.Now().Add(30 * time.Hour).Truncate(time.Millisecond)
	require.NoError(t, orch.CoolAccount(ctx, "codex", ids["serving"], earlier, "usage_limit",
		"The weekly usage window is used up."))

	rec, bearers = ask()
	require.Equal(t, http.StatusTooManyRequests, rec.Code, rec.Body.String())
	assert.Empty(t, bearers)
	n, resetsAt := cooling()
	assert.Equal(t, 1, n)
	assert.Equal(t, earlier.UnixMilli(), resetsAt, "the model is free again when the first account is")
}
