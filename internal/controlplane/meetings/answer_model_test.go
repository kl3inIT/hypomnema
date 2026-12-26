package meetings_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/meetings"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/meetingstore"
)

const sonnet = "claude-subscription/claude-sonnet-5-6"

// pick picks the model that writes the suggestions.
func (w *world) pick(t *testing.T, model string) {
	t.Helper()

	require.NoError(t, w.store.SetSettings(t.Context(), meetingstore.SettingsUpdate{AnswerModel: &model}))
}

// Scenario (issue #3006): the owner picks another model for the suggestions while a meeting is recorded and one is
// being written. That one is finished by its own model; the next is asked of the picked one, with its largest output,
// and each keeps the model that wrote it. Picking none goes back to the default. The notes keep their model, and
// picking theirs leaves the suggestions'.
func TestThePickedModelWritesFromTheNextPress(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	w.model.maxOutput = map[string]int64{"codex/gpt-luna": 4321}
	m := w.recordingWith(t, meetings.LiveStart{Kind: meetingstore.Online}, "tab: When?")

	_, model := w.press(t, m.ID)
	assert.Equal(t, sonnet, model.body["model"], "nothing picked")

	w.pick(t, " codex/gpt-luna ")

	model.pieces <- "\"Friday.\""
	model.ended <- nil
	assert.Equal(t, sonnet, w.last(t, m.ID, ended).Model)

	model = w.answer(t, m.ID, toSay, "\"On Friday.\"")
	assert.Equal(t, "codex/gpt-luna", model.body["model"])
	assert.InDelta(t, 4321, model.body["max_tokens"], 0)

	require.NoError(t, w.store.SetSettings(ctx, meetingstore.SettingsUpdate{NotesModel: new("other-notes")}))
	assert.Equal(t, "codex/gpt-luna", w.answer(t, m.ID, toSay, "\"Friday it is.\"").body["model"])

	w.pick(t, "")
	assert.Equal(t, sonnet, w.answer(t, m.ID, toSay, "\"Yes.\"").body["model"])

	all, err := w.svc.Answers(ctx, m.ID)
	require.NoError(t, err)

	wrote := make([]string, 0, len(all))
	for _, a := range all {
		wrote = append(wrote, a.Model)
	}

	assert.Equal(t, []string{sonnet, "codex/gpt-luna", "codex/gpt-luna", sonnet}, wrote)

	w.pick(t, "codex/gpt-luna")
	_, err = w.svc.End(ctx, m.ID)
	require.NoError(t, err)
	w.svc.Work(ctx)
	require.NotEmpty(t, w.model.asked)
	assert.Contains(t, w.model.asked[0], `"model":"other-notes"`)
}

// Scenario: the gateway no longer serves the picked model, whether its name is gone or no account has it any more,
// also when a picture went with the request. The thread names the model and the setting, no other model is asked, and
// the meeting goes on, ends and gets its notes.
func TestAPickedModelNoLongerServedSaysWhereToPickAnother(t *testing.T) {
	t.Parallel()

	for name, err := range map[string]error{
		"its name is gone":  fmt.Errorf("%w: model", modelgateway.ErrNotFound),
		"no account has it": &modelgateway.CompletionError{Status: http.StatusNotFound, Message: "not served"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			ctx := t.Context()
			w.pick(t, "codex/gpt-old")
			m := w.recordingWith(t, meetings.LiveStart{Kind: meetingstore.Online}, "tab: When?")
			const why = "The gateway serves no chat model named codex/gpt-old. Pick another under Suggestions model in " +
				"Meetings → Settings, then try again."

			_, model := w.press(t, m.ID)
			model.ended <- err

			a := w.last(t, m.ID, ended)
			assert.Equal(t, meetingstore.AnswerFailed, a.State)
			assert.Equal(t, why, a.Failure)
			assert.Equal(t, "codex/gpt-old", a.Model)

			w.say(t, m.ID, "mic: Friday.")

			// A 404 can be the picture's fault, so it is asked once more without it, of the same model.
			_, model = w.ask(t, m.ID, meetings.Ask{Action: meetingstore.Assist, Picture: picture(t)})
			model.ended <- &modelgateway.CompletionError{Status: http.StatusNotFound, Message: "a request with a picture failed"}
			model = w.asked(t)
			assert.Equal(t, "codex/gpt-old", model.body["model"])
			model.ended <- err
			assert.Equal(t, why, w.last(t, m.ID, ended).Failure)

			_, err := w.svc.End(ctx, m.ID)
			require.NoError(t, err)
			w.svc.Work(ctx)

			d, err := w.svc.Get(ctx, m.ID)
			require.NoError(t, err)
			assert.Len(t, d.Lines, 2)
			assert.Equal(t, meetingstore.NotesReady, d.Meeting.Notes.State)
		})
	}
}

// Scenario: the picked model takes no effort: it is asked without, so that a provider that refuses the parameter still
// answers.
func TestAPickedModelWithoutEffortIsAskedWithoutIt(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.model.noEffort = "cohere/command"
	w.pick(t, "cohere/command")
	m := w.recordingWith(t, meetings.LiveStart{Kind: meetingstore.Online}, "tab: When?")

	assert.NotContains(t, w.answer(t, m.ID, toSay, "\"Friday.\"").body, "reasoning_effort")

	w.pick(t, "")
	assert.Equal(t, "low", w.answer(t, m.ID, toSay, "\"Friday.\"").body["reasoning_effort"])
}

// Scenario: the picked model reads no picture: it answers without it, itself, and the thread does not say there was
// one.
func TestAPickedModelThatReadsNoPictureAnswersWithoutIt(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.pick(t, "opencode/blind")
	m := w.recordingWith(t, meetings.LiveStart{Kind: meetingstore.Online}, "tab: What is the total?")

	_, model := w.ask(t, m.ID, meetings.Ask{Action: meetingstore.Assist, Picture: picture(t)})
	assert.Equal(t, "opencode/blind", model.body["model"])
	assert.Len(t, model.pictures(t), 1)
	model.ended <- &modelgateway.CompletionError{Status: http.StatusBadRequest, Message: "no images"}

	model = w.asked(t)
	assert.Equal(t, "opencode/blind", model.body["model"])
	assert.Empty(t, model.pictures(t))
	model.pieces <- "I do not know."
	model.ended <- nil

	a := w.last(t, m.ID, ended)
	assert.Equal(t, meetingstore.AnswerDone, a.State)
	assert.Equal(t, "opencode/blind", a.Model)
	assert.False(t, a.Picture)
}

// Scenario: a meeting with everything the suggestions keep is deleted: its prep note, questions, answers, translations
// and choice of sources go, and its pieces in the search index, words included.
func TestDeletingAMeetingLeavesNothingOfItsSuggestions(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	m := w.recordingWith(t, meetings.LiveStart{
		Kind: meetingstore.Online, TranslateTo: "vi", PrepNote: "zulubrief",
		LeftOut: meetingstore.LeftOut{Notes: []string{"zulunote.md"}},
	}, "tab: The zuluterm launch.")
	require.NoError(t, w.store.Translate(ctx, m.ID, 1, "zuludich"))
	w.answer(t, m.ID, question("zuluquestion?"), "zuluanswer")

	_, err := w.svc.End(ctx, m.ID)
	require.NoError(t, err)

	// Another meeting's question indexes it.
	next := w.recordingWith(t, meetings.LiveStart{Kind: meetingstore.Online}, "tab: Hello.")
	require.Contains(t, w.documents(t, next.ID, "zuluterm launch"), "zuluterm")

	kept := map[string]string{
		"prep note": "SELECT count(*) FROM meetings WHERE prep_note = 'zulubrief'",
		"sources":   "SELECT count(*) FROM meetings WHERE left_out LIKE '%zulunote%'",
		"thread":    "SELECT count(*) FROM meeting_answers WHERE question || text LIKE '%zuluquestion%zuluanswer%'",
		"lines":     "SELECT count(*) FROM meeting_lines WHERE translation = 'zuludich'",
		"pieces":    "SELECT count(*) FROM answer_passages WHERE text LIKE '%zuluterm%'",
		"index":     "SELECT count(*) FROM answer_passages_fts WHERE answer_passages_fts MATCH 'zuluterm'",
	}
	for name, query := range kept {
		assert.Positive(t, w.count(t, query), name)
	}

	require.NoError(t, w.svc.Delete(ctx, m.ID))

	for name, query := range kept {
		assert.Zero(t, w.count(t, query), name)
	}
}
