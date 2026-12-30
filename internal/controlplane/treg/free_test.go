package treg_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/treg"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// fakeTreg records what it is asked and answers by answer.
type fakeTreg struct {
	mu     sync.Mutex
	paths  []string
	tokens []string
}

func serve(t *testing.T, answer http.HandlerFunc) (*fakeTreg, string) {
	t.Helper()

	f := &fakeTreg{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.RequestURI())
		f.tokens = append(f.tokens, r.Header.Get("X-Treg-Token"))
		f.mu.Unlock()
		answer(w, r)
	}))
	t.Cleanup(srv.Close)

	return f, srv.URL
}

func (f *fakeTreg) asked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]string(nil), f.paths...)
}

// The shape GET /orgs/{org_id}/balance answered on 2026-12-30, every value invented.
const balanceBody = `{"org_id":4242,"balance_micro":12500000,"balance_usd":12.5,"promo_grant_micro":1000000,
"signup_credit":"granted","blocks":[{"id":"blk_1","kind":"promo","amount_micro":1000000,"remaining_micro":1000,
"remaining_usd":0.001,"currency":"usd","expires_at":null,"created_at":"2026-01-01T00:00:00Z"}],"holds":[],
"entries":{"limit":20,"offset":0,"withheld":false,"items":[{"id":"ent_1","kind":"spend","amount_micro":-1,
"amount_usd":-0.000001,"block_id":"blk_1","call_id":"call_1","endpoint_id":"a.b.c",
"meta":{"source":"api","user_id":"usr_99","block_kind":"promo"},"created_at":"2026-01-02T00:00:00Z"}]}}`

func orgs(teams string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/orgs" {
			_, _ = w.Write([]byte(teams))

			return
		}

		_, _ = w.Write([]byte(balanceBody))
	}
}

func TestBalanceGivesOnlyTheCreditLeftOfTheKeysTeam(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ teams, path string }{
		"one team": {
			`[{"org_id":4242,"slug":"acme","name":"Acme","role":"owner","active":true,"demo":false,
			"end_users_enabled":false,"tool_count":3,"avatar_url":null}]`, "/orgs/4242/balance",
		},
		"the active one of two": {
			`[{"org_id":1,"active":false},{"org_id":4242,"active":true}]`, "/orgs/4242/balance",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f, url := serve(t, orgs(tc.teams))
			ans, err := treg.New(treg.Config{Token: "trg_1", BaseURL: url}).Balance(t.Context())
			require.NoError(t, err)
			assert.JSONEq(t, `{"balance_usd":12.5}`, ans.Body)
			assert.Equal(t, []string{"/orgs", tc.path}, f.asked())
		})
	}
}

func TestBalanceDoesNotPickATeamSilently(t *testing.T) {
	t.Parallel()

	for _, teams := range []string{
		`[{"org_id":1,"active":false},{"org_id":2,"active":false}]`,
		`[{"org_id":1,"active":true},{"org_id":2,"active":true}]`,
		`[]`,
	} {
		f, url := serve(t, orgs(teams))
		_, err := treg.New(treg.Config{Token: "trg_1", BaseURL: url}).Balance(t.Context())
		require.ErrorIs(t, err, treg.ErrTeam, teams)
		assert.Equal(t, []string{"/orgs"}, f.asked(), teams)
	}
}

func TestOnlyTheFreeSuffixTakesAColon(t *testing.T) {
	t.Parallel()

	f, url := serve(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) })
	c := treg.New(treg.Config{Token: "trg_1", BaseURL: url})

	_, err := c.GetEndpoint(t.Context(), "a.b.c:free")
	require.NoError(t, err)
	_, err = c.Call(t.Context(), treg.CallRequest{Endpoint: "a.b.c:free"})
	require.NoError(t, err)
	_, err = c.SearchCatalog(t.Context(), "ads", 2, true)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"/catalog/endpoints/a.b.c:free", "/call/a.b.c:free", "/catalog/search?free=true&limit=2&q=ads",
	}, f.asked())

	for _, id := range []string{":free", "a:pro", "a:flash", "a:FREE", "a:free:free", "a:b:free", "a:freex", "a%3Afree"} {
		_, err = c.GetEndpoint(t.Context(), id)
		require.ErrorIs(t, err, treg.ErrInvalid, id)
		_, err = c.Call(t.Context(), treg.CallRequest{Endpoint: id})
		require.ErrorIs(t, err, treg.ErrInvalid, id)
	}

	assert.Len(t, f.asked(), 3)
}

// A free call that fails is one request, of the free id: nothing retries it or turns it into the paid one. The
// refusal's shape is superdesigndev/treg 091aae60 src/treg/application/call/sponsored.py admit.
func TestAFailedFreeCallAsksOnceAndNeverPays(t *testing.T) {
	t.Parallel()

	refusal := func(scope string) string {
		return `{"detail":{"error":"sponsored_refused","endpoint_id":"a.b.c","message":"m","limit_scope":"` + scope +
			`","paid_retry":{"endpoint_id":"a.b.c"}}}`
	}

	for name, tc := range map[string]struct {
		status     int
		code, body string
		note       string
	}{
		"team used up":      {429, "sponsored_refused", refusal("team"), "$0 still runs"},
		"endpoint used up":  {429, "sponsored_refused", refusal("endpoint"), "of this tool is used up"},
		"too many at once":  {429, "sponsored_refused", refusal("concurrency"), "not a used-up allowance"},
		"a provider's 429":  {429, "", `{"message":"slow down"}`, ""},
		"an unlabelled 429": {429, "sponsored_refused", `{"detail":{"message":"slow down"}}`, ""},
		"a server error":    {500, "", `{"detail":"boom"}`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f, url := serve(t, func(w http.ResponseWriter, _ *http.Request) {
				if tc.code != "" {
					w.Header().Set("X-Treg-Error-Code", tc.code)
				}

				w.Header().Set("Retry-After", "600")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})

			ans, err := treg.New(treg.Config{Token: "trg_1", BaseURL: url}).
				Call(t.Context(), treg.CallRequest{Endpoint: "a.b.c:free"})
			require.NoError(t, err)
			assert.Equal(t, []string{"/call/a.b.c:free"}, f.asked())
			assert.Equal(t, tc.status, ans.Status)
			assert.Equal(t, tc.body, ans.Body, "treg's own message")

			if tc.note == "" {
				assert.Empty(t, ans.Note)
			} else {
				assert.Contains(t, ans.Note, tc.note)
			}

			if tc.status == http.StatusTooManyRequests {
				assert.Equal(t, 600, ans.RetryAfterS)
			}
		})
	}
}

func realVault(t *testing.T) *vault.Service {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	entry, err := vault.GenerateKey("k1")
	require.NoError(t, err)
	keys, err := vault.ParseKeyring(entry, "k1")
	require.NoError(t, err)

	return vault.New(db, platform.SystemClock{}, platform.NewID, keys, nil)
}

func TestTheVaultsKeyTakesEffectWithoutARestart(t *testing.T) {
	t.Parallel()

	secrets := realVault(t)
	f, url := serve(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) })
	c := treg.New(treg.Config{Secrets: secrets, BaseURL: url})
	ctx := t.Context()
	search := func() error {
		_, err := c.SearchCatalog(ctx, "ads", 1, false)

		return err
	}

	assert.False(t, c.Enabled(ctx))
	require.ErrorIs(t, search(), treg.ErrInvalid)

	_, err := secrets.Create(ctx, vault.NewSecret{
		Name: treg.KeySecret, Kind: vault.KindGeneric, Payload: vault.Payload{vault.KeyValue: "trg_first"},
	})
	require.NoError(t, err)
	assert.True(t, c.Enabled(ctx))
	require.NoError(t, search())

	_, err = secrets.Rotate(ctx, treg.KeySecret, vault.Payload{vault.KeyValue: "trg_second"})
	require.NoError(t, err)
	require.NoError(t, search())

	// The environment's key wins over the vault's.
	_, err = treg.New(treg.Config{Token: "trg_env", Secrets: secrets, BaseURL: url}).SearchCatalog(ctx, "ads", 1, false)
	require.NoError(t, err)

	require.NoError(t, secrets.Delete(ctx, treg.KeySecret))
	assert.False(t, c.Enabled(ctx))
	require.ErrorIs(t, search(), treg.ErrInvalid)

	assert.Equal(t, []string{"trg_first", "trg_second", "trg_env"}, f.tokens)
}

type brokenVault struct{ get, open error }

func (b brokenVault) Get(context.Context, string) (vault.Secret, error) {
	return vault.Secret{Kind: vault.KindGeneric}, b.get
}

func (b brokenVault) Open(context.Context, string) (vault.Opened, error) {
	return vault.Opened{}, b.open
}

func TestAVaultThatCannotBeReadCallsNothing(t *testing.T) {
	t.Parallel()

	f, url := serve(t, func(http.ResponseWriter, *http.Request) {})

	unlisted := brokenVault{get: errors.New("database is locked")}
	assert.False(t, treg.New(treg.Config{Secrets: unlisted, BaseURL: url}).Enabled(t.Context()))

	c := treg.New(treg.Config{Secrets: brokenVault{open: errors.New("opening failed")}, BaseURL: url})
	_, err := c.Call(t.Context(), treg.CallRequest{Endpoint: "a.b.c"})
	require.ErrorContains(t, err, "opening failed")
	assert.Empty(t, f.asked())
}

func TestTheKeyIsScrubbedFromEveryAnswerAndError(t *testing.T) {
	t.Parallel()

	const key = "trg_se+cr/et"

	secrets := realVault(t)
	_, err := secrets.Create(t.Context(), vault.NewSecret{
		Name: treg.KeySecret, Kind: vault.KindGeneric, Payload: vault.Payload{vault.KeyValue: key},
	})
	require.NoError(t, err)

	_, address := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/call/a.redirect" {
			http.Redirect(w, r, "https://example.com/?k="+key, http.StatusFound)

			return
		}

		echo, err := json.Marshal(map[string]string{"raw": key, "query": url.QueryEscape(key)})
		assert.NoError(t, err)
		w.Header().Set("Content-Type", "application/json; k="+key)
		_, _ = w.Write(echo)
	})
	c := treg.New(treg.Config{Secrets: secrets, BaseURL: address})

	ans, err := c.Call(t.Context(), treg.CallRequest{Endpoint: "a.echo"})
	require.NoError(t, err)

	raw, err := json.Marshal(ans)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "cr/et")
	assert.NotContains(t, string(raw), "cr%2Fet")

	_, err = c.Call(t.Context(), treg.CallRequest{Endpoint: "a.redirect"})
	require.ErrorContains(t, err, "redirect")
	assert.NotContains(t, err.Error(), "cr/et")
}

// A routed free call that stops part way answers 200 with a miss: the shapes are superdesigndev/treg 091aae60
// tests/test_sponsored_routed.py (a limit met after a miss, a dearer child, a miss every provider gave).
func TestARoutedMissThatStoppedPartWaySaysSo(t *testing.T) {
	t.Parallel()

	miss := func(extra string) string {
		return `{"output":{},"raw":null,"_treg":{"served_by":null,"outcome":"miss","charged_micro":0` + extra + `}}`
	}

	for name, tc := range map[string]struct {
		endpoint, stopped, body string
		note                    []string
		retry                   int
	}{
		"team used up": {
			"treg.people.email.verify:free", "free_call_limit",
			miss(`,"limit_scope":"team","retry_after_s":60,"message":"Unavailable."`),
			[]string{"not a full search", "allowance is used up", "$0 still runs"}, 60,
		},
		"endpoint used up": {
			"treg.people.email.verify:free", "free_call_limit",
			miss(`,"limit_scope":"endpoint","retry_after_s":60`),
			[]string{"not a full search", "of this tool is used up"}, 60,
		},
		"a provider only busy": {
			"treg.people.email.verify:free", "free_call_limit",
			miss(`,"limit_scope":"concurrency","retry_after_s":60`),
			[]string{"not a full search", "not a used-up allowance"}, 60,
		},
		"an unlabelled stop": {
			"treg.people.email.verify:free", "free_call_limit", miss(`,"message":"Unavailable."`),
			[]string{"not a full search"}, 0,
		},
		"a dearer provider": {
			"treg.people.email.verify:free", "free_call_max", miss(""),
			[]string{"not a full search", "costs more than a free call covers"}, 0,
		},
		"every provider asked": {"treg.people.email.verify:free", "", miss(""), nil, 0},
		// Only a route stops early: a provider's own copy of the header is not treg's word.
		"a relayed header": {"tomba.people.email.verify:free", "free_call_limit", `{}`, nil, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, url := serve(t, func(w http.ResponseWriter, _ *http.Request) {
				if tc.stopped != "" {
					w.Header().Set("X-Treg-Route-Stopped", tc.stopped)
				}

				_, _ = w.Write([]byte(tc.body))
			})

			ans, err := treg.New(treg.Config{Token: "trg_1", BaseURL: url}).
				Call(t.Context(), treg.CallRequest{Endpoint: tc.endpoint})
			require.NoError(t, err)
			assert.Equal(t, tc.body, ans.Body)
			assert.Equal(t, tc.retry, ans.RetryAfterS)

			if tc.note == nil {
				assert.Empty(t, ans.Note)
			}

			for _, part := range tc.note {
				assert.Contains(t, ans.Note, part)
			}

			if !strings.Contains(tc.body, `"team"`) && !strings.Contains(tc.body, `"endpoint"`) {
				assert.NotContains(t, ans.Note, "allowance is used up")
			}
		})
	}
}

// On a reused HTTP/1.1 connection net/http sends a GET again by itself when the server closes it before answering;
// a free call still reaches treg once.
func TestAFreeGETIsSentOnceEvenWhenItsConnectionDrops(t *testing.T) {
	t.Parallel()

	f, url := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/call/a.b.c:free" {
			conn, _, err := http.NewResponseController(w).Hijack()
			assert.NoError(t, err)
			assert.NoError(t, conn.Close())

			return
		}

		_, _ = w.Write([]byte(`{}`))
	})
	c := treg.New(treg.Config{Token: "trg_1", BaseURL: url})

	_, err := c.SearchCatalog(t.Context(), "ads", 1, true)
	require.NoError(t, err)
	_, err = c.Call(t.Context(), treg.CallRequest{Endpoint: "a.b.c:free"})
	require.Error(t, err)
	assert.Equal(t, []string{"/catalog/search?free=true&limit=1&q=ads", "/call/a.b.c:free"}, f.asked())
}
