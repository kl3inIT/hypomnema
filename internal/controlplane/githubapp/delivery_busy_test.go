package githubapp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/githubapp"
	"github.com/kl3inIT/hypomnema/internal/controlplane/githubapp/githubapptest"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

type busyWorld struct {
	t         *testing.T
	pool      *sqlite.DB
	svc       *orchestration.Service
	app       *githubapp.App
	gh        *githubapptest.GitHub
	routineID string
	logs      *bytes.Buffer
	logsMu    sync.Mutex
}

type syncBuffer struct {
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (b syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (w *busyWorld) logText() string {
	w.logsMu.Lock()
	defer w.logsMu.Unlock()

	return w.logs.String()
}

func newBusyWorld(t *testing.T, path string, gh *githubapptest.GitHub, httpClient *http.Client) *busyWorld {
	t.Helper()

	pool, err := sqlite.OpenDB(t.Context(), sqlite.Config{Path: path})
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Close() })

	entry, err := vault.GenerateKey("k1")
	require.NoError(t, err)
	keys, err := vault.ParseKeyring(entry, "k1")
	require.NoError(t, err)

	svc := orchestration.New(pool.WriteDB(), platform.SystemClock{}, platform.NewID,
		orchestration.WithReadDB(pool.ReadDB()))
	secrets := vault.New(pool.WriteDB(), platform.SystemClock{}, platform.NewID, keys,
		svc.Profiles().ProvidersUsingKeyRef).WithReadDB(pool.ReadDB())

	w := &busyWorld{
		t:    t,
		pool: pool,
		svc:  svc,
		gh:   gh,
		logs: &bytes.Buffer{},
	}

	logger := slog.New(slog.NewTextHandler(syncBuffer{mu: &w.logsMu, buf: w.logs},
		&slog.HandlerOptions{Level: slog.LevelDebug}))

	if httpClient == nil {
		httpClient = gh.Client()
	}

	app := githubapp.New(svc, secrets, "https://hypomnema.example", httpClient, logger).
		WithRoutineEvents(func(ctx context.Context, ev routinestore.IncomingEvent) error {
			_, err := svc.TriggerRoutineEvent(ctx, ev)

			return err
		})
	w.app = app

	registration, _, err := app.StartRegistration()
	require.NoError(t, err)

	u, err := url.Parse(registration)
	require.NoError(t, err)
	require.NoError(t, app.CompleteRegistration(t.Context(), u.Query().Get("state"), "the-manifest-code"))
	require.NoError(t, app.SyncInstallations(t.Context()))

	gh.SetPermission("linh-dev", 501, "write")
	gh.SetPermission("visitor", 601, "read")

	r, err := svc.Routines().PutRoutine(t.Context(), routinestore.RoutineSpec{
		Bot:      orchestration.DefaultBotID,
		Name:     "comment-watch",
		Kind:     routinestore.RoutinePrompt,
		Prompt:   "Handle comment.",
		Announce: true,
		Triggers: []routinestore.EventTrigger{{
			Source: routinestore.EventSourceGitHub,
			Kind:   routinestore.GitHubEventComment,
			In:     []string{"kl3inIT/hypomnema"},
		}},
	}, routinestore.RoutineAuthor{})
	require.NoError(t, err)
	w.routineID = r.ID

	return w
}

func (w *busyWorld) commentPayload(commentID int64, body string, createdAt time.Time) []byte {
	w.t.Helper()

	raw, err := json.Marshal(map[string]any{
		"action":       "created",
		"installation": map[string]any{"id": githubapptest.Installation},
		"repository":   map[string]any{"full_name": "kl3inIT/hypomnema"},
		"sender":       map[string]any{"login": "linh-dev", "id": 501, "type": "User"},
		"issue": map[string]any{
			"number":       1300,
			"title":        "Busy writer test",
			"pull_request": map[string]any{},
		},
		"comment": map[string]any{
			"id":         commentID,
			"body":       body,
			"html_url":   "https://github.com/kl3inIT/hypomnema/pull/1300#issuecomment-1",
			"user":       map[string]any{"login": "linh-dev", "id": 501, "type": "User"},
			"created_at": createdAt.UTC().Format(time.RFC3339),
		},
	})
	require.NoError(w.t, err)

	return raw
}

func (w *busyWorld) deliverWithContext(ctx context.Context, event, id string, body []byte) *httptest.ResponseRecorder {
	w.t.Helper()

	req := httptest.NewRequestWithContext(ctx, http.MethodPost, githubapp.EventsPath, bytes.NewReader(body))
	req.Header.Set(githubapp.EventHeader, event)
	req.Header.Set(githubapp.DeliveryHeader, id)
	req.Header.Set(githubapp.SignatureHeader, githubapp.Sign(body, w.gh.Secret))

	rec := httptest.NewRecorder()
	w.app.ServeEvents(rec, req)

	return rec
}

func (w *busyWorld) inboxCalls() []inboxstore.Todo {
	w.t.Helper()

	page, err := w.svc.Inbox().List(w.t.Context(), inboxstore.Filter{SourceKind: "github", WithClosed: true}, "", 50)
	require.NoError(w.t, err)

	return page.Items
}

func (w *busyWorld) routineRuns() []routinestore.RoutineRun {
	w.t.Helper()

	runs, err := w.svc.Routines().ListRoutineRuns(w.t.Context(), w.routineID, 50)
	require.NoError(w.t, err)

	return runs
}

// Scenario (issue #2973, failure mode 1): the SQLite writer is held open past GitHub's 10-second webhook timeout.
// A signed issue_comment that calls the App and matches a Routine trigger must not be lost: the handler responds
// before GitHub hangs up, and once the writer is free the delivery is handled once and recorded.
func TestDeliveryNotLostWhenWriterBusyPastGitHubTimeout(t *testing.T) {
	t.Parallel()

	path := sqlitetest.Migrated(t, orchestration.Migrate)
	gh := githubapptest.New(t)

	synctest.Test(t, func(t *testing.T) {
		w := newBusyWorld(t, path, gh, nil)

		tx, err := sqlite.BeginWrite(t.Context(), w.pool.WriteDB())
		require.NoError(t, err)

		release := make(chan struct{})
		released := make(chan struct{})
		go func() {
			defer close(released)
			select {
			case <-time.After(12 * time.Second):
			case <-release:
			}
			_ = tx.Rollback()
		}()
		t.Cleanup(func() {
			select {
			case <-release:
			default:
				close(release)
			}
			<-released
		})

		body := w.commentPayload(9001, "@"+githubapptest.Slug+" fix the busy writer", time.Now().Add(time.Second))

		reqCtx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()

		rec := w.deliverWithContext(reqCtx, "issue_comment", "del-busy-12s", body)
		require.Equal(t, http.StatusAccepted, rec.Code, "body=%s logs=%s", rec.Body.String(), w.logText())

		<-released
		synctest.Wait()

		require.Len(t, w.inboxCalls(), 1, "App call must be created once writer is free")
		require.Len(t, w.routineRuns(), 1, "Routine run must be created once writer is free")

		last, ok, err := w.svc.GitHub().LatestDelivery(t.Context())
		require.NoError(t, err)
		require.True(t, ok)
		assert.Equal(t, "del-busy-12s", last.ID)
	})
}

// Scenario (issue #2973, failure mode 1b): the client disconnects before the delivery can be recorded on the busy
// writer. The accepted signed delivery is still recorded and handled once the writer frees up.
func TestDeliveryNotLostWhenClientDisconnectsBeforeRecord(t *testing.T) {
	t.Parallel()

	path := sqlitetest.Migrated(t, orchestration.Migrate)
	gh := githubapptest.New(t)

	synctest.Test(t, func(t *testing.T) {
		w := newBusyWorld(t, path, gh, nil)

		tx, err := sqlite.BeginWrite(t.Context(), w.pool.WriteDB())
		require.NoError(t, err)

		reqCtx, cancel := context.WithCancel(t.Context())

		done := make(chan *httptest.ResponseRecorder, 1)
		body := w.commentPayload(9002, "@"+githubapptest.Slug+" client left early", time.Now().Add(time.Second))
		go func() {
			done <- w.deliverWithContext(reqCtx, "issue_comment", "del-client-gone", body)
		}()

		time.Sleep(50 * time.Millisecond)
		cancel()
		<-done

		time.Sleep(200 * time.Millisecond)
		require.NoError(t, tx.Rollback())
		synctest.Wait()

		require.Len(t, w.inboxCalls(), 1, "App call must still be created after client disconnect")
		require.Len(t, w.routineRuns(), 1, "Routine run must still be created after client disconnect")

		last, ok, err := w.svc.GitHub().LatestDelivery(t.Context())
		require.NoError(t, err)
		require.True(t, ok)
		assert.Equal(t, "del-client-gone", last.ID)
	})
}

type hookTransport struct {
	base   http.RoundTripper
	onCall func(req *http.Request)
}

func (h hookTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if h.onCall != nil {
		h.onCall(req)
	}

	return h.base.RoundTrip(req)
}

// Scenario (issue #2973, failure mode 2): handling fails because the writer is busy past the handling deadline.
// The delivery must NOT be marked handled, so a redelivery with the same X-GitHub-Delivery ID succeeds instead of
// being answered "handled before".
func TestDeliveryRedeliveredAfterHandlingFailsOnBusyWriter(t *testing.T) {
	t.Parallel()

	path := sqlitetest.Migrated(t, orchestration.Migrate)
	gh := githubapptest.New(t)

	synctest.Test(t, func(t *testing.T) {
		var (
			once      sync.Once
			w         *busyWorld
			releaseTx = make(chan struct{})
			txHeld    = make(chan struct{})
		)

		baseClient := gh.Client()
		client := &http.Client{
			Transport: hookTransport{
				base: baseClient.Transport,
				onCall: func(req *http.Request) {
					if bytes.Contains([]byte(req.URL.Path), []byte("/collaborators/")) {
						once.Do(func() {
							tx, err := sqlite.BeginWrite(t.Context(), w.pool.WriteDB())
							require.NoError(t, err)
							close(txHeld)
							go func() {
								<-releaseTx
								_ = tx.Rollback()
							}()
						})
					}
				},
			},
		}

		w = newBusyWorld(t, path, gh, client)

		body := w.commentPayload(9003, "@"+githubapptest.Slug+" redeliver me", time.Now().Add(time.Second))

		// First attempt: writer becomes busy during handle and stays busy past gitHubRead (8s).
		releaserDone := make(chan struct{})
		go func() {
			defer close(releaserDone)
			<-txHeld
			time.Sleep(10 * time.Second)
			close(releaseTx)
		}()
		t.Cleanup(func() { <-releaserDone })

		rec1 := w.deliverWithContext(t.Context(), "issue_comment", "del-handle-fail", body)
		_ = rec1
		synctest.Wait()

		// Redelivery with the same ID once the writer is free must handle it (not answer "handled before").
		rec2 := w.deliverWithContext(t.Context(), "issue_comment", "del-handle-fail", body)
		require.Equal(t, http.StatusAccepted, rec2.Code, "redelivery must not be answered handled before: body=%s",
			rec2.Body.String())
		synctest.Wait()

		require.Len(t, w.inboxCalls(), 1, "App call must be created on redelivery")
		require.Len(t, w.routineRuns(), 1, "Routine run must be created on redelivery")
	})
}
