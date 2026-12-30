package listeningapi_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modules/listening/listeningapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// world is the client API over a real database, with social listening's operations.
type world struct {
	t   *testing.T
	svc *orchestration.Service
	url string
}

// wire gives the client API social listening's operations over l.
func wire(srv *clientapi.Server, l listeningapi.Settings) {
	srv.WithFeature(listeningapi.Feature(l))
}

func newWorld(t *testing.T, l listeningapi.Settings) *world {
	t.Helper()

	return newWorldWithin(t, l, 0)
}

// newWorldWithin is newWorld whose server ends an answer written later than writeTimeout; zero: none.
func newWorldWithin(t *testing.T, l listeningapi.Settings, writeTimeout time.Duration) *world {
	t.Helper()

	return newWorldOf(t, func(srv *clientapi.Server) { wire(srv, l) }, writeTimeout)
}

func newWorldOf(t *testing.T, with func(*clientapi.Server), writeTimeout time.Duration) *world {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	svc := orchestration.New(db, platform.SystemClock{}, platform.NewID)
	mux := http.NewServeMux()
	srv := clientapi.New(svc, slog.New(slog.DiscardHandler), t.Context().Done())
	with(srv)
	require.NoError(t, srv.Register(mux))

	hs := httptest.NewUnstartedServer(mux)
	hs.Config.WriteTimeout = writeTimeout
	hs.Start()
	t.Cleanup(hs.Close)

	return &world{t: t, svc: svc, url: hs.URL + clientapi.BasePath}
}

func (w *world) secret(name string, kind bearertoken.Kind) string {
	w.t.Helper()

	_, secret, err := w.svc.AddToken(w.t.Context(), name, kind)
	require.NoError(w.t, err)

	return secret
}

// token adds a token and returns the one client of the whole contract, sending it.
func (w *world) token(name string, kind bearertoken.Kind) *openapi.ClientWithResponses {
	w.t.Helper()

	secret := w.secret(name, kind)
	c, err := openapi.NewClientWithResponses(w.url, openapi.WithRequestEditorFn(
		func(_ context.Context, r *http.Request) error {
			r.Header.Set("Authorization", "Bearer "+secret)

			return nil
		}))
	require.NoError(w.t, err)

	return c
}

// botSecret is the token of a Bot's pi in its own chat.
func (w *world) botSecret() string {
	w.t.Helper()

	w.secret("pi-coordinator", bearertoken.Coordinator)

	chat, err := w.svc.CreateChat(w.t.Context(), "", "")
	require.NoError(w.t, err)

	secret, err := w.svc.AddBotToken(w.t.Context(), "pi-coordinator", chat.ID, orchestration.DefaultBotID)
	require.NoError(w.t, err)

	return secret
}
