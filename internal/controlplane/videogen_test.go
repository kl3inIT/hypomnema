package controlplane

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/videogen"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// fakeArk is Volcengine Ark's video tasks through httptest: each task answers the status the test set, and a task
// that succeeded links its video. No real Ark is called.
type fakeArk struct {
	srv *httptest.Server

	mu     sync.Mutex
	status map[string]string
}

func newFakeArk(t *testing.T) *fakeArk {
	t.Helper()

	a := &fakeArk{status: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v3/contents/generations/tasks", func(w http.ResponseWriter, _ *http.Request) {
		a.mu.Lock()
		id := fmt.Sprintf("cgt-%d", len(a.status)+1)
		a.status[id] = "queued"
		a.mu.Unlock()

		_, _ = fmt.Fprintf(w, `{"id":%q}`, id)
	})
	mux.HandleFunc("GET /api/v3/contents/generations/tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		status := a.status[r.PathValue("id")]
		a.mu.Unlock()

		if status == "succeeded" {
			_, _ = fmt.Fprintf(w, `{"status":"succeeded","content":{"video_url":%q},"duration":5,"resolution":"720p",`+
				`"ratio":"16:9","usage":{"completion_tokens":108900}}`, a.srv.URL+"/video.mp4")

			return
		}

		_, _ = fmt.Fprintf(w, `{"status":%q,"error":{"code":"OutputVideoSensitiveContentDetected",`+
			`"message":"the video may contain sensitive content"}}`, status)
	})
	mux.HandleFunc("GET /video.mp4", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("an mp4 file"))
	})
	a.srv = httptest.NewServer(mux)
	t.Cleanup(a.srv.Close)

	return a
}

func (a *fakeArk) set(task, status string) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.status[task] = status
}

// Scenario: issue #2474, rows 4 and 6, as the control plane wires it: a Bot's chat asks for two videos; one is made,
// the other fails. Each job's end wakes its chat with one line, waiting for the chat's pi: the made one's names the
// MEDIA line that sends it, the failed one's says why. Polls after the end wake nothing more. The made video is
// read for a Channel by its MEDIA reference for the Bot that asked, and for no other Bot.
func TestAVideosEndWakesItsChatOnceAndItsMediaIsSent(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	svc := orchestration.New(db, platform.SystemClock{}, platform.NewID)
	ark := newFakeArk(t)
	videos, err := videogen.New(videogen.Config{
		DB: db, Dir: filepath.Join(t.TempDir(), "generated-videos"), ArkURL: ark.srv.URL + "/api/v3",
		Keys: func(context.Context) ([]videogen.Key, error) {
			return []videogen.Key{{Provider: videogen.ProviderSeedance, Name: "video-seedance", Value: "k1"}}, nil
		},
		OnDone: wakeVideoChat(svc, slog.New(slog.DiscardHandler)),
	})
	require.NoError(t, err)

	chat, err := svc.CreateChat(ctx, "", "")
	require.NoError(t, err)

	ask := func(prompt string) videogen.Job {
		t.Helper()

		j, err := videos.Generate(ctx, videogen.Request{Prompt: prompt, By: orchestration.DefaultBotID, ChatID: chat.ID})
		require.NoError(t, err)

		return j
	}

	made, failed := ask("a cat surfing"), ask("a dog surfing")
	ark.set(made.TaskID, "succeeded")
	ark.set(failed.TaskID, "failed")

	videos.Poll(ctx)
	videos.Poll(ctx)

	msgs, err := svc.ListChatMessages(ctx, chat.ID, 0, 50)
	require.NoError(t, err)

	var wakes []string

	for _, m := range msgs {
		if m.Kind == orchestration.ChatWake {
			wakes = append(wakes, m.Text)
		}
	}

	// The two may be polled in either order: they were asked within the same millisecond.
	require.Len(t, wakes, 2, "each job's end wakes the chat once")

	if strings.Contains(wakes[0], failed.ID) {
		slices.Reverse(wakes)
	}

	assert.Contains(t, wakes[0], made.ID+" asked for in this chat is done (5 s, 720p, 16:9)")
	assert.Contains(t, wakes[0], "MEDIA:generated-videos/"+made.ID+"/video.mp4")
	assert.Contains(t, wakes[1], failed.ID+" asked for in this chat failed")
	assert.Contains(t, wakes[1], "sensitive content")

	waiting, err := svc.Undelivered(ctx, chat.ID)
	require.NoError(t, err)
	assert.Len(t, waiting, 2, "the wake-ups wait for the chat's pi")

	sent := generatedVideos{svc: videos}

	a, refusal, ok := sent.Video(ctx, orchestration.DefaultBotID, videogen.MediaRef(made.ID), 30<<20)
	require.True(t, ok)
	assert.Empty(t, refusal)
	assert.Equal(t, made.ID+".mp4", a.Name)
	assert.Equal(t, "an mp4 file", string(a.Data))

	_, refusal, ok = sent.Video(ctx, "another", videogen.MediaRef(made.ID), 30<<20)
	assert.True(t, ok)
	assert.Equal(t, "it is not there", refusal)

	_, refusal, _ = sent.Video(ctx, orchestration.DefaultBotID, videogen.MediaRef(failed.ID), 30<<20)
	assert.Equal(t, "the video is not done yet", refusal)

	_, _, ok = sent.Video(ctx, orchestration.DefaultBotID, "out/clip.mp4", 30<<20)
	assert.False(t, ok, "a file of the Bot's folder is the folder's")
}
