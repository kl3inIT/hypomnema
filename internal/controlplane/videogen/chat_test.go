package videogen_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/videogen"
)

// Scenario: issue #2474, row 4: a chat asks for a video, then asks for the same while it is made: it gets the same
// job and Ark is asked once, as OpenClaw's duplicate guard answers the task of the same request key in the same
// session. Another chat, or the same chat with another prompt or another first frame, gets a job of its own; once
// the job has ended, the same request makes a new one.
func TestARepeatReturnsTheOpenJob(t *testing.T) {
	w := newWorld(t, oneKey(), videogen.Settings{})
	ctx := t.Context()

	frame := func(data string) []videogen.Input {
		return []videogen.Input{{Role: videogen.RoleFirstFrame, MIME: "image/png", Data: []byte(data)}}
	}
	ask := func(chat, prompt string, images []videogen.Input) videogen.Job {
		t.Helper()

		j, err := w.svc.Generate(ctx, videogen.Request{
			Prompt: prompt, Duration: 5, Resolution: "720p", By: "bot_1", ChatID: chat, Inputs: images,
		})
		require.NoError(t, err)

		return j
	}

	first := ask("chat-1", "a cat surfing", frame("png-1"))
	assert.False(t, first.Repeat)

	again := ask("chat-1", "  a cat surfing ", frame("png-1"))
	assert.Equal(t, first.ID, again.ID)
	assert.True(t, again.Repeat)
	assert.Equal(t, videogen.Queued, again.State)
	require.Len(t, w.ark.creates, 1, "Ark is asked once")

	others := map[string]videogen.Job{
		"another chat":        ask("chat-2", "a cat surfing", frame("png-1")),
		"another prompt":      ask("chat-1", "a dog surfing", frame("png-1")),
		"another first frame": ask("chat-1", "a cat surfing", frame("png-2")),
	}
	for name, j := range others {
		assert.NotEqual(t, first.ID, j.ID, name)
		assert.False(t, j.Repeat, name)
	}

	require.Len(t, w.ark.creates, 4)

	w.ark.set(first.TaskID, map[string]any{"status": "failed"})
	w.svc.Poll(ctx)
	require.Equal(t, videogen.Failed, w.job(t, first.ID).State)

	after := ask("chat-1", "a cat surfing", frame("png-1"))
	assert.NotEqual(t, first.ID, after.ID, "an ended job is not answered again")
	assert.False(t, after.Repeat)
}

// Scenario (issue #2489): a duplicate request waiting on hold stops immediately when its context is canceled instead
// of waiting for the first request's Ark call to finish, and releases its lock reference cleanly.
func TestACanceledDuplicateStopsWaitingForTheLock(t *testing.T) {
	w := newWorld(t, oneKey(), videogen.Settings{})
	w.ark.createStarted = make(chan struct{}, 1)
	w.ark.createRelease = make(chan struct{})

	req := videogen.Request{Prompt: "a cat surfing", By: "bot_1", ChatID: "chat-1"}

	firstDone := make(chan videogen.Job, 1)
	firstErr := make(chan error, 1)

	go func() {
		j, err := w.svc.Generate(t.Context(), req)
		firstErr <- err
		firstDone <- j
	}()

	<-w.ark.createStarted

	dupCtx, cancel := context.WithCancel(t.Context())
	dupErr := make(chan error, 1)

	go func() {
		_, err := w.svc.Generate(dupCtx, req)
		dupErr <- err
	}()

	cancel()

	select {
	case err := <-dupErr:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("canceled duplicate request kept waiting on the in-flight lock")
	}

	close(w.ark.createRelease)
	require.NoError(t, <-firstErr)
	first := <-firstDone

	again, err := w.svc.Generate(t.Context(), req)
	require.NoError(t, err)
	assert.Equal(t, first.ID, again.ID)
	assert.True(t, again.Repeat)
}

// Scenario: issue #2474, row 4: OnDone is told of each job once, when it ends: one that succeeded, after its file is
// in place, and one that failed. A poll after the end tells it nothing more, and a job still open nothing at all.
func TestAJobsEndIsToldOnce(t *testing.T) {
	w := newWorld(t, oneKey(), videogen.Settings{})
	ctx := t.Context()

	// A second apart, so that they are polled in this order.
	made := w.generateIn(t, "chat-1")
	w.clock.add(time.Second)
	failed := w.generateIn(t, "chat-2")
	w.clock.add(time.Second)
	open := w.generateIn(t, "chat-3")

	w.ark.set(made.TaskID, w.ark.succeeded(made.TaskID))
	w.ark.set(failed.TaskID, map[string]any{"status": "failed", "error": map[string]any{
		"code": "OutputVideoSensitiveContentDetected", "message": "the video may contain sensitive content",
	}})
	w.ark.set(open.TaskID, map[string]any{"status": "running"})

	w.svc.Poll(ctx)
	w.svc.Poll(ctx)

	require.Len(t, w.ended, 2)
	assert.Equal(t, made.ID, w.ended[0].ID)
	assert.Equal(t, videogen.Succeeded, w.ended[0].State)
	assert.Equal(t, "chat-1", w.ended[0].ChatID)
	assert.FileExists(t, w.dir+"/"+made.ID+"/video.mp4", "told once the file is in place")

	assert.Equal(t, failed.ID, w.ended[1].ID)
	assert.Equal(t, videogen.Failed, w.ended[1].State)
	assert.Equal(t, "chat-2", w.ended[1].ChatID)
	assert.Contains(t, w.ended[1].Error, "sensitive content")

	assert.Contains(t, videogen.DoneText(w.ended[0]), "MEDIA:generated-videos/"+made.ID+"/video.mp4")
	assert.Contains(t, videogen.DoneText(w.ended[0]), "(5 s, 720p, 16:9)")
	assert.Contains(t, videogen.DoneText(w.ended[1]), failed.ID+" asked for in this chat failed")
	assert.NotContains(t, videogen.DoneText(w.ended[1]), "MEDIA:")
}

// Scenario: issue #2474, row 6: a MEDIA line names a video by MediaRef. The Bot that asked for it reads it, within
// the limit asked; another Bot, a video not done and a reference that is not a video's are told apart.
func TestAGeneratedVideoIsReadByTheBotThatAskedForIt(t *testing.T) {
	w := newWorld(t, oneKey(), videogen.Settings{})
	ctx := t.Context()

	j, err := w.svc.Generate(ctx, videogen.Request{Prompt: "a cat surfing", By: "bot_1", ChatID: "chat-1"})
	require.NoError(t, err)

	ref := videogen.MediaRef(j.ID)
	assert.Equal(t, "generated-videos/"+j.ID+"/video.mp4", ref)

	_, ok, err := w.svc.Media(ctx, "bot_1", ref, 1<<20)
	assert.True(t, ok)
	require.ErrorIs(t, err, videogen.ErrNotReady)

	w.ark.set(j.TaskID, w.ark.succeeded(j.TaskID))
	w.svc.Poll(ctx)

	for _, asked := range []string{ref, "./" + ref} {
		m, ok, err := w.svc.Media(ctx, "bot_1", asked, 1<<20)
		require.NoError(t, err, asked)
		assert.True(t, ok)
		assert.Equal(t, j.ID+".mp4", m.Name)
		assert.Equal(t, "an mp4 file", string(m.Data))
	}

	_, ok, err = w.svc.Media(ctx, "bot_2", ref, 1<<20)
	assert.True(t, ok)
	require.ErrorIs(t, err, videogen.ErrNotFound, "another Bot's video is not there for it")

	_, _, err = w.svc.Media(ctx, "bot_1", ref, 4)
	require.ErrorIs(t, err, videogen.ErrTooLarge)

	_, _, err = w.svc.Media(ctx, "bot_1", videogen.MediaRef("vgen_aaaaaaaaaaaaaaaaaaaaaaaaaa"), 1<<20)
	require.ErrorIs(t, err, videogen.ErrNotFound)

	for _, other := range []string{
		"out/video.mp4", "generated-videos/x/video.mp4", "generated-videos/" + j.ID + "/a.mp4",
	} {
		_, ok, err := w.svc.Media(ctx, "bot_1", other, 1<<20)
		assert.False(t, ok, other)
		require.NoError(t, err)
	}
}
