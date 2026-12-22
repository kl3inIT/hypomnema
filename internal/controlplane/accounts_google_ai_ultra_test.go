package controlplane

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

const ultraCLIClientID = "cli-test.apps.googleusercontent.com"

// googleForUltra stands in for Google's token and usage endpoints for one Google AI Ultra login. The id_token
// carries the nonce of the authorization link the test read.
func googleForUltra(t *testing.T, resetsAt time.Time) (*httptest.Server, func(nonce string)) {
	t.Helper()

	var (
		mu    sync.Mutex
		nonce string
	)

	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		assert.NotEmpty(t, r.Header.Get("DPoP"), "the code is redeemed with a DPoP proof")

		mu.Lock()
		claims, err := json.Marshal(map[string]any{
			"iss": "https://accounts.google.com", "aud": ultraCLIClientID, "exp": time.Now().Add(time.Hour).Unix(),
			"nonce": nonce, "sub": "google-sub-1", "email": "ultra@example.com",
		})
		mu.Unlock()
		assert.NoError(t, err)

		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"access_token": "access-never-printed", "refresh_token": "refresh-never-printed",
			"id_token": "e30." + base64.RawURLEncoding.EncodeToString(claims) + ".sig",
			"scope":    "openid email profile " + subscription.GoogleAIUltraQuotaScope, "expires_in": 3600,
		}); err != nil {
			t.Error(err)
		}
	})
	mux.HandleFunc("GET /v1alpha/models/{call}", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer access-never-printed", r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{"quotaItems": []map[string]any{
			{"type": "TOKENS", "resetTime": resetsAt.Format(time.RFC3339), "remainingPercentage": 42.5},
		}}); err != nil {
			t.Error(err)
		}
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	return srv, func(n string) {
		mu.Lock()
		defer mu.Unlock()

		nonce = n
	}
}

// Scenario (issue #2533): the owner logs a Google AI Ultra plan in on the server. Before the link, the command
// prints Google's Unpaid Services terms notice and its address; the owner pastes the loopback address the browser
// ended on; the account is added, and its limits are the one monthly allowance. No token is printed.
func TestOwnerLogsAGoogleAIUltraPlanInWithTheTermsNotice(t *testing.T) {
	t.Parallel()

	resetsAt := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	google, sawNonce := googleForUltra(t, resetsAt)

	cfg := vaultConfig(t, sqlitetest.Migrated(t, orchestration.Migrate), "k1", keygen(t, "k1"))
	cfg.GoogleAIUltra = subscription.GoogleAIUltraOptions{
		ClientID: ultraCLIClientID, ClientSecret: "test-secret", AuthURL: google.URL + "/auth",
		TokenURL: google.URL + "/token", UsageBaseURL: google.URL,
	}

	in, typed := io.Pipe()
	out, printed := io.Pipe()
	done := make(chan error, 1)

	go func() {
		err := Command(t.Context(), cfg, []string{"accounts", "login", "google-ai-ultra"}, in, printed)
		_ = printed.Close()
		done <- err
	}()

	var shown strings.Builder

	lines := bufio.NewScanner(out)
	for lines.Scan() {
		shown.WriteString(lines.Text() + "\n")

		link, ok := strings.CutPrefix(strings.TrimSpace(lines.Text()), google.URL+"/auth?")
		if !ok {
			continue
		}

		query, err := url.ParseQuery(link)
		require.NoError(t, err)
		assert.Equal(t, "http://127.0.0.1:51122/oauth2callback", query.Get("redirect_uri"))
		sawNonce(query.Get("nonce"))

		go func() {
			_, _ = io.WriteString(typed, "http://127.0.0.1:51122/oauth2callback?state="+
				url.QueryEscape(query.Get("state"))+"&code=the-code\n")
		}()
	}
	require.NoError(t, <-done)

	assert.True(t, strings.HasPrefix(shown.String(), "Notice: "+subscription.GoogleAIUltraUnpaidTermsNotice+"\n"+
		"  https://ai.google.dev/gemini-api/terms#unpaid-services\n\n"+
		"Open this link in a browser on any machine and sign in:\n"), "the notice comes before the link:\n%s", shown.String())
	assert.Contains(t, shown.String(), "Copy its whole address and paste it here")

	id := regexp.MustCompile(`account (acc_\w+) \(google-ai-ultra ultra@example\.com\)`).FindStringSubmatch(shown.String())
	require.Len(t, id, 2, shown.String())

	limits, err := command(t, cfg, "accounts", "limits", id[1])
	require.NoError(t, err)
	assert.Contains(t, limits, "month\t43% left\tresets 2027-01-01T00:00:00Z\n")

	assert.NotContains(t, shown.String()+limits, "never-printed")
}
