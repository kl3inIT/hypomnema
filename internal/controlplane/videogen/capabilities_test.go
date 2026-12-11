package videogen_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/videogen"
)

const (
	seedance25      = "doubao-seedance-2-5-260628"
	seedance25Flash = "doubao-seedance-2-5-flash-261115"
	seedance20      = "doubao-seedance-2-0-260128"
	seedance20Fast  = "doubao-seedance-2-0-fast-260128"
)

func input(role, mime, data string) videogen.Input {
	return videogen.Input{Role: role, MIME: mime, Data: []byte(data)}
}

func clip(role, mime string, seconds float64) videogen.Input {
	in := input(role, mime, "clip")
	in.Seconds = seconds

	return in
}

var (
	first = input(videogen.RoleFirstFrame, "image/png", "first")
	last  = input(videogen.RoleLastFrame, "image/png", "last")
	refA  = input(videogen.RoleReferenceImage, "image/png", "ref-a")
	refB  = input(videogen.RoleReferenceImage, "image/jpeg", "ref-b")
	wav   = input(videogen.RoleReferenceAudio, "audio/wav", "RIFF")
	mp4   = input(videogen.RoleReferenceVideo, "video/mp4", "mp4")
)

func ptr[T any](v T) *T { return &v }

// refusedAs asserts a request is refused with a refusal's code before Ark is asked.
func refusedAs(t *testing.T, w *world, req videogen.Request, code string) {
	t.Helper()

	req.By = "owner"
	if req.Prompt == "" {
		req.Prompt = "a cat surfing"
	}

	_, err := w.svc.Generate(t.Context(), req)
	require.ErrorIs(t, err, videogen.ErrInvalid)

	var r *videogen.RefusalError
	require.ErrorAs(t, err, &r, err.Error())
	assert.Equal(t, code, r.Code, err.Error())
	assert.Empty(t, w.ark.creates, "Ark is not asked")
}

// sent asks for a video and answers the body Ark was sent.
func sent(t *testing.T, w *world, req videogen.Request) map[string]any {
	t.Helper()

	req.By = "owner"
	if req.Prompt == "" {
		req.Prompt = "a cat surfing"
	}

	_, err := w.svc.Generate(t.Context(), req)
	require.NoError(t, err)
	require.NotEmpty(t, w.ark.creates)

	return w.ark.creates[len(w.ark.creates)-1].Body
}

func modelWorld(t *testing.T, model string) *world {
	t.Helper()

	return newWorld(t, oneKey(), videogen.Settings{Models: map[string]string{"seedance": model}})
}

// contentOf is the body's content after the prompt.
func contentOf(body map[string]any) []map[string]any {
	var out []map[string]any

	items, _ := body["content"].([]any)
	for i, c := range items {
		if m, ok := c.(map[string]any); ok && i > 0 {
			out = append(out, m)
		}
	}

	return out
}

func addressOf(t *testing.T, c map[string]any, kind string) string {
	t.Helper()

	media, ok := c[kind].(map[string]any)
	require.True(t, ok, "%v has no %s", c, kind)

	url, ok := media["url"].(string)
	require.True(t, ok, "%v has no url", media)

	return url
}

// Scenario: issue #2570, the probe of 10 December 2026, row by row against Seedance 2.5 (BeyondPilot#1156,
// SeedanceModesTest): each 200 row is sent as the probe sent it, and each 400 row is refused before Ark is asked.
func TestEveryProbeRow(t *testing.T) {
	t.Run("text only, 480p 16:9 5 s", func(t *testing.T) {
		body := sent(t, modelWorld(t, seedance25), videogen.Request{Resolution: "480p", Ratio: "16:9", Duration: 5})
		assert.Equal(t, []any{map[string]any{"type": "text", "text": "a cat surfing"}}, body["content"])
		assert.Equal(t, "480p", body["resolution"])
		assert.Equal(t, "16:9", body["ratio"])
		assert.InDelta(t, 5, body["duration"], 0)
	})

	t.Run("first frame with 16:9 is refused (400 TaskTypeConstraint)", func(t *testing.T) {
		refusedAs(t, modelWorld(t, seedance25), videogen.Request{
			Ratio: "16:9", Inputs: []videogen.Input{first},
		}, videogen.RefusedRatio)
	})

	t.Run("first frame with adaptive, and with no ratio", func(t *testing.T) {
		w := modelWorld(t, seedance25)
		body := sent(t, w, videogen.Request{Ratio: "adaptive", Inputs: []videogen.Input{first}})
		assert.Equal(t, "adaptive", body["ratio"])
		assert.Equal(t, []map[string]any{{
			"type": "image_url", "role": "first_frame",
			"image_url": map[string]any{"url": "data:image/png;base64,Zmlyc3Q="},
		}}, contentOf(body), "a frame goes inline")

		body = sent(t, w, videogen.Request{Prompt: "another", Inputs: []videogen.Input{first}})
		assert.NotContains(t, body, "ratio", "no ratio is sent unless asked")
	})

	t.Run("first + last frame with adaptive; with 16:9 refused", func(t *testing.T) {
		w := modelWorld(t, seedance25)
		body := sent(t, w, videogen.Request{
			Mode: videogen.ModeFirstLastFrame, Ratio: "adaptive", Inputs: []videogen.Input{first, last},
		})
		roles := []any{}
		for _, c := range contentOf(body) {
			roles = append(roles, c["role"])
		}

		assert.Equal(t, []any{"first_frame", "last_frame"}, roles)

		refusedAs(t, modelWorld(t, seedance25), videogen.Request{
			Mode: videogen.ModeFirstLastFrame, Ratio: "16:9", Inputs: []videogen.Input{first, last},
		}, videogen.RefusedRatio)
	})

	t.Run("2 reference images go as addresses", func(t *testing.T) {
		body := sent(t, modelWorld(t, seedance25), videogen.Request{Inputs: []videogen.Input{refA, refB}})
		for _, c := range contentOf(body) {
			assert.Equal(t, "reference_image", c["role"])
			assert.True(t, strings.HasPrefix(addressOf(t, c, "image_url"), publicURL+videogen.MediaPath))
		}
	})

	t.Run("first frame + reference image is refused (400)", func(t *testing.T) {
		refusedAs(t, modelWorld(t, seedance25), videogen.Request{Inputs: []videogen.Input{first, refA}},
			videogen.RefusedModeInputs)
		refusedAs(t, modelWorld(t, seedance25), videogen.Request{
			Mode: videogen.ModeReferences, Inputs: []videogen.Input{refA, first},
		}, videogen.RefusedModeInputs)
	})

	t.Run("reference image + audio; audio alone", func(t *testing.T) {
		w := modelWorld(t, seedance25)
		body := sent(t, w, videogen.Request{Inputs: []videogen.Input{refA, wav}})
		assert.Equal(t, "audio_url", contentOf(body)[1]["type"])
		assert.Equal(t, "reference_audio", contentOf(body)[1]["role"])

		body = sent(t, w, videogen.Request{Prompt: "a song", Inputs: []videogen.Input{wav}})
		assert.Len(t, contentOf(body), 1)
	})

	t.Run("seed 42", func(t *testing.T) {
		body := sent(t, modelWorld(t, seedance25), videogen.Request{Seed: ptr(int64(42))})
		assert.InDelta(t, 42, body["seed"], 0)
	})

	t.Run("draft", func(t *testing.T) {
		body := sent(t, modelWorld(t, seedance25), videogen.Request{Draft: true})
		assert.Equal(t, true, body["draft"])
		assert.Equal(t, "480p", body["resolution"], "a draft is made at 480p")
	})

	t.Run("1080p, 21:9, 12 s, no sound", func(t *testing.T) {
		body := sent(t, modelWorld(t, seedance25), videogen.Request{
			Resolution: "1080p", Ratio: "21:9", Duration: 12, Audio: ptr(false),
		})
		assert.Equal(t, false, body["generate_audio"])
		assert.Equal(t, "21:9", body["ratio"])
	})

	t.Run("4k", func(t *testing.T) {
		body := sent(t, modelWorld(t, seedance25), videogen.Request{Resolution: "4k", Duration: 5})
		assert.Equal(t, "4k", body["resolution"])
	})

	t.Run("16 and 17 s are sent; 3 is refused (400)", func(t *testing.T) {
		w := modelWorld(t, seedance25)
		assert.InDelta(t, 16, sent(t, w, videogen.Request{Duration: 16})["duration"], 0)
		assert.InDelta(t, 17, sent(t, w, videogen.Request{Prompt: "b", Duration: 17})["duration"], 0)
		assert.InDelta(t, 30, sent(t, w, videogen.Request{Prompt: "c", Duration: 30})["duration"], 0)
		assert.InDelta(t, -1, sent(t, w, videogen.Request{Prompt: "d", Duration: videogen.AutoDuration})["duration"], 0)

		refusedAs(t, modelWorld(t, seedance25), videogen.Request{Duration: 3}, videogen.RefusedDuration)
	})

	t.Run("camera_fixed is never sent (400)", func(t *testing.T) {
		body := sent(t, modelWorld(t, seedance25), videogen.Request{Inputs: []videogen.Input{first}})
		assert.NotContains(t, body, "camera_fixed")
	})

	t.Run("adaptive with no image", func(t *testing.T) {
		assert.Equal(t, "adaptive", sent(t, modelWorld(t, seedance25), videogen.Request{Ratio: "adaptive"})["ratio"])
	})

	t.Run("30 reference images go as addresses, never inline", func(t *testing.T) {
		refs := make([]videogen.Input, 0, 30)
		for i := range 30 {
			refs = append(refs, input(videogen.RoleReferenceImage, "image/png", strings.Repeat("x", i+1)))
		}

		body := sent(t, modelWorld(t, seedance25), videogen.Request{Inputs: refs})
		for _, c := range contentOf(body) {
			assert.NotContains(t, addressOf(t, c, "image_url"), "data:")
		}

		refusedAs(t, modelWorld(t, seedance25), videogen.Request{
			Inputs: append(refs, input(videogen.RoleReferenceImage, "image/png", "31")),
		}, videogen.RefusedReferenceLimit)
	})
}

// Scenario: issue #2570, row 1: each model's references are those of Ark's create-task reference (2.5: 30 images,
// 10 videos, 10 sounds, 30 s; 2.5 Flash: 10, 5, 5, 30 s; 2.0 and Fast: 9, 3, 3, 15 s, no sound alone), as
// BeyondPilot#1156 holds them.
func TestEachModelsReferences(t *testing.T) {
	for _, tc := range []struct {
		model                  string
		images, videos, audios int
		seconds                int
		audioAlone             bool
	}{
		{seedance25, 30, 10, 10, 30, true},
		{seedance25Flash, 10, 5, 5, 30, true},
		{seedance20, 9, 3, 3, 15, false},
		{seedance20Fast, 9, 3, 3, 15, false},
	} {
		t.Run(tc.model, func(t *testing.T) {
			c := videogen.CapabilitiesOf(tc.model)
			require.True(t, c.Known)
			assert.Equal(t, videogen.References{
				Images: tc.images, Videos: tc.videos, Audios: tc.audios, LongestSeconds: tc.seconds,
				AudioAlone: tc.audioAlone,
			}, c.References)
			assert.Equal(t, videogen.Modes(), c.Modes)

			many := func(in videogen.Input, n int) []videogen.Input {
				out := make([]videogen.Input, n)
				for i := range out {
					out[i] = in
					out[i].Data = []byte(strings.Repeat("y", i+1))
				}

				return out
			}

			refusedAs(t, modelWorld(t, tc.model), videogen.Request{
				Inputs: many(mp4, tc.videos+1),
			}, videogen.RefusedReferenceLimit)
			refusedAs(t, modelWorld(t, tc.model), videogen.Request{
				Inputs: many(wav, tc.audios+1),
			}, videogen.RefusedReferenceLimit)
			refusedAs(t, modelWorld(t, tc.model), videogen.Request{Inputs: []videogen.Input{
				clip(videogen.RoleReferenceVideo, "video/mp4", float64(tc.seconds)/2+1),
				clip(videogen.RoleReferenceVideo, "video/mp4", float64(tc.seconds)/2+1),
			}}, videogen.RefusedReferenceLimit)
			refusedAs(t, modelWorld(t, tc.model), videogen.Request{Inputs: []videogen.Input{
				clip(videogen.RoleReferenceVideo, "video/mp4", 1.5),
			}}, videogen.RefusedReferenceLimit)

			if tc.audioAlone {
				sent(t, modelWorld(t, tc.model), videogen.Request{Inputs: []videogen.Input{wav}})
			} else {
				refusedAs(t, modelWorld(t, tc.model), videogen.Request{Inputs: []videogen.Input{wav}},
					videogen.RefusedReferenceLimit)
				sent(t, modelWorld(t, tc.model), videogen.Request{Inputs: []videogen.Input{refA, wav}})
			}

			body := sent(t, modelWorld(t, tc.model), videogen.Request{Inputs: []videogen.Input{
				clip(videogen.RoleReferenceVideo, "video/mp4", float64(tc.seconds)),
			}})
			assert.Equal(t, "video_url", contentOf(body)[0]["type"])
			assert.Equal(t, "reference_video", contentOf(body)[0]["role"])
		})
	}
}

// Scenario: issue #2570, row 1: the rest of the table, model by model: durations (2.5 series 4 to 30, 2.0 series 4
// to 15, and Auto), resolutions, the first-frame ratio, seed and draft.
func TestEachModelsLimits(t *testing.T) {
	for _, tc := range []struct {
		model       string
		resolutions []string
		max         int
		frameRatios []string
		seed, draft bool
	}{
		{seedance25, []string{"480p", "720p", "1080p", "4k"}, 30, []string{"adaptive"}, true, true},
		{seedance25Flash, []string{"480p", "720p"}, 30, []string{"adaptive"}, false, false},
		{seedance20, []string{"480p", "720p", "1080p", "4k"}, 15, videogen.Ratios, false, false},
		{seedance20Fast, []string{"480p", "720p"}, 15, videogen.Ratios, false, false},
	} {
		t.Run(tc.model, func(t *testing.T) {
			c := videogen.CapabilitiesOf(tc.model)
			assert.Equal(t, tc.resolutions, c.Resolutions)
			assert.Equal(t, 4, c.MinDuration)
			assert.Equal(t, tc.max, c.MaxDuration)
			assert.True(t, c.Auto)
			assert.Equal(t, tc.frameRatios, c.FrameRatios)
			assert.Equal(t, tc.seed, c.Seed)
			assert.Equal(t, tc.draft, c.Draft)

			refusedAs(t, modelWorld(t, tc.model), videogen.Request{Duration: tc.max + 1}, videogen.RefusedDuration)
			sent(t, modelWorld(t, tc.model), videogen.Request{Duration: videogen.AutoDuration})

			if !tc.seed {
				refusedAs(t, modelWorld(t, tc.model), videogen.Request{Seed: ptr(int64(1))}, videogen.RefusedSeed)
			}

			if !tc.draft {
				refusedAs(t, modelWorld(t, tc.model), videogen.Request{Draft: true}, videogen.RefusedDraft)
			}

			if len(tc.frameRatios) > 1 {
				body := sent(t, modelWorld(t, tc.model), videogen.Request{Ratio: "16:9", Inputs: []videogen.Input{first}})
				assert.Equal(t, "16:9", body["ratio"], "2.0 keeps any ratio with a frame")
			}
		})
	}

	refusedAs(t, modelWorld(t, seedance25), videogen.Request{Draft: true, Resolution: "720p"}, videogen.RefusedDraft)
	refusedAs(t, modelWorld(t, seedance25Flash), videogen.Request{Resolution: "1080p"}, videogen.RefusedResolution)
}

// Scenario: issue #2570, row 1: a mode takes only its inputs, in their number, and an input of another kind is
// refused, never dropped.
func TestAModeTakesOnlyItsInputs(t *testing.T) {
	for name, tc := range map[string]struct {
		req  videogen.Request
		code string
	}{
		"text with a frame":       {videogen.Request{Mode: videogen.ModeText, Inputs: []videogen.Input{first}}, videogen.RefusedModeInputs},
		"two first frames":        {videogen.Request{Inputs: []videogen.Input{first, first}}, videogen.RefusedModeInputs},
		"a last frame alone":      {videogen.Request{Inputs: []videogen.Input{last}}, videogen.RefusedModeInputs},
		"references with nothing": {videogen.Request{Mode: videogen.ModeReferences}, videogen.RefusedModeInputs},
		"a GIF":                   {videogen.Request{Inputs: []videogen.Input{input("first_frame", "image/gif", "g")}}, videogen.RefusedInputType},
		"a WebM video":            {videogen.Request{Inputs: []videogen.Input{input("reference_video", "video/webm", "v")}}, videogen.RefusedInputType},
		"a sound over 15 MB": {videogen.Request{Inputs: []videogen.Input{{
			Role: videogen.RoleReferenceAudio, MIME: "audio/mpeg", Data: make([]byte, videogen.MaxAudioBytes+1),
		}}}, videogen.RefusedInputTooLarge},
	} {
		t.Run(name, func(t *testing.T) { refusedAs(t, modelWorld(t, seedance25), tc.req, tc.code) })
	}

	_, err := modelWorld(t, seedance25).svc.Generate(t.Context(), videogen.Request{
		Prompt: "x", By: "owner", Mode: "storyboard",
	})
	require.ErrorIs(t, err, videogen.ErrInvalid)
}

// Scenario: issue #2570, decision 3: with no https public address Ark could fetch from, reference media are refused
// with that reason; frames, sent inline, still go.
func TestReferencesNeedAPublicAddress(t *testing.T) {
	w := newWorldWith(t, oneKey(), videogen.Settings{Models: map[string]string{"seedance": seedance25}}, "")

	refusedAs(t, w, videogen.Request{Inputs: []videogen.Input{refA}}, videogen.RefusedNoPublicOrigin)
	sent(t, w, videogen.Request{Inputs: []videogen.Input{first}})
}

// Scenario: issue #2570, decision 3: Ark fetches a reference at its address without a sign-in, with ranges, until the
// job ends; a token that names nothing is 404. The address is answered before the job is kept, as Ark may fetch at
// once.
func TestArkFetchesAReferenceUntilTheJobEnds(t *testing.T) {
	w := modelWorld(t, seedance25)
	body := sent(t, w, videogen.Request{Inputs: []videogen.Input{refA, mp4}})
	address := addressOf(t, contentOf(body)[1], "video_url")
	token := strings.TrimPrefix(address, publicURL+videogen.MediaPath)

	mux := http.NewServeMux()
	mux.HandleFunc("GET "+videogen.MediaPath+"{token}", w.svc.ServeMedia)

	fetch := func(path, rng string) (int, string, http.Header) {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		if rng != "" {
			req.Header.Set("Range", rng)
		}

		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		resp := rec.Result()
		defer func() { _ = resp.Body.Close() }()
		data, _ := io.ReadAll(resp.Body)

		return resp.StatusCode, string(data), resp.Header
	}

	status, data, header := fetch(videogen.MediaPath+token, "")
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, "mp4", data)
	assert.Equal(t, "video/mp4", header.Get("Content-Type"))
	assert.Equal(t, "private, no-store", header.Get("Cache-Control"))

	status, _, _ = fetch(videogen.MediaPath+token, "bytes=1-")
	assert.Equal(t, http.StatusPartialContent, status)

	status, _, _ = fetch(videogen.MediaPath+strings.Repeat("a", 52), "")
	assert.Equal(t, http.StatusNotFound, status)

	w.ark.set("cgt-1", w.ark.succeeded("cgt-1"))
	w.svc.Poll(t.Context())
	status, _, _ = fetch(videogen.MediaPath+token, "")
	assert.Equal(t, http.StatusNotFound, status, "the job ended")
}

// Scenario: issue #2570, row 7: a job keeps its inputs, so Make again reads back the mode and every file.
func TestAJobKeepsItsInputs(t *testing.T) {
	w := modelWorld(t, seedance25)
	j, err := w.svc.Generate(t.Context(), videogen.Request{
		Prompt: "x", By: "owner", Inputs: []videogen.Input{refA, clip(videogen.RoleReferenceAudio, "audio/wav", 4)},
	})
	require.NoError(t, err)

	got := w.job(t, j.ID)
	assert.Equal(t, videogen.ModeReferences, got.Params.Mode)
	assert.Equal(t, []videogen.InputParam{
		{Role: "reference_image", MIME: "image/png", Bytes: 5},
		{Role: "reference_audio", MIME: "audio/wav", Bytes: 4, Seconds: 4},
	}, got.Params.Inputs)

	path, mime, err := w.svc.InputFile(t.Context(), j.ID, 1)
	require.NoError(t, err)
	assert.Equal(t, "audio/wav", mime)
	assert.FileExists(t, path)

	_, _, err = w.svc.InputFile(t.Context(), j.ID, 2)
	require.ErrorIs(t, err, videogen.ErrNotFound)

	// A request Ark refuses keeps nothing.
	w.ark.refuse["k1"] = http.StatusBadRequest
	_, err = w.svc.Generate(t.Context(), videogen.Request{Prompt: "y", By: "owner", Inputs: []videogen.Input{first}})
	require.Error(t, err)
	assert.Equal(t, 1, w.dirs(t), "only the first job's folder")
}

// Scenario: issue #2570, row 4: a draft that succeeded is made final at 1080p or 4k with the key that made it, sending
// only the draft's task and the resolution; the final keeps the draft's mode and inputs. A draft not done, a
// video that is not a draft, another resolution and a draft past 14 days are refused.
func TestADraftIsMadeFinal(t *testing.T) {
	w := modelWorld(t, seedance25)
	draft, err := w.svc.Generate(t.Context(), videogen.Request{
		Prompt: "a cat", By: "owner", Draft: true, Seed: ptr(int64(7)), Inputs: []videogen.Input{first},
	})
	require.NoError(t, err)

	_, err = w.svc.Final(t.Context(), videogen.FinalRequest{DraftID: draft.ID, Resolution: "1080p", By: "owner"})
	assert.True(t, refusal(err, videogen.RefusedFinal), "a draft not done: %v", err)

	w.ark.set("cgt-1", w.ark.succeeded("cgt-1"))
	w.svc.Poll(t.Context())

	_, err = w.svc.Final(t.Context(), videogen.FinalRequest{DraftID: draft.ID, Resolution: "720p", By: "owner"})
	assert.True(t, refusal(err, videogen.RefusedFinal), "720p: %v", err)

	final, err := w.svc.Final(t.Context(), videogen.FinalRequest{DraftID: draft.ID, Resolution: "4k", By: "owner"})
	require.NoError(t, err)

	assert.Equal(t, map[string]any{
		"model": seedance25, "resolution": "4k",
		"content": []any{map[string]any{"type": "draft_task", "draft_task": map[string]any{"id": "cgt-1"}}},
	}, w.ark.creates[1].Body)
	assert.Equal(t, "k1", w.ark.creates[1].Key)

	assert.Equal(t, draft.ID, final.Params.DraftOf)
	assert.False(t, final.Params.Draft)
	assert.Equal(t, "4k", final.Params.Resolution)
	assert.Equal(t, videogen.ModeFirstFrame, final.Params.Mode)
	assert.Equal(t, "a cat", final.Prompt)
	_, _, err = w.svc.InputFile(t.Context(), final.ID, 0)
	require.NoError(t, err, "the final keeps the draft's first frame")

	_, err = w.svc.Final(t.Context(), videogen.FinalRequest{DraftID: final.ID, Resolution: "4k", By: "owner"})
	assert.True(t, refusal(err, videogen.RefusedFinal), "a final is not a draft: %v", err)

	w.clock.add(15 * 24 * time.Hour)
	_, err = w.svc.Final(t.Context(), videogen.FinalRequest{DraftID: draft.ID, Resolution: "1080p", By: "owner"})
	assert.True(t, refusal(err, videogen.RefusedFinal), "past 14 days: %v", err)
}

func refusal(err error, code string) bool {
	var r *videogen.RefusalError

	return errors.As(err, &r) && r.Code == code
}

// Scenario: issue #2570, row 4 and probe row 18: a queued draft is canceled with Ark's DELETE and fails as
// canceled; a running task, which Ark will not delete (409), is ErrRunning.
func TestAQueuedDraftIsCanceled(t *testing.T) {
	w := modelWorld(t, seedance25)
	j, err := w.svc.Generate(t.Context(), videogen.Request{Prompt: "x", By: "owner", Draft: true})
	require.NoError(t, err)

	got, err := w.svc.Cancel(t.Context(), j.ID, "owner")
	require.NoError(t, err)
	assert.Equal(t, videogen.Failed, got.State)
	assert.Contains(t, got.Error, "canceled")
	assert.Equal(t, []string{"cgt-1"}, w.ark.deleted)

	j, err = w.svc.Generate(t.Context(), videogen.Request{Prompt: "y", By: "owner", Draft: true})
	require.NoError(t, err)
	w.ark.set("cgt-2", map[string]any{"status": "running"})
	w.svc.Poll(t.Context())

	_, err = w.svc.Cancel(t.Context(), j.ID, "owner")
	require.ErrorIs(t, err, videogen.ErrRunning)

	// Ark started it between two polls.
	j, err = w.svc.Generate(t.Context(), videogen.Request{Prompt: "z", By: "owner", Draft: true})
	require.NoError(t, err)
	w.ark.deleteStatus = http.StatusConflict
	_, err = w.svc.Cancel(t.Context(), j.ID, "owner")
	require.ErrorIs(t, err, videogen.ErrRunning)
}

// Scenario: issue #2570 (BeyondPilot#1156, design decision 4): an endpoint id is not in the table until Ark names the
// model behind it on a task; from then on it takes what that model takes, so a fixed ratio with a frame is refused
// before sending (probe row 2).
func TestAnEndpointTakesWhatArkSaysItServes(t *testing.T) {
	const endpoint = "ep-20261026142005-2gr72"

	w := modelWorld(t, endpoint)
	assert.False(t, w.svc.Capabilities(t.Context(), endpoint).Known)

	sent(t, w, videogen.Request{Ratio: "16:9", Inputs: []videogen.Input{first}})
	w.svc.Poll(t.Context())

	c := w.svc.Capabilities(t.Context(), endpoint)
	assert.True(t, c.Known)
	assert.Equal(t, "Seedance 2.5", c.Name)
	jobs, err := w.svc.List(t.Context(), nil, 1)
	require.NoError(t, err)
	assert.Equal(t, seedance25, jobs[0].ArkModel)

	_, err = w.svc.Generate(t.Context(), videogen.Request{
		Prompt: "another", By: "owner", Ratio: "16:9", Inputs: []videogen.Input{first},
	})
	assert.True(t, refusal(err, videogen.RefusedRatio), "%v", err)
}

// Scenario: issue #2505, row 3; issue #2570, row 5: the tokens of a second are Ark's width × height × 24 / 1024, and a
// known model's price makes them dollars.
func TestTheEstimateIsArksFormulaAtTheModelsPrice(t *testing.T) {
	assert.InDelta(t, 21600, videogen.TokensPerSecond("720p"), 0)
	assert.InDelta(t, 9607.5, videogen.TokensPerSecond("480p"), 0)
	assert.InDelta(t, 48600, videogen.TokensPerSecond("1080p"), 0)
	assert.InDelta(t, 194400, videogen.TokensPerSecond("4k"), 0, "5 s of 4k are 972,000; Ark counted 980,100")

	c := videogen.CapabilitiesOf(seedance25)
	cost, ok := c.Cost("720p", int64(5*videogen.TokensPerSecond("720p")))
	require.True(t, ok)
	assert.InDelta(t, 1.08, cost, 1e-9)

	_, ok = videogen.CapabilitiesOf("ep-20261026142005-2gr72").Cost("720p", 1000)
	assert.False(t, ok, "an endpoint has no price")
}

// Scenario: issue #2505, row 1: a seed asked is sent to Ark and kept; a request without one sends none.
func TestASeedIsSentAndKept(t *testing.T) {
	w := newWorld(t, oneKey(), videogen.Settings{})

	j, err := w.svc.Generate(t.Context(), videogen.Request{
		Prompt: "a cat surfing", Duration: 5, Resolution: "720p", Seed: ptr(int64(42)), By: "owner",
	})
	require.NoError(t, err)
	assert.InDelta(t, 42, w.ark.creates[0].Body["seed"], 0)
	assert.Equal(t, int64(42), *w.job(t, j.ID).Params.Seed)

	w.generate(t)
	assert.NotContains(t, w.ark.creates[1].Body, "seed")

	for _, bad := range []int64{-1, videogen.MaxSeed + 1} {
		_, err = w.svc.Generate(t.Context(), videogen.Request{Prompt: "x", Seed: &bad, By: "owner"})
		require.ErrorIs(t, err, videogen.ErrInvalid)
	}
}

// Scenario: issue #2570 review: a final Ark refuses leaves the draft's reference addresses closed, as the draft's job
// ended; and Ark's refusal leaves no file or address of the final.
func TestARefusedFinalLeavesTheDraftsAddressesClosed(t *testing.T) {
	w := modelWorld(t, seedance25)
	draft, err := w.svc.Generate(t.Context(), videogen.Request{
		Prompt: "a cat", By: "owner", Draft: true, Inputs: []videogen.Input{refA},
	})
	require.NoError(t, err)

	address := addressOf(t, contentOf(w.ark.creates[0].Body)[0], "image_url")
	token := strings.TrimPrefix(address, publicURL+videogen.MediaPath)

	w.ark.set("cgt-1", w.ark.succeeded("cgt-1"))
	w.svc.Poll(t.Context())

	mux := http.NewServeMux()
	mux.HandleFunc("GET "+videogen.MediaPath+"{token}", w.svc.ServeMedia)

	status := func() int {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, videogen.MediaPath+token, nil))

		return rec.Code
	}
	require.Equal(t, http.StatusNotFound, status(), "the draft's job ended")

	w.ark.refuse["k1"] = http.StatusTooManyRequests

	_, err = w.svc.Final(t.Context(), videogen.FinalRequest{DraftID: draft.ID, Resolution: "1080p", By: "owner"})
	require.Error(t, err)

	assert.Equal(t, http.StatusNotFound, status(), "Ark refused the final: the draft's address stays closed")
	assert.Equal(t, 1, w.dirs(t), "only the draft's folder")
}

// Scenario: issue #2570 review: Seedance 1.0 Pro Fast takes no last frame, while 1.0 Pro does.
func TestProFastTakesNoLastFrame(t *testing.T) {
	assert.False(t, videogen.CapabilitiesOf("doubao-seedance-1-0-pro-fast-250528").Takes(videogen.ModeFirstLastFrame))
	assert.True(t, videogen.CapabilitiesOf("doubao-seedance-1-0-pro-fast-250528").Takes(videogen.ModeFirstFrame))
	assert.True(t, videogen.CapabilitiesOf("doubao-seedance-1-0-pro-250528").Takes(videogen.ModeFirstLastFrame))
}
