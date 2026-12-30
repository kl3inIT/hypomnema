package treg_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/treg"
)

func TestDisabledClientRefusesCalls(t *testing.T) {
	t.Parallel()

	c := treg.New(treg.Config{})
	assert.False(t, c.Enabled(t.Context()))

	_, err := c.Balance(t.Context())
	require.ErrorIs(t, err, treg.ErrInvalid)
}

func TestCallSendsTokenMaxCostAndParsesMeta(t *testing.T) {
	t.Parallel()

	var gotToken, gotMaxCost, gotPrefer, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotToken = r.Header.Get("X-Treg-Token")
		gotMaxCost = r.Header.Get("X-Treg-Route-Max-Cost")
		gotPrefer = r.Header.Get("X-Treg-Route-Prefer")
		gotPath = r.URL.RequestURI()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"_treg":{"cost":0.001,"served_by":"tikhub.x.search"}}`))
	}))
	defer srv.Close()

	c := treg.New(treg.Config{Token: "trg_secret_123", BaseURL: srv.URL})
	require.True(t, c.Enabled(t.Context()))

	ans, err := c.Call(t.Context(), treg.CallRequest{
		Endpoint: "tikhub.x.search",
		Query:    map[string]string{"q": "hypomnema"},
		Prefer:   "tikhub",
	})
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, ans.Status)
	assert.Equal(t, "trg_secret_123", gotToken)
	assert.Equal(t, "0.05", gotMaxCost)
	assert.Equal(t, "tikhub", gotPrefer)
	assert.Equal(t, "/call/tikhub.x.search?q=hypomnema", gotPath)
	assert.InDelta(t, 0.001, ans.CostUSD, 1e-9)
	assert.Equal(t, "tikhub.x.search", ans.ServedBy)
}

func TestCallEnforcesCostCeilingAndEndpointValidation(t *testing.T) {
	t.Parallel()

	c := treg.New(treg.Config{Token: "trg_secret_123", BaseURL: "http://127.0.0.1:1"})

	_, err := c.Call(t.Context(), treg.CallRequest{Endpoint: "tikhub.x.search", MaxCost: 0.99})
	require.ErrorIs(t, err, treg.ErrInvalid)

	_, err = c.Call(t.Context(), treg.CallRequest{Endpoint: "../balance"})
	require.ErrorIs(t, err, treg.ErrInvalid)

	_, err = c.Call(t.Context(), treg.CallRequest{Endpoint: "tikhub.x.search", Method: http.MethodDelete})
	require.ErrorIs(t, err, treg.ErrInvalid)
}

func TestErrorBodyScrubsTokenAndRefusesRedirects(t *testing.T) {
	t.Parallel()

	token := "trg_live_supersecret+abc" //nolint:gosec // Test token for redaction test.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/orgs" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"bad token ` + token + `"}`))

			return
		}

		http.Redirect(w, r, "https://example.com/evil", http.StatusFound)
	}))
	defer srv.Close()

	c := treg.New(treg.Config{Token: token, BaseURL: srv.URL})

	ans, err := c.Balance(t.Context())
	require.NoError(t, err)
	assert.Equal(t, http.StatusUnauthorized, ans.Status)
	assert.NotContains(t, ans.Body, token)
	assert.Contains(t, ans.Body, "[REDACTED]")

	_, err = c.Call(t.Context(), treg.CallRequest{Endpoint: "any.redirect", Body: json.RawMessage(`{}`)})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "redirect")
}

func TestResponseBodyCap(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", 2048)))
	}))
	defer srv.Close()

	c := treg.New(treg.Config{Token: "trg_1", BaseURL: srv.URL, MaxBodyBytes: 1024})
	_, err := c.Balance(t.Context())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "exceeded 1024 bytes")
}
