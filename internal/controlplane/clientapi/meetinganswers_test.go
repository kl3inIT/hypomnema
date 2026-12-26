package clientapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/meetings"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/meetingstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/memorystore"
)

// saidModel writes the pieces of a suggestion a test sends it; a closed channel ends the answer whole, "cut" ends it
// short.
type saidModel struct {
	noModel

	pieces chan string
}

func (m saidModel) CompleteStream(ctx context.Context, _ string, _ []byte, onText func(string)) (string, error) {
	text := ""

	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case p := <-m.pieces:
			switch p {
			case "end":
				return text, nil
			case "cut":
				return "", &modelgateway.CompletionError{Message: "the model's answer ended early"}
			}

			text += p
			onText(p)
		}
	}
}

// answerFrame is one Server-Sent Event of the answers' stream.
type answerFrame struct {
	event string
	openapi.MeetingAnswer
}

// answersOf opens a page's stream of a meeting's answers; the channel is closed when the stream ends.
func (w *world) answersOf(ctx context.Context, t *testing.T, secret, id string) (<-chan answerFrame, int) {
	t.Helper()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.url+BasePath+"/meetings/"+id+"/answers/stream", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+secret)

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })

	frames := make(chan answerFrame, 64)

	go func() {
		defer close(frames)

		var f answerFrame

		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			switch line := sc.Text(); {
			case strings.HasPrefix(line, "event: "):
				f = answerFrame{event: strings.TrimPrefix(line, "event: ")}
			case strings.HasPrefix(line, "data: "):
				_ = json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &f.MeetingAnswer)
			case line == "" && f.event != "":
				frames <- f
				f = answerFrame{}
			}
		}
	}()

	return frames, resp.StatusCode
}

// readUntil reads frames until one is as wanted.
func readUntil(t *testing.T, frames <-chan answerFrame, want func(answerFrame) bool) answerFrame {
	t.Helper()

	deadline := time.After(5 * time.Second)

	for {
		select {
		case f, ok := <-frames:
			require.True(t, ok, "the stream ended")

			if want(f) {
				return f
			}
		case <-deadline:
			t.Fatal("the frame did not come")
		}
	}
}

// Scenario (issue #3006): the owner starts a meeting with a prep note and changes it; only the owner does, and only the
// owner reads it and the answers. They press on one page while another is open: both are told the answer as it is written, a
// second press gives the same answer, and a page loaded again reads it from its beginning. An answer cut short is told
// apart from a whole one. Deleting the meeting ends the streams.
func TestTheOwnerIsToldASuggestionAsItIsWritten(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	model := saidModel{pieces: make(chan string)}

	work, err := meetings.New(meetings.Config{
		Dir: filepath.Join(t.TempDir(), "meetings"), Store: w.svc.Meetings(), Models: model, Usage: noUsage{},
	})
	require.NoError(t, err)
	w.srv.WithMeetings(work)

	_, secret, err := w.svc.AddToken(ctx, "web", bearertoken.Owner)
	require.NoError(t, err)
	_, piSecret, err := w.svc.AddToken(ctx, "pi", bearertoken.Coordinator)
	require.NoError(t, err)

	owner, pi := w.client(secret), w.client(piSecret)

	started, err := owner.StartLiveMeetingWithResponse(ctx, openapi.NewLiveMeeting{
		Kind: openapi.Online, PrepNote: ptr("Be polite."),
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, started.StatusCode(), string(started.Body))

	id := started.JSON201.Id

	got, err := owner.GetMeetingWithResponse(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, "Be polite.", *got.JSON200.PrepNote)

	note, err := owner.SetMeetingPrepNoteWithResponse(ctx, id, openapi.MeetingPrepNote{PrepNote: " Ask the price.\n"})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, note.StatusCode(), string(note.Body))
	assert.Equal(t, "Ask the price.", note.JSON200.PrepNote)

	seen, err := pi.GetMeetingWithResponse(ctx, id)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, seen.StatusCode(), string(seen.Body))
	assert.Nil(t, seen.JSON200.PrepNote, "only the owner reads the prep note")

	// The name goes on one line without a tag; another setting changed leaves it.
	_, err = owner.SetMeetingSettingsWithResponse(ctx, openapi.MeetingSettingsUpdate{UserName: new(" <b>Dan\n")})
	require.NoError(t, err)
	unpicked, err := owner.GetMeetingSettingsWithResponse(ctx)
	require.NoError(t, err)
	assert.Empty(t, unpicked.JSON200.AnswerModel)
	_, err = owner.SetMeetingSettingsWithResponse(ctx, openapi.MeetingSettingsUpdate{AnswerModel: new(" codex/gpt ")})
	require.NoError(t, err)
	settings, err := owner.SetMeetingSettingsWithResponse(ctx, openapi.MeetingSettingsUpdate{NotesModel: new("m")})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, settings.StatusCode(), string(settings.Body))
	assert.Equal(t, openapi.MeetingSettings{
		NotesModel: "m", AnswerModel: "codex/gpt", DefaultAnswerModel: meetings.DefaultAnswerModel, UserName: "bDan",
	}, *settings.JSON200)

	ask := openapi.MeetingAsk{Action: openapi.MeetingAnswerActionWhatShouldISay}

	refused, err := pi.AskMeetingWithResponse(ctx, id, ask)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, refused.StatusCode())

	refusedList, err := pi.ListMeetingAnswersWithResponse(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, refusedList.StatusCode())

	_, status := w.answersOf(ctx, t, piSecret, id)
	assert.Equal(t, http.StatusForbidden, status)
	_, status = w.answersOf(ctx, t, secret, "mtg_none")
	assert.Equal(t, http.StatusNotFound, status)

	pageCtx, closePage := context.WithCancel(ctx)
	page, _ := w.answersOf(pageCtx, t, secret, id)
	other, _ := w.answersOf(ctx, t, secret, id)
	ready := func(f answerFrame) bool { return f.event == "ready" }
	readUntil(t, page, ready)
	readUntil(t, other, ready)

	asked, err := owner.AskMeetingWithResponse(ctx, id, ask)
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, asked.StatusCode(), string(asked.Body))
	assert.Equal(t, openapi.MeetingAnswerStateWriting, asked.JSON201.State)

	model.pieces <- "\"What does"

	partly := func(f answerFrame) bool { return f.Text == "\"What does" }
	for _, p := range []<-chan answerFrame{page, other} {
		f := readUntil(t, p, partly)
		assert.Equal(t, asked.JSON201.Id, f.Id)
		assert.Equal(t, openapi.MeetingAnswerStateWriting, f.State)
	}

	again, err := owner.AskMeetingWithResponse(ctx, id, ask)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, again.StatusCode())
	assert.Equal(t, asked.JSON201.Id, again.JSON200.Id)

	// The page is loaded again.
	closePage()

	page, _ = w.answersOf(ctx, t, secret, id)
	readUntil(t, page, partly)

	model.pieces <- " it cost?\""
	model.pieces <- "end"

	done := func(f answerFrame) bool { return f.State == openapi.MeetingAnswerStateDone }
	assert.Equal(t, "\"What does it cost?\"", readUntil(t, page, done).Text)
	assert.Equal(t, "\"What does it cost?\"", readUntil(t, other, done).Text)

	_, err = owner.AskMeetingWithResponse(ctx, id, ask)
	require.NoError(t, err)
	model.pieces <- "\"And"
	model.pieces <- "cut"

	short := readUntil(t, other, func(f answerFrame) bool { return f.State == openapi.MeetingAnswerStateCutShort })
	assert.Equal(t, "\"And", short.Text)
	assert.Contains(t, *short.Failure, "ended early")

	list, err := owner.ListMeetingAnswersWithResponse(ctx, id)
	require.NoError(t, err)
	require.Len(t, list.JSON200.Data, 2)
	assert.Equal(t, openapi.MeetingAnswerStateDone, list.JSON200.Data[0].State)

	deleted, err := owner.DeleteMeetingWithResponse(ctx, id)
	require.NoError(t, err)
	require.Equal(t, http.StatusNoContent, deleted.StatusCode())

	select {
	case _, open := <-other:
		for open {
			_, open = <-other
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the stream of a deleted meeting stays open")
	}
}

// savedMeanwhile is the meetings where another page saves its prep note right after each one saved.
type savedMeanwhile struct {
	Meetings

	store *meetingstore.Store
}

func (m savedMeanwhile) Get(ctx context.Context, id string) (meetings.Detail, error) {
	if _, err := m.store.SetPrepNote(ctx, id, "Another page's."); err != nil {
		return meetings.Detail{}, err
	}

	return m.Meetings.Get(ctx, id)
}

// Scenario: two pages save a prep note at the same time: each is answered with what it saved, not the other's.
func TestSavingAPrepNoteAnswersWhatWasSaved(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	work, err := meetings.New(meetings.Config{
		Dir: filepath.Join(t.TempDir(), "meetings"), Store: w.svc.Meetings(), Models: noModel{}, Usage: noUsage{},
	})
	require.NoError(t, err)
	w.srv.WithMeetings(savedMeanwhile{Meetings: work, store: w.svc.Meetings()})

	owner, _ := w.token("web", bearertoken.Owner)
	started, err := owner.StartLiveMeetingWithResponse(ctx, openapi.NewLiveMeeting{Kind: openapi.Online})
	require.NoError(t, err)

	note, err := owner.SetMeetingPrepNoteWithResponse(ctx, started.JSON201.Id,
		openapi.MeetingPrepNote{PrepNote: " Mine. "})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, note.StatusCode(), string(note.Body))
	assert.Equal(t, "Mine.", note.JSON200.PrepNote)
}

// refusingModel reads no picture: it refuses a request that has one, once let, and answers the others.
type refusingModel struct {
	noModel

	refuse chan struct{}
}

func (m refusingModel) CompleteStream(ctx context.Context, _ string, body []byte, onText func(string)) (string, error) {
	modelgateway.Given(ctx)

	if bytes.Contains(body, []byte("image_url")) {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-m.refuse:
			return "", &modelgateway.CompletionError{Status: http.StatusBadRequest, Message: "no pictures"}
		}
	}

	onText("Fine.")

	return "Fine.", nil
}

// Scenario (issue #3006): the owner asks a question with a picture of the shared tab as large as a page may send, more
// than any other request of a page. Its words come back with it, and that a picture was sent. Its model reads none, so
// the answer comes without it, and the stream says so. A picture over the bound, one that is not an image and a
// question over its length are refused without a word of what was sent.
func TestTheOwnerAsksWithAPicture(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	model := refusingModel{refuse: make(chan struct{})}

	work, err := meetings.New(meetings.Config{
		Dir: filepath.Join(t.TempDir(), "meetings"), Store: w.svc.Meetings(), Models: model, Usage: noUsage{},
	})
	require.NoError(t, err)
	w.srv.WithMeetings(work)

	_, secret, err := w.svc.AddToken(ctx, "web", bearertoken.Owner)
	require.NoError(t, err)

	owner := w.client(secret)
	started, err := owner.StartLiveMeetingWithResponse(ctx, openapi.NewLiveMeeting{Kind: openapi.Online})
	require.NoError(t, err)

	id := started.JSON201.Id
	picture := func(size int) *[]byte { return new(append([]byte("\xff\xd8\xff"), make([]byte, size-3)...)) }
	long := strings.Repeat("SECRET", 2000)

	for name, ask := range map[string]openapi.MeetingAsk{
		"over the bound": {Action: openapi.MeetingAnswerActionAssist, Picture: picture(meetings.MaxPicture + 3)},
		"not an image":   {Action: openapi.MeetingAnswerActionAssist, Picture: new([]byte("SECRET"))},
		"too long":       {Action: openapi.MeetingAnswerActionQuestion, Question: &long},
	} {
		refused, err := owner.AskMeetingWithResponse(ctx, id, ask)
		require.NoError(t, err, name)
		assert.Equal(t, http.StatusBadRequest, refused.StatusCode(), name)
		assert.NotContains(t, string(refused.Body), "SECRET", name)
		assert.Less(t, len(refused.Body), 1000, name)
	}

	// Only the owner may send that much: anybody else's is read no further than another request's.
	big := openapi.MeetingAsk{Action: openapi.MeetingAnswerActionAssist, Picture: picture(maxBodyBytes / 4 * 3)}

	_, coordinator, err := w.svc.AddToken(ctx, "pi", bearertoken.Coordinator)
	require.NoError(t, err)

	for _, other := range []string{"nobody", coordinator} {
		refused, err := w.client(other).AskMeetingWithResponse(ctx, id, big)
		require.NoError(t, err)
		assert.Equal(t, http.StatusRequestEntityTooLarge, refused.StatusCode())

		refused, err = w.client(other).AskMeetingWithResponse(ctx, id, openapi.MeetingAsk{Action: big.Action})
		require.NoError(t, err)
		assert.Contains(t, []int{http.StatusUnauthorized, http.StatusForbidden}, refused.StatusCode())
	}

	page, _ := w.answersOf(ctx, t, secret, id)
	readUntil(t, page, func(f answerFrame) bool { return f.event == "ready" })

	asked, err := owner.AskMeetingWithResponse(ctx, id, openapi.MeetingAsk{
		Action: openapi.MeetingAnswerActionQuestion, Question: ptr(" Who is it? "), Picture: picture(meetings.MaxPicture),
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, asked.StatusCode(), string(asked.Body))
	assert.Equal(t, "Who is it?", *asked.JSON201.Question)
	assert.Equal(t, 1, asked.JSON201.N)

	readUntil(t, page, func(f answerFrame) bool { return f.N == 1 && f.Picture })
	close(model.refuse)

	done := readUntil(t, page, func(f answerFrame) bool { return f.State == openapi.MeetingAnswerStateDone })
	assert.Equal(t, "Fine.", done.Text)
	assert.False(t, done.Picture, "the thread does not say there was one")
}

// Scenario (issue #3006): the owner lists the main Bot's notes and the past meetings, starts a meeting with some left
// out and changes that while it runs. Only the owner does or reads it.
func TestTheOwnerLeavesSourcesOutOfAMeeting(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	work, err := meetings.New(meetings.Config{
		Dir: filepath.Join(t.TempDir(), "meetings"), Store: w.svc.Meetings(), Usage: noUsage{},
		NotesOf: orchestration.DefaultBotID,
	})
	require.NoError(t, err)
	w.srv.WithMeetings(work)

	_, err = w.svc.Memories().WriteNote(ctx, memorystore.BotDir(orchestration.DefaultBotID), "/memories/falcon.md", "Hi.")
	require.NoError(t, err)

	_, secret, err := w.svc.AddToken(ctx, "web", bearertoken.Owner)
	require.NoError(t, err)
	_, piSecret, err := w.svc.AddToken(ctx, "pi", bearertoken.Coordinator)
	require.NoError(t, err)

	owner, pi := w.client(secret), w.client(piSecret)

	past, err := work.StartLive(ctx, meetings.LiveStart{Kind: meetingstore.Online, Title: "Kickoff"})
	require.NoError(t, err)
	_, err = w.svc.Meetings().EndLive(ctx, past.ID, meetingstore.Ended{})
	require.NoError(t, err)

	left := openapi.MeetingLeftOut{Notes: []string{"falcon.md"}, Meetings: []string{past.ID}}
	started, err := owner.StartLiveMeetingWithResponse(ctx, openapi.NewLiveMeeting{Kind: openapi.Online, LeftOut: &left})
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, started.StatusCode(), string(started.Body))

	id := started.JSON201.Id

	sources, err := owner.ListMeetingSourcesWithResponse(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, sources.StatusCode(), string(sources.Body))
	require.Len(t, sources.JSON200.Notes, 1)
	assert.Equal(t, "falcon.md", sources.JSON200.Notes[0].Path)
	require.Len(t, sources.JSON200.Meetings, 1, "not the meeting being held")
	assert.Equal(t, past.ID, sources.JSON200.Meetings[0].Id)
	assert.Equal(t, "Kickoff", sources.JSON200.Meetings[0].Title)

	got, err := owner.GetMeetingWithResponse(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, left, *got.JSON200.LeftOut)

	all := openapi.MeetingLeftOut{Memory: true, AllNotes: true, AllMeetings: true, Notes: []string{}, Meetings: []string{}}
	set, err := owner.SetMeetingLeftOutWithResponse(ctx, id, openapi.MeetingLeftOutChange{LeftOut: all, Was: &left})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, set.StatusCode(), string(set.Body))
	assert.Equal(t, all, *set.JSON200)

	// Another page changes the choice it read before: refused, and what is kept stays.
	stale, err := owner.SetMeetingLeftOutWithResponse(ctx, id, openapi.MeetingLeftOutChange{
		LeftOut: openapi.MeetingLeftOut{Notes: []string{}, Meetings: []string{past.ID}}, Was: &left,
	})
	require.NoError(t, err)
	assert.Equal(t, http.StatusConflict, stale.StatusCode())

	got, err = owner.GetMeetingWithResponse(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, all, *got.JSON200.LeftOut)

	for _, was := range []*openapi.MeetingLeftOut{nil, &all} {
		change := openapi.MeetingLeftOutChange{LeftOut: all, Was: was}
		gone, err := owner.SetMeetingLeftOutWithResponse(ctx, "mtg_gone", change)
		require.NoError(t, err)
		assert.Equal(t, http.StatusNotFound, gone.StatusCode())
	}

	seen, err := pi.GetMeetingWithResponse(ctx, id)
	require.NoError(t, err)
	assert.Nil(t, seen.JSON200.LeftOut, "only the owner reads what is left out")

	refusedList, err := pi.ListMeetingSourcesWithResponse(ctx)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, refusedList.StatusCode())

	refused, err := pi.SetMeetingLeftOutWithResponse(ctx, id, openapi.MeetingLeftOutChange{LeftOut: all})
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, refused.StatusCode())
}
