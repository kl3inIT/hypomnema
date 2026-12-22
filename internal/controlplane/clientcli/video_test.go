package clientcli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/videogen"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// theArk stands for Volcengine Ark's video tasks: it keeps each create's body and the key it was asked with,
// answers each task with the status the test sets, and serves the video.
type theArk struct {
	srv *httptest.Server

	mu      sync.Mutex
	key     string
	body    map[string]any
	status  string
	failure string
}

func newTheArk(t *testing.T) *theArk {
	t.Helper()

	a := &theArk{status: "queued"}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v3/contents/generations/tasks", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()

		a.key = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		_ = json.NewDecoder(r.Body).Decode(&a.body)
		_, _ = w.Write([]byte(`{"id":"cgt-1"}`))
	})
	mux.HandleFunc("GET /api/v3/contents/generations/tasks/cgt-1", func(w http.ResponseWriter, _ *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()

		if err := json.NewEncoder(w).Encode(map[string]any{
			"id": "cgt-1", "model": "doubao-seedance-2-5-260628", "status": a.status,
			"content":    map[string]any{"video_url": a.srv.URL + "/video.mp4"},
			"error":      map[string]any{"code": "InputTextSensitiveContentDetected", "message": a.failure},
			"usage":      map[string]any{"completion_tokens": 108900},
			"resolution": "720p", "ratio": "16:9", "duration": 5,
		}); err != nil {
			t.Error(err)
		}
	})
	mux.HandleFunc("GET /video.mp4", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("mp4")) })
	a.srv = httptest.NewServer(mux)
	t.Cleanup(a.srv.Close)

	return a
}

func (a *theArk) set(status, failure string) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.status, a.failure = status, failure
}

// theVideoSettings keeps what the owner sets for the video providers in memory, as the gateway keeps it.
type theVideoSettings struct {
	mu  sync.Mutex
	set videogen.Settings
}

func (s *theVideoSettings) settings(context.Context) (videogen.Settings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.set, nil
}

func (s *theVideoSettings) SetVideoProvider(_ context.Context, provider string, on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.set.Off = nil
	if !on {
		s.set.Off = []string{provider}
	}

	return nil
}

func (s *theVideoSettings) SetVideoModel(_ context.Context, provider, model string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.set.Models = map[string]string{provider: model}

	return nil
}

func (s *theVideoSettings) SetVideoOrder(_ context.Context, providers []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.set.Order = providers

	return nil
}

// Scenario: issue #2474, rows 1, 2 and 9. The owner looks after the video provider from the terminal: Seedance not
// set up, then a key read from standard input into the vault as video-seedance, the Ark endpoint id as its model,
// switched off and on, ordered. A Bot's pi asks for a 5 s 720p video with a first frame and sound: the answer is at
// once, queued, and Ark is asked with the endpoint id and the key. Once the control plane has the video,
// `video get --out` saves it and says what was made; a video that failed says why.
func TestTheVideoCommands(t *testing.T) {
	t.Parallel()

	ark := newTheArk(t)
	keys := &vaultOfKeys{values: map[string]string{"seedance-ark-test": "not a video key"}}
	settings := &theVideoSettings{}

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	gen, err := videogen.New(videogen.Config{
		DB: db, Dir: filepath.Join(t.TempDir(), "generated-videos"), ArkURL: ark.srv.URL + "/api/v3",
		Settings: settings.settings,
		Keys: func(context.Context) ([]videogen.Key, error) {
			var out []videogen.Key

			for name, value := range keys.values {
				if p, _, ok := videogen.ParseKeyName(name); ok {
					out = append(out, videogen.Key{Provider: p, Name: name, Value: value})
				}
			}

			return out, nil
		},
	})
	require.NoError(t, err)

	w := newWorldWith(t, nil, func(s *clientapi.Server) {
		s.WithSecrets(keys).WithVideoGeneration(gen, settings)
	})
	_, owner, err := w.svc.AddToken(t.Context(), "cli-owner", bearertoken.Owner)
	require.NoError(t, err)
	w.loginWith(t, owner)

	out, err := w.cmd(t, "video", "providers")
	require.NoError(t, err)
	assert.Equal(t, "1\tseedance\tnot set up\tdoubao-seedance-2-5-260628\tno key\n", out)

	out, err = w.cmdIn(t, "ark-key\n", "video", "keys", "add", "seedance", "--key-file", "-")
	require.NoError(t, err)
	assert.Equal(t, "seedance's key is kept in the vault as video-seedance\n", out)
	assert.Equal(t, "ark-key", keys.values["video-seedance"])

	out, err = w.cmd(t, "video", "model", "seedance", "ep-20261026142005-2gr72")
	require.NoError(t, err)
	assert.Equal(t, "1\tseedance\tready\tep-20261026142005-2gr72\tkeys video-seedance\n", out)

	out, err = w.cmd(t, "video", "providers", "set", "seedance", "off")
	require.NoError(t, err)
	assert.Equal(t, "video provider seedance is off\n", out)

	_, err = w.cmd(t, "video", "generate", "a", "cat")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "turned off")

	_, err = w.cmd(t, "video", "providers", "set", "seedance", "on")
	require.NoError(t, err)

	_, err = w.cmd(t, "video", "order", "seedance")
	require.NoError(t, err)
	assert.Equal(t, []string{"seedance"}, settings.set.Order)

	_, _, err = w.svc.AddToken(t.Context(), "pi", bearertoken.Coordinator)
	require.NoError(t, err)

	chat, err := w.svc.CreateChat(t.Context(), "", "videos")
	require.NoError(t, err)

	piToken, err := w.svc.AddBotToken(t.Context(), "pi", chat.ID, orchestration.DefaultBotID)
	require.NoError(t, err)
	w.loginWith(t, piToken)

	dir := t.TempDir()
	frame := filepath.Join(dir, "cat.png")
	require.NoError(t, os.WriteFile(frame, pngImage, 0o600))

	out, err = w.cmd(t, "video", "generate", "a", "cat", "surfing", "--duration", "5", "--resolution", "720p",
		"--ratio", "16:9", "--audio", "on", "--seed", "42", "--image", frame)
	require.NoError(t, err)

	lines := strings.Split(strings.TrimSpace(out), "\n")
	require.Len(t, lines, 2, out)

	fields := strings.Split(lines[0], "\t")
	require.Len(t, fields, 4, out)
	id := fields[0]
	assert.True(t, strings.HasPrefix(id, "vgen_"), id)
	assert.Equal(t, []string{"queued", "seedance", "ep-20261026142005-2gr72"}, fields[1:])
	assert.Contains(t, lines[1], "hypomnema video get "+id+" --wait")

	assert.Equal(t, "ark-key", ark.key)
	assert.Equal(t, "ep-20261026142005-2gr72", ark.body["model"])
	assert.Equal(t, true, ark.body["generate_audio"])
	assert.InDelta(t, 42, ark.body["seed"], 0)
	content, _ := ark.body["content"].([]any)
	require.Len(t, content, 2)
	assert.Equal(t, map[string]any{"type": "text", "text": "a cat surfing"}, content[0])
	img, _ := content[1].(map[string]any)
	assert.Equal(t, "first_frame", img["role"])

	job, err := gen.Get(t.Context(), id)
	require.NoError(t, err)
	assert.Equal(t, chat.ID, job.ChatID)
	assert.Equal(t, orchestration.DefaultBotID, job.By)

	_, err = w.cmd(t, "video", "generate", "x", "--image", frame, "--image", frame)
	require.ErrorIs(t, err, ErrUsage, "several images each name their role")

	ark.set("succeeded", "")
	gen.Poll(t.Context())

	out, err = w.cmd(t, "video", "get", id, "--out", dir+"/")
	require.NoError(t, err)

	saved := filepath.Join(dir, id+".mp4")
	assert.Equal(t, saved+"\nMade by seedance with ep-20261026142005-2gr72: 5 s 720p 16:9, 3 B ("+id+
		", 108900 tokens).\n", out)

	raw, err := os.ReadFile(saved) //nolint:gosec // The test's own folder.
	require.NoError(t, err)
	assert.Equal(t, "mp4", string(raw))

	_, err = w.cmd(t, "video", "get", id, "--out", dir+"/")
	require.Error(t, err, "a file already there is not replaced")

	out, err = w.cmd(t, "video", "generate", "a", "dog")
	require.NoError(t, err)
	failed := strings.Split(out, "\t")[0]

	ark.set("failed", "the prompt may contain sensitive content")
	gen.Poll(t.Context())

	_, err = w.cmd(t, "video", "get", failed, "--wait")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the prompt may contain sensitive content")

	w.loginWith(t, owner)

	out, err = w.cmd(t, "video", "keys", "rm", "seedance", "video-seedance")
	require.NoError(t, err)
	assert.Equal(t, "video-seedance was removed from the vault\n", out)
	assert.Equal(t, map[string]string{"seedance-ark-test": "not a video key"}, keys.values)
}

// Scenario: issue #2570: from the terminal, a draft from a first and a last frame, made final at 4k once it is done;
// references, each file's role read from its kind, sent as addresses Ark fetches; and a queued draft canceled.
func TestTheVideoModeCommands(t *testing.T) {
	t.Parallel()

	var (
		mu      sync.Mutex
		bodies  []map[string]any
		deleted []string
	)

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v3/contents/generations/tasks", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, body)
		_, _ = w.Write([]byte(`{"id":"cgt-` + strconv.Itoa(len(bodies)) + `"}`))
	})
	mux.HandleFunc("GET /api/v3/contents/generations/tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewEncoder(w).Encode(map[string]any{
			"id": r.PathValue("id"), "model": "doubao-seedance-2-5-260628", "status": "succeeded",
			"content": map[string]any{"video_url": "http://" + r.Host + "/video.mp4"}, "resolution": "480p",
			"ratio": "16:9", "duration": 5,
		}); err != nil {
			t.Error(err)
		}
	})
	mux.HandleFunc("DELETE /api/v3/contents/generations/tasks/{id}", func(_ http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		deleted = append(deleted, r.PathValue("id"))
	})
	mux.HandleFunc("GET /video.mp4", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("mp4")) })
	ark := httptest.NewServer(mux)
	t.Cleanup(ark.Close)

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	gen, err := videogen.New(videogen.Config{
		DB: db, Dir: filepath.Join(t.TempDir(), "generated-videos"), ArkURL: ark.URL + "/api/v3",
		PublicURL: "https://cp.example",
		Keys: func(context.Context) ([]videogen.Key, error) {
			return []videogen.Key{{Provider: "seedance", Name: "video-seedance", Value: "k"}}, nil
		},
	})
	require.NoError(t, err)

	w := newWorldWith(t, nil, func(s *clientapi.Server) { s.WithVideoGeneration(gen, &theVideoSettings{}) })
	_, owner, err := w.svc.AddToken(t.Context(), "cli-owner", bearertoken.Owner)
	require.NoError(t, err)
	w.loginWith(t, owner)

	dir := t.TempDir()
	write := func(name string, data []byte) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, data, 0o600))

		return path
	}
	first, last := write("first.png", pngImage), write("last.png", pngImage)
	song := write("song.wav", []byte("RIFF\x24\x00\x00\x00WAVEfmt "))
	clip := write("move.mov", []byte("\x00\x00\x00\x14ftypqt  a mov"))

	out, err := w.cmd(t, "video", "generate", "a", "cat", "--draft", "--first-frame", first, "--last-frame", last,
		"--json")
	require.NoError(t, err)

	var draft struct {
		ID   string `json:"id"`
		Mode string `json:"mode"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &draft))
	assert.Equal(t, "first_last_frame", draft.Mode)
	assert.Equal(t, true, bodies[0]["draft"])
	assert.Equal(t, "480p", bodies[0]["resolution"])
	assert.NotContains(t, bodies[0], "ratio", "no ratio is sent with a frame unless asked")

	gen.Poll(t.Context())

	out, err = w.cmd(t, "video", "final", draft.ID, "--resolution", "4k")
	require.NoError(t, err)
	assert.Contains(t, out, "queued")
	assert.Equal(t, map[string]any{
		"model": "doubao-seedance-2-5-260628", "resolution": "4k",
		"content": []any{map[string]any{"type": "draft_task", "draft_task": map[string]any{"id": "cgt-1"}}},
	}, bodies[1])

	_, err = w.cmd(t, "video", "generate", "a", "song", "--reference", first, "--reference", song,
		"--reference", clip)
	require.NoError(t, err)

	var kinds []string
	items, _ := bodies[2]["content"].([]any)
	for _, c := range items[1:] {
		c, _ := c.(map[string]any)
		kind, _ := c["type"].(string)
		role, _ := c["role"].(string)
		kinds = append(kinds, kind+" "+role)
	}

	assert.Equal(t, []string{
		"image_url reference_image", "audio_url reference_audio", "video_url reference_video",
	}, kinds)

	out, err = w.cmd(t, "video", "generate", "a", "dog", "--draft")
	require.NoError(t, err)
	queued := strings.Split(out, "\t")[0]

	out, err = w.cmd(t, "video", "cancel", queued)
	require.NoError(t, err)
	assert.Contains(t, out, "failed")
	assert.Equal(t, []string{"cgt-4"}, deleted)
}
