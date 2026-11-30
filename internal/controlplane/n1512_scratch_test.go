package controlplane

// Scratch for issue #1512 Part 1.3 (never for main): the queries one GET /accounts, one GET /gateway/models and one
// gateway call make, at several sizes. Run with HYP_QUERY_LOG=<file> N1512=1.

import (
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

type n1512Size struct {
	name             string
	claude, codex    int // active accounts
	disabled         int
	modelsPer        int // models of each of the five providers
	usage, dispatchN int
	cooling          bool
}

func TestN1512QueryCounts(t *testing.T) {
	if os.Getenv("N1512") == "" {
		t.Skip("N1512=1")
	}

	sizes := []n1512Size{
		{name: "small", claude: 2, codex: 1, disabled: 1, modelsPer: 4, usage: 1000, dispatchN: 100},
		{name: "small+wait", claude: 2, codex: 1, disabled: 1, modelsPer: 4, usage: 1000, dispatchN: 100, cooling: true},
		{name: "zm", claude: 12, codex: 3, disabled: 9, modelsPer: 16, usage: 131334, dispatchN: 3270},
		{name: "zm+wait", claude: 12, codex: 3, disabled: 9, modelsPer: 16, usage: 131334, dispatchN: 3270, cooling: true},
		{name: "2xzm+wait", claude: 24, codex: 6, disabled: 18, modelsPer: 32, usage: 131334, dispatchN: 3270, cooling: true},
	}
	for _, size := range sizes {
		t.Run(size.name, func(t *testing.T) { n1512Measure(t, size) })
	}
}

func n1512Measure(t *testing.T, size n1512Size) {
	ctx := t.Context()
	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	clock, logger := platform.SystemClock{}, slog.New(slog.DiscardHandler)
	var nextID atomic.Int64
	newID := func(prefix string) string { return fmt.Sprintf("%s_%06d", prefix, nextID.Add(1)) }
	orch := orchestration.New(db, clock, newID)
	keyring, err := vault.ParseKeyring(keygen(t, "test"), "test")
	require.NoError(t, err)
	secrets := vault.New(db, clock, newID, keyring, nil)

	// Every vendor call ends at once, refused.
	stub := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/messages" {
			rw.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(rw, `{"id":"msg_1","type":"message","role":"assistant","model":"m",`+
				`"content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn",`+
				`"usage":{"input_tokens":3,"output_tokens":1}}`)

			return
		}
		rw.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(stub.Close)

	providers := map[string]string{
		"claude-subscription": "claude_subscription", "codex-subscription": "codex_subscription",
		"antigravity-subscription": "antigravity_subscription", "opencode-go": "opencode_go",
		"opencode-zen": "opencode_zen",
	}
	for name, kind := range providers {
		var models []string
		if old, err := orch.Profiles().GetProvider(ctx, name); err == nil {
			models = append(models, old.Models...)
		}
		for i := range size.modelsPer {
			models = append(models, fmt.Sprintf("model-%02d", i))
		}
		_, err := orch.Profiles().ApplyProvider(ctx, name, "name: "+name+"\nkind: "+kind+"\nmodels: ["+
			strings.Join(models, ", ")+"]\n")
		require.NoError(t, err)
	}

	add := func(runtime, name string, active bool) {
		a, err := orch.SaveAccountLogin(ctx, orchestration.AccountLogin{Runtime: runtime, ExternalID: name, Label: name},
			func(string) string { return vault.Ref(name) })
		require.NoError(t, err)
		_, err = secrets.Create(ctx, vault.NewSecret{
			Name: name, Kind: vault.KindOAuthTokenSet,
			Payload:              vault.Payload{vault.KeyAccessToken: name, vault.KeyRefreshToken: "renewal"},
			AccessTokenExpiresAt: time.Now().Add(365 * 24 * time.Hour),
		})
		require.NoError(t, err)
		if !active {
			require.NoError(t, orch.DisableAccount(ctx, a.ID))
		}
	}
	for i := range size.claude {
		add("claude", fmt.Sprintf("claude-%02d", i), true)
	}
	for i := range size.codex {
		add("codex", fmt.Sprintf("codex-%02d", i), true)
	}
	for i := range size.disabled {
		add("codex", fmt.Sprintf("off-%02d", i), false)
	}
	add("opencode_go", "go-01", true)
	add("antigravity", "ag-01", false)

	n1512Seed(t, db, size)

	subs := subscription.New(orch, secrets, clock, logger,
		subscription.NewCodex(stub.URL, clock),
		subscription.NewAntigravity(subscription.AntigravityOptions{
			TokenURL: stub.URL, UserInfoURL: stub.URL, AuthURL: stub.URL, CodeAssistHosts: []string{stub.URL},
			ManifestURL: stub.URL,
		}, clock),
		subscription.NewClaude(subscription.ClaudeOptions{AuthBase: stub.URL, TokenBase: stub.URL, ProfileBase: stub.URL}, clock),
		subscription.NewOpenCodeGo(stub.URL, clock), subscription.NewOpenCodeZen(stub.URL, clock))
	gateway := modelgateway.New(db, clock, newID, gatewayProviders(orch), gatewaySecrets(secrets)).
		WithKeyVault(secrets).WithProviderList(gatewayProviderList(orch)).
		WithServedLimits(gatewayServedLimits(subs)).WithServedWire(gatewayServedWire(subs)).
		WithServedFree(gatewayServedFree(subs))

	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	mux := http.NewServeMux()
	api := clientapi.New(orch, logger, stop).WithAccounts(subs).WithGatewayModels(gateway).WithGatewayKeys(gateway)
	require.NoError(t, api.Register(mux))
	modelgateway.NewServer(gateway, logger, modelgateway.Config{
		Subscriptions: gatewayAccounts{subs: subs}, ClaudeBaseURL: stub.URL, CodexBaseURL: stub.URL,
	}).Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	_, owner, err := orch.AddToken(ctx, "owner", bearertoken.Owner)
	require.NoError(t, err)
	_, key, err := gateway.AddKey(ctx, "laptop", nil, nil)
	require.NoError(t, err)

	call := func(method, path, auth, body string) int {
		req, err := http.NewRequestWithContext(ctx, method, srv.URL+path, strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+auth)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("anthropic-version", "2023-06-01")
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()

		return resp.StatusCode
	}

	msg := `{"model":"claude-subscription/model-00","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`
	flows := []struct{ name, method, path, auth, body string }{
		{"GET /accounts", http.MethodGet, "/api/v1/accounts", owner, ""},
		{"GET /gateway/models", http.MethodGet, "/api/v1/gateway/models", owner, ""},
		{"POST /v1/messages (gateway)", http.MethodPost, "/v1/messages", key, msg},
		{"POST /v1/responses (gateway, codex; vendor answers 503)", http.MethodPost, "/v1/responses", key,
			`{"model":"codex-subscription/model-00","input":"hi"}`},
	}

	// Warm: first reads of the vendors' lists start in the background.
	for _, f := range flows {
		call(f.method, f.path, f.auth, f.body)
	}
	time.Sleep(500 * time.Millisecond)

	for _, f := range flows {
		var durs []time.Duration
		var counts map[string]int
		var micros map[string]int64
		for range 7 {
			sqlite.ScratchTake()
			begin := time.Now()
			code := call(f.method, f.path, f.auth, f.body)
			durs = append(durs, time.Since(begin))
			counts, micros = sqlite.ScratchTake()
			if !strings.Contains(f.name, "codex") {
				require.Equal(t, 200, code, f.name)
			}
		}
		slices.Sort(durs)
		total := 0
		for _, n := range counts {
			total += n
		}
		names := slices.Collect(maps.Keys(counts))
		sort.Slice(names, func(i, j int) bool { return micros[names[i]] > micros[names[j]] })
		var top []string
		for _, n := range names[:min(6, len(names))] {
			top = append(top, fmt.Sprintf("%s×%d=%.1fms", n, counts[n], float64(micros[n])/1000))
		}
		t.Logf("N1512 size=%s accounts=%d models=%d usage=%d dispatches=%d wait=%v | %s: queries=%d median=%v max=%v | %s",
			size.name, size.claude+size.codex+size.disabled+2, 5*size.modelsPer, size.usage, size.dispatchN,
			size.cooling, f.name, total, durs[len(durs)/2].Round(time.Microsecond),
			durs[len(durs)-1].Round(time.Microsecond), strings.Join(top, " "))
	}
}

// n1512Seed writes the large tables with a spread like zm's: gateway_usage over 2,934 keys and 45 models, dispatches
// mostly settled over 15 models, 2,904 of the keys a Dispatch's.
func n1512Seed(t *testing.T, db *sql.DB, size n1512Size) {
	t.Helper()

	ctx := t.Context()
	now := time.Now().UnixMilli()
	day := int64(24 * time.Hour / time.Millisecond)
	stmts := []string{
		"PRAGMA foreign_keys=OFF",
		fmt.Sprintf(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < %d)
INSERT INTO dispatches (id, task_id, conversation_id, node_id, status, failure_class, created_at, updated_at, model)
SELECT printf('seedd_%%06d', i), printf('tsk_%%06d', i), printf('cnv_%%06d', i), 'nod_1',
  CASE WHEN i %% 233 = 0 THEN 'running' WHEN i %% 2 = 0 THEN 'failed' ELSE 'succeeded' END,
  CASE WHEN i %% 233 = 0 THEN NULL WHEN i %% 2 = 0 THEN 'worker_error' ELSE NULL END,
  %d - (%d - i) * 300000, %d - (%d - i) * 300000, printf('codex-subscription/model-%%02d', i %% 15) FROM n`,
			size.dispatchN, now, size.dispatchN, now, size.dispatchN),
		fmt.Sprintf(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 2934)
INSERT INTO gateway_keys (id, name, key_hash, models, created_at, dispatch_id)
SELECT printf('seedk_%%06d', i), printf('k%%06d', i), printf('h%%06d', i), '["*"]', %d - i * 60000,
  CASE WHEN i <= 2904 THEN printf('seedd_%%06d', 1 + (i %% %d)) END FROM n`, now, size.dispatchN),
		fmt.Sprintf(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < %d)
INSERT INTO gateway_usage (id, key_id, model, provider, upstream_model, stream, attempts, outcome, status,
  duration_ms, created_at)
SELECT printf('seedu_%%07d', i), printf('seedk_%%06d', 1 + (i * 7919) %% 2934), printf('codex-subscription/model-%%02d', i %% 45),
  'codex-subscription', printf('model-%%02d', i %% 45), 1, 1, CASE WHEN i %% 100 = 0 THEN 'upstream_error' ELSE 'ok' END,
  200, 1000, %d - (%d - i) * 20000 FROM n`, size.usage, now, size.usage),
		"PRAGMA foreign_keys=ON",
	}
	if size.cooling {
		stmts = append(stmts, fmt.Sprintf(`INSERT INTO gateway_model_cooling (route, model, observed_at, resets_at)
VALUES ('codex-subscription', 'model-03', %d, %d)`, now-day/24, now+day))
	}
	for _, q := range stmts {
		_, err := db.ExecContext(ctx, q)
		require.NoError(t, err, q)
	}
	_ = day
}
