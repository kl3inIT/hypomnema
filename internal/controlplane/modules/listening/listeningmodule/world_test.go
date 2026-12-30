package listeningmodule

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// world is an agent API over a migrated store, with no tool until a test adds the module's.
type world struct {
	t   *testing.T
	svc *orchestration.Service
	api *agentapi.Server
	srv *httptest.Server
}

func newWorld(t *testing.T, runtimes map[string]string) *world {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	w := &world{t: t, svc: orchestration.New(db, platform.SystemClock{}, platform.NewID)}
	w.api = agentapi.New(w.svc, nil, slog.New(slog.DiscardHandler)).
		WithRuntimes(func(_ context.Context, dispatchID string) (string, error) {
			runtime, ok := runtimes[dispatchID]
			if !ok {
				return "", orchestration.ErrNotFound
			}

			return runtime, nil
		})

	mux := http.NewServeMux()
	w.api.Register(mux)
	w.srv = httptest.NewServer(mux)
	t.Cleanup(w.srv.Close)

	return w
}

func (w *world) call(method, path, key string, body any) (int, []byte) {
	w.t.Helper()

	raw, err := json.Marshal(body)
	require.NoError(w.t, err)

	req, err := http.NewRequestWithContext(w.t.Context(), method, w.srv.URL+path, bytes.NewReader(raw))
	require.NoError(w.t, err)
	req.Header.Set("Authorization", "Bearer "+key)

	resp, err := w.srv.Client().Do(req)
	require.NoError(w.t, err)

	defer func() { _ = resp.Body.Close() }()

	out, err := io.ReadAll(resp.Body)
	require.NoError(w.t, err)

	return resp.StatusCode, out
}

func (w *world) allNames(key string) []string {
	w.t.Helper()

	status, body := w.call(http.MethodGet, agenttool.PathTools, key, nil)
	require.Equal(w.t, http.StatusOK, status, string(body))

	var list agenttool.BrowserToolList
	require.NoError(w.t, json.Unmarshal(body, &list))

	names := []string{}
	for _, tool := range list.Data {
		names = append(names, tool.Name)
	}

	return names
}
