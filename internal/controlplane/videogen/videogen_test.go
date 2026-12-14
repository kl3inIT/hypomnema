package videogen_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/videogen"
	"github.com/kl3inIT/hypomnema/internal/controlplane/videos/ffmpeg"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// fakeArk is Volcengine Ark's video tasks: it makes a task for each create, answers each task with the status the
// test set, and serves the video file, all through httptest.
type fakeArk struct {
	srv *httptest.Server

	mu sync.Mutex
	// creates are the create requests, in order: the key each was asked with and its body.
	creates []arkCreate
	// refuse answers a create asked with that key with that status.
	refuse map[string]int
	// createDelay holds each create that long before it is taken.
	createDelay time.Duration
	// createStarted, when non-nil, is closed on the first create; createRelease, when non-nil, blocks create until closed.
	createStarted chan struct{}
	createRelease chan struct{}
	// tasks are each task's answer, by id; getStatus, when set, answers every poll with it.
	tasks     map[string]map[string]any
	getStatus int
	polls     int
	// deleted are the tasks deleted; deleteStatus, when set, answers a delete with it.
	deleted      []string
	deleteStatus int
	// video is the video file's bytes; videoStatus, when set, answers the download with it.
	video       []byte
	videoStatus int
	downloads   int
}

type arkCreate struct {
	Key  string
	Body map[string]any
}

func newFakeArk(t *testing.T) *fakeArk {
	t.Helper()

	a := &fakeArk{refuse: map[string]int{}, tasks: map[string]map[string]any{}, video: []byte("an mp4 file")}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v3/contents/generations/tasks", a.create)
	mux.HandleFunc("GET /api/v3/contents/generations/tasks/{id}", a.get)
	mux.HandleFunc("DELETE /api/v3/contents/generations/tasks/{id}", a.remove)
	mux.HandleFunc("GET /files/video.mp4", a.file)
	a.srv = httptest.NewServer(mux)
	t.Cleanup(a.srv.Close)

	return a
}

func (a *fakeArk) create(w http.ResponseWriter, r *http.Request) {
	if a.createStarted != nil {
		select {
		case a.createStarted <- struct{}{}:
		default:
		}
	}

	if a.createRelease != nil {
		<-a.createRelease
	}

	time.Sleep(a.createDelay)

	a.mu.Lock()
	defer a.mu.Unlock()

	key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")

	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	a.creates = append(a.creates, arkCreate{Key: key, Body: body})

	if status := a.refuse[key]; status != 0 {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"error":{"code":"AccessDenied","message":"no access"}}`)

		return
	}

	id := fmt.Sprintf("cgt-%d", len(a.creates))
	a.tasks[id] = map[string]any{"id": id, "model": "doubao-seedance-2-5-260628", "status": "queued",
		"created_at": time.Now().Unix(), "execution_expires_after": 172800}
	_, _ = fmt.Fprintf(w, `{"id":%q}`, id)
}

func (a *fakeArk) get(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.polls++

	if a.getStatus != 0 {
		w.WriteHeader(a.getStatus)
		_, _ = io.WriteString(w, `{"error":{"code":"InternalServiceError","message":"busy"}}`)

		return
	}

	task, ok := a.tasks[r.PathValue("id")]
	if !ok {
		w.WriteHeader(http.StatusNotFound)

		return
	}

	raw, err := json.Marshal(task)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)

		return
	}

	_, _ = w.Write(raw)
}

func (a *fakeArk) remove(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.deleteStatus != 0 {
		w.WriteHeader(a.deleteStatus)
		_, _ = io.WriteString(w, `{"error":{"code":"InvalidAction.RunningTaskDeletion","message":"running"}}`)

		return
	}

	a.deleted = append(a.deleted, r.PathValue("id"))
}

func (a *fakeArk) file(w http.ResponseWriter, _ *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.downloads++

	if a.videoStatus != 0 {
		w.WriteHeader(a.videoStatus)

		return
	}

	_, _ = w.Write(a.video)
}

// set changes a task's answer.
func (a *fakeArk) set(id string, fields map[string]any) {
	a.mu.Lock()
	defer a.mu.Unlock()

	for k, v := range fields {
		a.tasks[id][k] = v
	}
}

func (a *fakeArk) succeeded(id string) map[string]any {
	return map[string]any{
		"status": "succeeded", "content": map[string]any{"video_url": a.srv.URL + "/files/video.mp4"},
		"usage": map[string]any{"completion_tokens": 108900, "total_tokens": 108900}, "seed": 78674,
		"resolution": "720p", "ratio": "16:9", "duration": 5,
	}
}

// clock is a clock the test moves.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(d)
}

// ledger keeps the rows recorded; every chat has the key "key-of-<chat>".
type ledger struct {
	mu   sync.Mutex
	rows []videogen.Usage
}

func (l *ledger) KeyOf(_ context.Context, chatID string) (string, bool) {
	return "key-of-" + chatID, true
}

func (l *ledger) Record(_ context.Context, u videogen.Usage) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.rows = append(l.rows, u)

	return nil
}

func (l *ledger) recorded() []videogen.Usage {
	l.mu.Lock()
	defer l.mu.Unlock()

	return append([]videogen.Usage(nil), l.rows...)
}

type world struct {
	ark    *fakeArk
	svc    *videogen.Service
	clock  *clock
	ledger *ledger
	db     *sql.DB
	dir    string
	// thumbs are the videos a thumbnail was made of.
	thumbs []string
	// ended are the jobs OnDone was told of, in order.
	ended []videogen.Job
}

func newWorld(t *testing.T, keys []videogen.Key, set videogen.Settings) *world {
	t.Helper()

	return newWorldWith(t, keys, set, publicURL)
}

// newWorldWith is a world whose control plane has a public address, or none when it is empty.
func newWorldWith(t *testing.T, keys []videogen.Key, set videogen.Settings, public string) *world {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	w := &world{
		ark: newFakeArk(t), clock: &clock{now: time.Now().Truncate(time.Millisecond)}, ledger: &ledger{},
		db: db, dir: filepath.Join(t.TempDir(), "generated-videos"),
	}

	w.svc, err = videogen.New(videogen.Config{
		DB: db, Dir: w.dir, ArkURL: w.ark.srv.URL + "/api/v3", PublicURL: public, Clock: w.clock, Ledger: w.ledger,
		Keys:     func(context.Context) ([]videogen.Key, error) { return keys, nil },
		Settings: func(context.Context) (videogen.Settings, error) { return set, nil },
		Tools:    func(context.Context) (ffmpeg.Tools, error) { return ffmpeg.Tools{}, nil },
		Thumbnail: func(_ context.Context, _ ffmpeg.Tools, video, out string) error {
			w.thumbs = append(w.thumbs, video)

			return os.WriteFile(out, []byte("jpeg"), 0o600)
		},
		OnDone: func(_ context.Context, j videogen.Job) { w.ended = append(w.ended, j) },
	})
	require.NoError(t, err)

	return w
}

// publicURL is the control plane's public address in the tests.
const publicURL = "https://cp.example"

func oneKey() []videogen.Key {
	return []videogen.Key{{Provider: videogen.ProviderSeedance, Name: "video-seedance", Value: "k1"}}
}

func (w *world) generate(t *testing.T) videogen.Job {
	t.Helper()

	return w.generateIn(t, "chat-1")
}

func (w *world) generateIn(t *testing.T, chatID string) videogen.Job {
	t.Helper()

	j, err := w.svc.Generate(t.Context(), videogen.Request{
		Prompt: "a cat surfing", Duration: 5, Resolution: "720p", Ratio: "16:9", By: "owner", ChatID: chatID,
	})
	require.NoError(t, err)

	return j
}

// dirs counts the jobs' folders.
func (w *world) dirs(t *testing.T) int {
	t.Helper()

	entries, err := os.ReadDir(w.dir)
	require.NoError(t, err)

	return len(entries)
}

func (w *world) job(t *testing.T, id string) videogen.Job {
	t.Helper()

	j, err := w.svc.Get(t.Context(), id)
	require.NoError(t, err)

	return j
}

// Scenario: issue #2474, row 3: each status Ark answers maps to the job's state, an end status ends the job, and a
// status Ark never documented fails it at once rather than being polled forever.
func TestThePollerMapsEveryArkStatusAndFailsOnAnUnknownOne(t *testing.T) {
	for _, tc := range []struct {
		status string
		want   string
		why    string
	}{
		{"queued", videogen.Queued, ""},
		{"running", videogen.Running, ""},
		{"succeeded", videogen.Succeeded, ""},
		{"failed", videogen.Failed, "OutputVideoSensitiveContentDetected: the video may contain sensitive content"},
		{"cancelled", videogen.Failed, "the task cancelled"}, //nolint:misspell // Ark's status
		{"expired", videogen.Failed, "the task expired"},
		{"paused", videogen.Failed, `unknown task status "paused"`},
	} {
		t.Run(tc.status, func(t *testing.T) {
			w := newWorld(t, oneKey(), videogen.Settings{})
			j := w.generate(t)
			assert.Equal(t, videogen.Queued, j.State)

			fields := map[string]any{"status": tc.status}
			if tc.status == "succeeded" {
				fields = w.ark.succeeded(j.TaskID)
			}

			if tc.status == "failed" {
				fields["error"] = map[string]any{
					"code": "OutputVideoSensitiveContentDetected", "message": "the video may contain sensitive content",
				}
			}

			w.ark.set(j.TaskID, fields)
			w.svc.Poll(t.Context())

			got := w.job(t, j.ID)
			assert.Equal(t, tc.want, got.State)
			assert.Contains(t, got.Error, tc.why)
			assert.Equal(t, got.State == videogen.Succeeded || got.State == videogen.Failed, got.Done())

			if got.Done() {
				require.Len(t, w.ledger.recorded(), 1, "an ended job writes one ledger row")
			} else {
				assert.Empty(t, w.ledger.recorded(), "an open job writes no ledger row yet")
			}

			// A job that ended is not asked again.
			polls := w.ark.polls
			w.svc.Poll(t.Context())

			if got.Done() {
				assert.Equal(t, polls, w.ark.polls)
			}
		})
	}
}

// Scenario: issue #2474, row 3: a poll that fails counts, a poll that answers clears the count, and the twentieth
// failed poll in a row fails the job (new-api's TASK_POLL_MAX_FAILURES).
func TestTwentyFailedPollsInARowFailTheJob(t *testing.T) {
	w := newWorld(t, oneKey(), videogen.Settings{})
	j := w.generate(t)

	w.ark.mu.Lock()
	w.ark.getStatus = http.StatusInternalServerError
	w.ark.mu.Unlock()

	for range 19 {
		w.svc.Poll(t.Context())
	}

	got := w.job(t, j.ID)
	assert.Equal(t, videogen.Queued, got.State)
	assert.Equal(t, 19, got.PollFailures)
	assert.Contains(t, got.Error, "HTTP 500")

	// One answer clears the count.
	w.ark.mu.Lock()
	w.ark.getStatus = 0
	w.ark.mu.Unlock()
	w.ark.set(j.TaskID, map[string]any{"status": "running"})
	w.svc.Poll(t.Context())

	got = w.job(t, j.ID)
	assert.Equal(t, videogen.Running, got.State)
	assert.Equal(t, 0, got.PollFailures)

	w.ark.mu.Lock()
	w.ark.getStatus = http.StatusBadGateway
	w.ark.mu.Unlock()

	for range 19 {
		w.svc.Poll(t.Context())
	}

	assert.Equal(t, videogen.Running, w.job(t, j.ID).State)

	w.svc.Poll(t.Context())

	got = w.job(t, j.ID)
	assert.Equal(t, videogen.Failed, got.State)
	assert.Contains(t, got.Error, "20 polls failed in a row")
	require.Len(t, w.ledger.recorded(), 1)
	assert.Equal(t, "key-of-chat-1", w.ledger.recorded()[0].KeyID)
	assert.NotEmpty(t, w.ledger.recorded()[0].Error)
}

// Scenario: issue #2474, row 3: a job whose deadline, Ark's execution_expires_after from the task's creation, has
// passed fails without asking Ark again.
func TestAJobPastItsDeadlineFails(t *testing.T) {
	w := newWorld(t, oneKey(), videogen.Settings{})
	j := w.generate(t)

	w.ark.set(j.TaskID, map[string]any{"status": "running", "execution_expires_after": 3600})
	w.svc.Poll(t.Context())
	assert.Equal(t, videogen.Running, w.job(t, j.ID).State)

	polls := w.ark.polls

	w.clock.add(2 * time.Hour)
	w.svc.Poll(t.Context())

	got := w.job(t, j.ID)
	assert.Equal(t, videogen.Failed, got.State)
	assert.Contains(t, got.Error, "deadline")
	assert.Equal(t, polls, w.ark.polls)
}

// Scenario: issue #2474, rows 5 and 8: a task that succeeded is downloaded before the job is marked done; a download
// that fails leaves the job open and is tried again; once it is in place the job keeps what Ark answered, has its
// thumbnail, and writes one ledger row of the completion tokens on the chat's key.
func TestASucceededJobDownloadsTheFileBeforeItIsMarkedDone(t *testing.T) {
	w := newWorld(t, oneKey(), videogen.Settings{})
	j := w.generate(t)
	video := filepath.Join(w.dir, j.ID, "video.mp4")

	w.ark.set(j.TaskID, w.ark.succeeded(j.TaskID))
	w.ark.mu.Lock()
	w.ark.videoStatus = http.StatusServiceUnavailable
	w.ark.mu.Unlock()

	w.svc.Poll(t.Context())

	got := w.job(t, j.ID)
	assert.False(t, got.Done(), "a video not downloaded is not done")
	assert.Equal(t, 1, got.PollFailures)
	assert.NoFileExists(t, video)
	assert.Empty(t, w.ledger.recorded())

	_, err := w.svc.File(t.Context(), j.ID, "video.mp4")
	require.ErrorIs(t, err, videogen.ErrNotReady)

	w.ark.mu.Lock()
	w.ark.videoStatus = 0
	w.ark.mu.Unlock()

	w.svc.Poll(t.Context())

	got = w.job(t, j.ID)
	require.Equal(t, videogen.Succeeded, got.State)
	assert.Equal(t, int64(108900), got.CompletionTokens)
	assert.Equal(t, 5, got.Duration)
	assert.Equal(t, "720p", got.Resolution)
	assert.Equal(t, "16:9", got.Ratio)
	require.NotNil(t, got.Seed)
	assert.Equal(t, int64(78674), *got.Seed)
	assert.Equal(t, int64(len("an mp4 file")), got.FileBytes)
	assert.True(t, got.Thumbnail)
	assert.Equal(t, []string{video}, w.thumbs)

	path, err := w.svc.File(t.Context(), j.ID, "video.mp4")
	require.NoError(t, err)
	assert.Equal(t, video, path)

	raw, err := os.ReadFile(video) //nolint:gosec // The test's own folder.
	require.NoError(t, err)
	assert.Equal(t, "an mp4 file", string(raw))
	assert.FileExists(t, filepath.Join(w.dir, j.ID, "thumbnail.jpg"))

	assert.Equal(t, []videogen.Usage{{
		KeyID: "key-of-chat-1", Provider: "seedance", Model: "doubao-seedance-2-5-260628", CompletionTokens: 108900,
		Duration: 0,
	}}, w.ledger.recorded())
	assert.Equal(t, 2, w.ark.downloads)
}

// Scenario: issue #2474, row 2: the keys are asked least recently used first, one never asked before the others and
// by their numbers; a key refused moves the request to the next; the task is read with the key that made it.
func TestTheKeysAreAskedLeastRecentlyUsedFirst(t *testing.T) {
	keys := []videogen.Key{
		{Provider: "seedance", Name: "video-seedance-2", Value: "k2"},
		{Provider: "seedance", Name: "video-seedance", Value: "k1"},
		{Provider: "seedance", Name: "video-seedance-3", Value: "k3"},
	}
	w := newWorld(t, keys, videogen.Settings{})

	// Each in a chat of its own: a chat asking again for its open video gets that one (TestARepeatReturnsTheOpenJob).
	for i := range 4 {
		w.generateIn(t, fmt.Sprintf("chat-%c", 'a'+i))
		w.clock.add(time.Second)
	}

	var used []string
	for _, c := range w.ark.creates {
		used = append(used, c.Key)
	}

	assert.Equal(t, []string{"k1", "k2", "k3", "k1"}, used)

	chain, err := w.svc.Chain(t.Context())
	require.NoError(t, err)
	require.Len(t, chain, 1)

	var order []string
	for _, k := range chain[0].Keys {
		order = append(order, k.Name)
	}

	assert.Equal(t, []string{"video-seedance-2", "video-seedance-3", "video-seedance"}, order)

	// k2 is next; refused, the request goes on to k3, and the job is polled with k3.
	w.ark.mu.Lock()
	w.ark.refuse["k2"] = http.StatusTooManyRequests
	w.ark.creates = nil
	w.ark.mu.Unlock()

	j := w.generate(t)
	assert.Equal(t, []string{"k2", "k3"}, []string{w.ark.creates[0].Key, w.ark.creates[1].Key})
	assert.Empty(t, w.ledger.recorded())
	assert.NotEmpty(t, j.TaskID)
}

// Scenario: issue #2474, row 2: a key's secret name is video-<provider>, then video-<provider>-<n>.
func TestKeyNames(t *testing.T) {
	assert.Equal(t, "video-seedance", videogen.KeyName("seedance", 1))
	assert.Equal(t, "video-seedance-3", videogen.KeyName("seedance", 3))

	for name, want := range map[string]int{"video-seedance": 1, "video-seedance-2": 2} {
		p, n, ok := videogen.ParseKeyName(name)
		assert.True(t, ok, name)
		assert.Equal(t, "seedance", p)
		assert.Equal(t, want, n)
	}

	for _, name := range []string{
		"seedance-ark-test", "video-seedance-1", "video-seedance-02", "video-runway", "speech-soniox",
	} {
		_, _, ok := videogen.ParseKeyName(name)
		assert.False(t, ok, name)
	}

	assert.Equal(t, "video-seedance-2",
		videogen.NextKeyName("seedance", []string{"video-seedance", "video-seedance-3", "seedance-ark-test"}))
}

// Scenario: issue #2474, row 1: the model the owner sets is sent as it is, an Ark endpoint id included; a request
// refused for itself (400) fails at once on one key and is written to the ledger.
func TestTheModelSettingTakesAnEndpointID(t *testing.T) {
	w := newWorld(t, oneKey(), videogen.Settings{Models: map[string]string{"seedance": "ep-20261026142005-2gr72"}})
	j := w.generate(t)

	assert.Equal(t, "ep-20261026142005-2gr72", j.Model)
	body := w.ark.creates[0].Body
	assert.Equal(t, "ep-20261026142005-2gr72", body["model"])
	assert.Equal(t, "720p", body["resolution"])
	assert.Equal(t, "16:9", body["ratio"])
	assert.InDelta(t, 5, body["duration"], 0)
	assert.Equal(t, []any{map[string]any{"type": "text", "text": "a cat surfing"}}, body["content"])

	w2 := newWorld(t, oneKey(), videogen.Settings{})
	w2.ark.refuse["k1"] = http.StatusBadRequest
	_, err := w2.svc.Generate(t.Context(), videogen.Request{
		Prompt: "x", By: "owner", ChatID: "c", Inputs: []videogen.Input{
			{Role: videogen.RoleFirstFrame, MIME: "image/png", Data: []byte("png")},
		},
	})
	require.ErrorIs(t, err, videogen.ErrInvalid)
	require.Len(t, w2.ledger.recorded(), 1)
	assert.Equal(t, "doubao-seedance-2-5-260628", w2.ledger.recorded()[0].Model)

	assert.Equal(t, []any{
		map[string]any{"type": "text", "text": "x"},
		map[string]any{
			"type": "image_url", "role": "first_frame", "image_url": map[string]any{"url": "data:image/png;base64,cG5n"},
		},
	}, w2.ark.creates[0].Body["content"])
}

// Scenario: issue #2474, row 1: a provider switched off is not asked, and one with no key says how to add one.
func TestAProviderOffOrWithoutAKeyIsNotAsked(t *testing.T) {
	w := newWorld(t, oneKey(), videogen.Settings{Off: []string{"seedance"}})
	_, err := w.svc.Generate(t.Context(), videogen.Request{Prompt: "x", By: "owner"})
	require.ErrorIs(t, err, videogen.ErrUnavailable)

	w = newWorld(t, nil, videogen.Settings{})
	_, err = w.svc.Generate(t.Context(), videogen.Request{Prompt: "x", By: "owner"})
	require.ErrorIs(t, err, videogen.ErrUnavailable)
	assert.Contains(t, err.Error(), "video-seedance")
	assert.Empty(t, w.ark.creates)
}
