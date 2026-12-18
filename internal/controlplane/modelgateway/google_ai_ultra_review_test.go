package modelgateway_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// The tests of the review of #2538 (issue #2533, comment 7575440523, item 4).

const askUltra = `{"model":"ultra-hydrogen","messages":[{"role":"user","content":"Hi"}]}`

// ultraBackend answers each call with answer, given its Authorization header, and lists the headers it was sent.
func ultraBackend(t *testing.T, answer func(w http.ResponseWriter, auth string)) (*httptest.Server, func() []string) {
	t.Helper()

	var (
		mu    sync.Mutex
		auths []string
	)

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()

		answer(w, r.Header.Get("Authorization"))
	}))
	t.Cleanup(backend.Close)

	return backend, func() []string {
		mu.Lock()
		defer mu.Unlock()

		return append([]string(nil), auths...)
	}
}

func ultraRefuse(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

// ultraAnswer answers "served" in one text step.
func ultraAnswer(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w,
		`data: {"event_type":"step.start","index":0,"step":{"type":"model_output"}}`+"\n\n"+
			`data: {"event_type":"step.delta","index":0,"delta":{"type":"text","text":"served"}}`+"\n\n"+
			`data: {"event_type":"step.stop","index":0}`+"\n\n"+
			`data: {"event_type":"interaction.completed","interaction":{"id":"int_x","status":"completed"}}`+"\n\n"+
			"data: [DONE]\n\n")
}

func TestGoogleAIUltra401RefreshesTheTokenAndReplaysOnce(t *testing.T) {
	t.Parallel()

	backend, auths := ultraBackend(t, func(w http.ResponseWriter, auth string) {
		if auth != "Bearer refreshed-acc_1" {
			ultraRefuse(w, http.StatusUnauthorized,
				`[{"error":{"code":401,"message":"Request had invalid authentication credentials.","status":"UNAUTHENTICATED"}}]`)

			return
		}

		ultraAnswer(w)
	})

	accts := newUltraAccounts("acc_1", "acc_2")
	gw := newGoogleAIUltraGateway(t, platform.SystemClock{}, backend, accts)

	res := postChat(t, gw, askUltra)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	assert.Contains(t, res.Body.String(), "served")
	assert.Equal(t, []string{"Bearer tok-acc_1", "Bearer refreshed-acc_1"}, auths())
	assert.Equal(t, 1, accts.refused)

	until, _ := accts.cooledUntil("acc_1")
	assert.True(t, until.IsZero(), "a 401 that a refresh clears cools nothing")
}

func TestGoogleAIUltra403KillSwitchAndReconsentThroughAccounts(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	t.Run("kill switch stops at the first account and cools none", func(t *testing.T) {
		t.Parallel()

		backend, auths := ultraBackend(t, func(w http.ResponseWriter, _ string) {
			ultraRefuse(w, http.StatusForbidden, `{"error":{"code":403,`+
				`"message":"The OAuth client is not authorized to use this API.","status":"PERMISSION_DENIED"}}`)
		})

		accts := newUltraAccounts("acc_1", "acc_2")
		gw := newGoogleAIUltraGateway(t, ultraClock{t: now}, backend, accts)

		res := postChat(t, gw, askUltra)
		require.Equal(t, http.StatusForbidden, res.Code)
		assert.Contains(t, res.Body.String(), "client_not_authorized")
		assert.Equal(t, []string{"Bearer tok-acc_1"}, auths(), "the kill switch neither refreshes nor rotates")
		assert.Zero(t, accts.refused)

		for _, id := range []string{"acc_1", "acc_2"} {
			until, _ := accts.cooledUntil(id)
			assert.True(t, until.IsZero(), "the kill switch is the client's, not %s's", id)
		}
	})

	t.Run("missing scope rests the account for its owner and moves to the next", func(t *testing.T) {
		t.Parallel()

		backend, auths := ultraBackend(t, func(w http.ResponseWriter, auth string) {
			if auth == "Bearer tok-acc_1" {
				ultraRefuse(w, http.StatusForbidden, `{"error":{"code":403,`+
					`"message":"Request had insufficient authentication scopes.","status":"PERMISSION_DENIED",`+
					`"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"ACCESS_TOKEN_SCOPE_INSUFFICIENT"}]}}`)

				return
			}

			ultraAnswer(w)
		})

		accts := newUltraAccounts("acc_1", "acc_2")
		gw := newGoogleAIUltraGateway(t, ultraClock{t: now}, backend, accts)

		res := postChat(t, gw, askUltra)
		require.Equal(t, http.StatusOK, res.Code, res.Body.String())
		assert.Contains(t, res.Body.String(), "served")
		assert.Equal(t, []string{"Bearer tok-acc_1", "Bearer tok-acc_2"}, auths())

		until, code := accts.cooledUntil("acc_1")
		assert.True(t, until.After(now), "acc_1 rests until its owner signs in again")
		assert.Equal(t, modelgateway.CoolingAuth, code)
	})

	t.Run("an unmatched 403 is plan eligibility, as pi, omp and opencode read it", func(t *testing.T) {
		t.Parallel()

		backend, _ := ultraBackend(t, func(w http.ResponseWriter, _ string) {
			ultraRefuse(w, http.StatusForbidden,
				`{"error":{"code":403,"message":"The caller does not have permission","status":"PERMISSION_DENIED"}}`)
		})

		accts := newUltraAccounts("acc_1")
		gw := newGoogleAIUltraGateway(t, ultraClock{t: now}, backend, accts)

		res := postChat(t, gw, askUltra)
		require.Equal(t, http.StatusTooManyRequests, res.Code)
		assert.Contains(t, res.Body.String(), `"cooling_code":"billing"`)

		until, code := accts.cooledUntil("acc_1")
		assert.Equal(t, now.Add(time.Hour), until)
		assert.Equal(t, modelgateway.CoolingBilling, code)
	})
}

func TestGoogleAIUltraPropagationRetriesRunOut(t *testing.T) {
	t.Parallel()

	backend, auths := ultraBackend(t, func(w http.ResponseWriter, _ string) {
		ultraRefuse(w, http.StatusForbidden,
			`{"error":{"code":403,"message":"Propagation of the new permission may take a few minutes."}}`)
	})

	accts := newUltraAccounts("acc_1")
	gw := newGoogleAIUltraGateway(t, platform.SystemClock{}, backend, accts)

	res := postChat(t, gw, askUltra)
	require.Equal(t, http.StatusServiceUnavailable, res.Code)
	assert.Contains(t, res.Body.String(), "still enabling the Google AI Ultra plan")
	// The first call and one per shortened delay (newGoogleAIUltraGateway gives two).
	assert.Len(t, auths(), 3)

	until, _ := accts.cooledUntil("acc_1")
	assert.True(t, until.IsZero(), "propagation clears by itself: the account is not cooled")
}

func TestGoogleAIUltraCoolsTheModelAfterThe503RetriesRunOut(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	backend, auths := ultraBackend(t, func(w http.ResponseWriter, _ string) {
		ultraRefuse(w, http.StatusServiceUnavailable,
			`{"error":{"code":503,"message":"The service is currently unavailable.","status":"UNAVAILABLE"}}`)
	})

	accts := newUltraAccounts("acc_1")
	gw := newGoogleAIUltraGateway(t, ultraClock{t: now}, backend, accts)

	// The only account rests for this model, so the gateway says so without cooling the whole account.
	res := postChat(t, gw, askUltra)
	require.Equal(t, http.StatusTooManyRequests, res.Code)
	assert.Contains(t, res.Body.String(), `"cooling_code":"overloaded"`)
	assert.Len(t, auths(), 3, "two retries, as admitted requests are charged")

	until, _ := accts.cooledUntil("acc_1")
	assert.True(t, until.IsZero(), "503 overload rests the model only, not the whole account")

	// Next call for the same model is refused locally without hitting upstream again.
	res2 := postChat(t, gw, askUltra)
	require.Equal(t, http.StatusTooManyRequests, res2.Code)
	assert.Contains(t, res2.Body.String(), `"cooling_code":"overloaded"`)
	assert.Len(t, auths(), 3)
}

// Google asks clients to wait up to 60 minutes for an answer (opencode google-ai-plan.ts:140-141): an answer whose
// headers come after the gateway's ordinary wait still arrives, and one later than an hour does not.
func TestGoogleAIUltraWaitsAnHourForTheAnswer(t *testing.T) {
	for _, tc := range []struct {
		name  string
		delay time.Duration
		ok    bool
	}{
		{name: "59 minutes", delay: 59 * time.Minute, ok: true},
		{name: "61 minutes", delay: 61 * time.Minute, ok: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				release := make(chan struct{})
				upstream, network := pipeProvider(t, func(w http.ResponseWriter, _ *http.Request) {
					select {
					case <-time.After(tc.delay):
						ultraAnswer(w)
					case <-release:
					}
				})
				t.Cleanup(func() { close(release) }) // Runs before the server's Close.

				gw := newGoogleAIUltraGateway(t, platform.SystemClock{}, upstream, newUltraAccounts("acc_1"))
				gw.server.DialProviders(t, network.dial)

				res := postChat(t, gw, askUltra)
				if tc.ok {
					require.Equal(t, http.StatusOK, res.Code, res.Body.String())
					assert.Contains(t, res.Body.String(), "served")

					return
				}

				assert.NotEqual(t, http.StatusOK, res.Code, res.Body.String())
			})
		})
	}
}
