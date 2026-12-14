package videogen_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/videogen"
)

// Scenario: issue #2595, P2: in the references mode a request says it edits or extends a reference video, as Ark's
// omni_reference_task_type says it; an edit is sent with an adaptive ratio and duration -1, an extend with an
// adaptive ratio and its length, and a fixed ratio or length that Seedance 2.5 refuses for them is refused first.
func TestAnEditOrAnExtendAsksWhatArkTakes(t *testing.T) {
	edit := []videogen.Input{refA, clip(videogen.RoleReferenceVideo, "video/mp4", 6)}

	t.Run("edit: adaptive ratio and the model's length", func(t *testing.T) {
		body := sent(t, modelWorld(t, seedance25), videogen.Request{
			Mode: videogen.ModeReferences, Task: videogen.TaskEdit, Inputs: edit,
		})
		assert.Equal(t, "edit", body["omni_reference_task_type"])
		assert.Equal(t, "adaptive", body["ratio"])
		assert.InDelta(t, -1, body["duration"], 0)
	})

	t.Run("extend: adaptive ratio and the length asked", func(t *testing.T) {
		body := sent(t, modelWorld(t, seedance25), videogen.Request{
			Task: videogen.TaskExtend, Duration: 8, Inputs: []videogen.Input{mp4},
		})
		assert.Equal(t, "extend", body["omni_reference_task_type"])
		assert.Equal(t, "adaptive", body["ratio"])
		assert.InDelta(t, 8, body["duration"], 0)
	})

	t.Run("reference: a fixed ratio and length", func(t *testing.T) {
		body := sent(t, modelWorld(t, seedance25), videogen.Request{
			Task: videogen.TaskReference, Ratio: "16:9", Duration: 5, Inputs: []videogen.Input{refA, mp4},
		})
		assert.Equal(t, "reference", body["omni_reference_task_type"])
		assert.Equal(t, "16:9", body["ratio"])
	})

	t.Run("no task: Ark tells it, and none is sent", func(t *testing.T) {
		body := sent(t, modelWorld(t, seedance25), videogen.Request{Ratio: "16:9", Inputs: []videogen.Input{mp4}})
		assert.NotContains(t, body, "omni_reference_task_type")
	})

	for name, tc := range map[string]struct {
		model string
		req   videogen.Request
		code  string
	}{
		"edit with a fixed ratio": {
			seedance25, videogen.Request{Task: videogen.TaskEdit, Ratio: "16:9", Inputs: edit}, videogen.RefusedRatio,
		},
		"edit with a length": {
			seedance25, videogen.Request{Task: videogen.TaskEdit, Duration: 5, Inputs: edit}, videogen.RefusedDuration,
		},
		"extend with a fixed ratio": {
			seedance25, videogen.Request{Task: videogen.TaskExtend, Ratio: "9:16", Inputs: edit}, videogen.RefusedRatio,
		},
		"edit without a reference video": {
			seedance25, videogen.Request{Task: videogen.TaskEdit, Inputs: []videogen.Input{refA}}, videogen.RefusedTask,
		},
		"extend without a reference video": {
			seedance25, videogen.Request{Task: videogen.TaskExtend, Inputs: []videogen.Input{refA, wav}},
			videogen.RefusedTask,
		},
		"edit of a 3 s clip": {
			seedance25, videogen.Request{
				Task: videogen.TaskEdit, Inputs: []videogen.Input{clip(videogen.RoleReferenceVideo, "video/mp4", 3)},
			}, videogen.RefusedReferenceLimit,
		},
		"a task on Seedance 2.0": {
			seedance20, videogen.Request{Task: videogen.TaskEdit, Inputs: edit}, videogen.RefusedTask,
		},
		"a task with a first frame": {
			seedance25, videogen.Request{Task: videogen.TaskEdit, Inputs: []videogen.Input{first}},
			videogen.RefusedTask,
		},
	} {
		t.Run(name, func(t *testing.T) { refusedAs(t, modelWorld(t, tc.model), tc.req, tc.code) })
	}

	t.Run("an unknown task", func(t *testing.T) {
		_, err := modelWorld(t, seedance25).svc.Generate(t.Context(), videogen.Request{
			Prompt: "x", By: "owner", Task: "remix", Inputs: []videogen.Input{mp4},
		})
		require.ErrorIs(t, err, videogen.ErrInvalid)
	})

	t.Run("the job keeps its task", func(t *testing.T) {
		w := modelWorld(t, seedance25)
		j, err := w.svc.Generate(t.Context(), videogen.Request{
			Prompt: "x", By: "owner", Task: videogen.TaskEdit, Inputs: edit,
		})
		require.NoError(t, err)
		assert.Equal(t, videogen.TaskEdit, j.Params.Task)
		assert.Equal(t, "adaptive", j.Params.Ratio)
		assert.Equal(t, videogen.AutoDuration, j.Params.Duration)
	})
}

// Scenario: issue #2595, P3: a reference's address row is deleted by the poller's sweep once no final can open it
// again, a draft's life after it closed; an address that still answers, or closed lately, is kept.
func TestTheSweepDeletesOldReferenceAddresses(t *testing.T) {
	w := modelWorld(t, seedance25)

	rows := func() int {
		var n int
		require.NoError(t, w.db.QueryRowContext(t.Context(), "SELECT count(*) FROM video_generation_media").Scan(&n))

		return n
	}

	sent(t, w, videogen.Request{Inputs: []videogen.Input{refA, mp4}})
	w.ark.set("cgt-1", w.ark.succeeded("cgt-1"))
	w.svc.Poll(t.Context())

	sent(t, w, videogen.Request{Prompt: "a dog", Inputs: []videogen.Input{refB}})
	require.Equal(t, 3, rows())

	w.svc.Sweep(t.Context())
	assert.Equal(t, 3, rows(), "the first job's addresses closed now; the second's answer")

	w.clock.add(14 * 24 * time.Hour)
	w.svc.Sweep(t.Context())
	assert.Equal(t, 3, rows(), "a final of a draft may still open them")

	w.clock.add(4 * 24 * time.Hour)
	w.svc.Sweep(t.Context())
	assert.Equal(t, 0, rows(), "the second job's addresses expired 48 hours after they were made, and the first's long ago")
}
