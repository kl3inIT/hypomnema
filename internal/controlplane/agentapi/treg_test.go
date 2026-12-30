package agentapi_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/treg"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

func TestTregToolsHiddenWhenDisabledAndExposedWhenConfigured(t *testing.T) {
	t.Parallel()

	w, _, _ := gatewayWorld(t, false, nil)
	ctx := t.Context()

	_, _, err := w.svc.AddToken(ctx, "pi", bearertoken.Coordinator)
	require.NoError(t, err)

	chat, err := w.svc.CreateChat(ctx, "", "")
	require.NoError(t, err)

	pi, err := w.svc.AddBotToken(ctx, "pi", chat.ID, orchestration.DefaultBotID)
	require.NoError(t, err)

	// Without WithTreg (or with empty token), no treg_* tools are listed.
	assert.NotContains(t, w.allNames(pi), agenttool.ToolTregCall)
	w.api.WithTreg(treg.New(treg.Config{}))
	assert.NotContains(t, w.allNames(pi), agenttool.ToolTregCall)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "trg_test_key", r.Header.Get("X-Treg-Token"))
		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case "/catalog/search":
			_, _ = w.Write([]byte(`{"items":[{"id":"tikhub.x.search","cost":0.001}]}`))
		case "/orgs":
			_, _ = w.Write([]byte(`[{"org_id":7,"active":true}]`))
		case "/orgs/7/balance":
			_, _ = w.Write([]byte(`{"org_id":7,"balance_micro":1000000,"entries":{"items":[]}}`))
		case "/call/tikhub.x.search":
			assert.Equal(t, "0.05", r.Header.Get("X-Treg-Route-Max-Cost"))
			_, _ = w.Write([]byte(`{"posts":[{"id":"1"}],"_treg":{"cost":0.001,"served_by":"tikhub"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	w.api.WithTreg(treg.New(treg.Config{Token: "trg_test_key", BaseURL: srv.URL})) //nolint:gosec // Test token.

	names := w.allNames(pi)
	assert.Contains(t, names, agenttool.ToolTregCatalog)
	assert.Contains(t, names, agenttool.ToolTregBalance)
	assert.Contains(t, names, agenttool.ToolTregCall)

	// Calling treg_catalog works and returns JSON.
	status, body := w.call(http.MethodPost, agenttool.PathToolsCall, pi, agenttool.BrowserCall{
		Tool:      agenttool.ToolTregCatalog,
		Arguments: json.RawMessage(`{"query":"x search"}`),
	})
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Contains(t, string(body), "tikhub.x.search")

	// Calling treg_call works with default max_cost=0.05.
	status, body = w.call(http.MethodPost, agenttool.PathToolsCall, pi, agenttool.BrowserCall{
		Tool:      agenttool.ToolTregCall,
		Arguments: json.RawMessage(`{"endpoint":"tikhub.x.search","query":{"q":"test"}}`),
	})
	require.Equal(t, http.StatusOK, status, string(body))
	var toolResp struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	require.NoError(t, json.Unmarshal(body, &toolResp))
	assert.False(t, toolResp.IsError)
	require.Len(t, toolResp.Content, 1)
	assert.Contains(t, toolResp.Content[0].Text, `"cost_usd":0.001`)

	status, body = w.call(http.MethodPost, agenttool.PathToolsCall, pi, agenttool.BrowserCall{
		Tool: agenttool.ToolTregBalance, Arguments: json.RawMessage(`{}`),
	})
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Contains(t, string(body), `balance_usd\\\":1}`)

	// Exceeding max_cost ceiling returns a tool error (never calls upstream).
	status, body = w.call(http.MethodPost, agenttool.PathToolsCall, pi, agenttool.BrowserCall{
		Tool:      agenttool.ToolTregCall,
		Arguments: json.RawMessage(`{"endpoint":"tikhub.x.search","max_cost":5.0}`),
	})
	require.Equal(t, http.StatusOK, status, string(body))
	assert.Contains(t, string(body), "exceeds ceiling")
}
