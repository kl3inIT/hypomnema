package agentapi_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/videogen"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// arkTasks is Volcengine Ark's create of a video task, through httptest: it records each request's body and answers
// a new task id; no real Ark is called.
type arkTasks struct {
	mu      sync.Mutex
	created []map[string]any
}

func (a *arkTasks) serve(t *testing.T) string {
	t.Helper()

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v3/contents/generations/tasks", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)

		a.mu.Lock()
		a.created = append(a.created, body)
		n := len(a.created)
		a.mu.Unlock()

		_, _ = fmt.Fprintf(w, `{"id":"cgt-%d"}`, n)
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	return srv.URL + "/api/v3"
}

func (a *arkTasks) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()

	return len(a.created)
}

// videoWorld is the agent API with the real video service against the fake Ark.
func videoWorld(t *testing.T) (*world, *videogen.Service, *arkTasks) {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	ark := &arkTasks{}
	videos, err := videogen.New(videogen.Config{
		DB: db, Dir: filepath.Join(t.TempDir(), "generated-videos"), ArkURL: ark.serve(t),
		Keys: func(context.Context) ([]videogen.Key, error) {
			return []videogen.Key{{Provider: videogen.ProviderSeedance, Name: "video-seedance", Value: "k1"}}, nil
		},
	})
	require.NoError(t, err)

	w := newWorldWith(t, 0, func(s *agentapi.Server) { s.WithVideoGeneration(videos) })

	return w, videos, ark
}

// Scenario: issue #2474, row 4: a Bot's pi is offered generate_video; its call returns at once with the job's id,
// asked for its Bot in its chat, the only image its first frame. The same call again while the job is open returns
// that job, and Ark is asked once; another prompt is a job of its own. A worker and the owner's token are not offered
// the tool: its end wakes a chat.
func TestABotsGenerateVideoReturnsTheJobAndARepeatTheOpenOne(t *testing.T) {
	t.Parallel()

	w, videos, ark := videoWorld(t)
	ctx := t.Context()

	_, _, err := w.svc.AddToken(ctx, "pi", bearertoken.Coordinator)
	require.NoError(t, err)
	chat, err := w.svc.CreateChat(ctx, "", "")
	require.NoError(t, err)
	pi, err := w.svc.AddBotToken(ctx, "pi", chat.ID, orchestration.DefaultBotID)
	require.NoError(t, err)

	tools := w.tools(pi)
	require.Contains(t, toolNames(tools), agenttool.ToolGenerateVideo)

	for _, tool := range tools {
		if tool.Name == agenttool.ToolGenerateVideo {
			assert.Contains(t, tool.Description, "returns at once")
			assert.Contains(t, tool.Description, "do not call it again or poll")
		}
	}

	png := base64.StdEncoding.EncodeToString([]byte("\x89PNG frame"))
	args := `{"prompt":"a cat surfing","duration":5,"resolution":"720p","ratio":"adaptive","audio":true,` +
		`"inputs":[{"mime_type":"image/png","data":"` + png + `"}]}`

	status, text, isError := w.use(pi, agenttool.ToolGenerateVideo, args)
	require.Equal(t, http.StatusOK, status, text)
	require.False(t, isError, text)

	id := jobIDIn(t, text)
	assert.Contains(t, text, "end your turn")

	j, err := videos.Get(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, videogen.Queued, j.State)
	assert.Equal(t, chat.ID, j.ChatID)
	assert.Equal(t, orchestration.DefaultBotID, j.By)
	assert.Equal(t, 5, j.Params.Duration)
	require.Len(t, j.Params.Inputs, 1)
	assert.Equal(t, videogen.RoleFirstFrame, j.Params.Inputs[0].Role)
	assert.Equal(t, videogen.ModeFirstFrame, j.Params.Mode)
	require.Equal(t, 1, ark.count())

	status, text, isError = w.use(pi, agenttool.ToolGenerateVideo, args)
	require.Equal(t, http.StatusOK, status, text)
	require.False(t, isError, text)
	assert.Equal(t, id, jobIDIn(t, text), "a repeat returns the open job")
	assert.Contains(t, text, "asked for already")
	assert.Equal(t, 1, ark.count(), "Ark is asked once")

	_, text, _ = w.use(pi, agenttool.ToolGenerateVideo, `{"prompt":"a dog surfing"}`)
	assert.NotEqual(t, id, jobIDIn(t, text))
	assert.Equal(t, 2, ark.count())

	_, text, isError = w.use(pi, agenttool.ToolGenerateVideo, `{"prompt":"x","duration":60}`)
	assert.True(t, isError)
	assert.Contains(t, text, "duration")

	_, owner, err := w.svc.AddToken(ctx, "owner", bearertoken.Owner)
	require.NoError(t, err)
	assert.NotContains(t, toolNames(w.tools(owner)), agenttool.ToolGenerateVideo, "the owner has `hypomnema video`")

	worker := w.workerUnder("", "laptop", "")
	assert.NotContains(t, toolNames(w.tools(worker)), agenttool.ToolGenerateVideo)
}

// jobIDIn is the job's id the tool's answer names.
func jobIDIn(t *testing.T, text string) string {
	t.Helper()

	for word := range strings.FieldsSeq(text) {
		if id, ok := strings.CutPrefix(strings.Trim(word, ".,:()"), "vgen_"); ok {
			return "vgen_" + id
		}
	}

	require.Failf(t, "no job's id", "%s", text)

	return ""
}

// slowVideos takes a request after a while, as Ark's create may take longer than the server's write timeout.
type slowVideos struct{ after time.Duration }

func (s slowVideos) Generate(_ context.Context, req videogen.Request) (videogen.Job, error) {
	time.Sleep(s.after)

	return videogen.Job{ID: "vgen_slow", State: videogen.Queued, ChatID: req.ChatID, By: req.By}, nil
}

// Scenario (review of PR #2487): Ark takes longer to take a video than the server's write timeout. The Bot still
// gets the job's id, as an image or a search that outlasts it does.
func TestAVideoAskedLongerThanTheWriteTimeoutStillAnswers(t *testing.T) {
	t.Parallel()

	w := newWorldWith(t, 100*time.Millisecond, func(s *agentapi.Server) {
		s.WithVideoGeneration(slowVideos{after: 400 * time.Millisecond})
	})
	ctx := t.Context()

	_, _, err := w.svc.AddToken(ctx, "pi", bearertoken.Coordinator)
	require.NoError(t, err)
	chat, err := w.svc.CreateChat(ctx, "", "")
	require.NoError(t, err)
	pi, err := w.svc.AddBotToken(ctx, "pi", chat.ID, orchestration.DefaultBotID)
	require.NoError(t, err)

	status, text, isError := w.use(pi, agenttool.ToolGenerateVideo, `{"prompt":"a cat surfing"}`)
	require.Equal(t, http.StatusOK, status, text)
	assert.False(t, isError, text)
	assert.Contains(t, text, "vgen_slow")
}
