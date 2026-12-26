package clientcli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/meetings"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/meetingstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/memorystore"
)

// sayingModel writes a suggestion's text, then ends it with err.
type sayingModel struct {
	text string
	err  error
}

func (sayingModel) CompleteWithOptionalSchema(context.Context, string, []byte) ([]byte, error) {
	return nil, &modelgateway.CompletionError{Message: "no model"}
}

func (sayingModel) MaxOutput(context.Context, string) (int64, bool) { return 0, false }

func (sayingModel) EffortFor(_ context.Context, _, effort string) string { return effort }

func (m sayingModel) CompleteStream(ctx context.Context, _ string, _ []byte, onText func(string)) (string, error) {
	modelgateway.Given(ctx)

	if m.text != "" {
		onText(m.text)
	}

	return m.text, m.err
}

type sayingUsage struct{}

func (sayingUsage) MeetingsKey(context.Context) (string, error)                   { return "gwk_x", nil }
func (sayingUsage) RecordAudioCall(context.Context, modelgateway.AudioCall) error { return nil }

// askingModel keeps the last request it answers.
type askingModel struct {
	sayingModel

	last *string
}

func (m askingModel) CompleteStream(ctx context.Context, key string, body []byte, onText func(string)) (string, error) {
	*m.last = string(body)

	return m.sayingModel.CompleteStream(ctx, key, body, onText)
}

// Scenario: the owner presses the other buttons from the terminal, and asks a question with a picture of the screen.
// Each reaches the model as itself, and the list says what was asked and that a picture was sent. A question with a
// button, a button there is none of, a picture with a button that takes none and a file that is not there are refused.
func TestTheOwnerAsksAQuestionFromTheTerminal(t *testing.T) {
	t.Parallel()

	var (
		srv  *clientapi.Server
		last string
	)

	w := newWorldWith(t, nil, func(s *clientapi.Server) { srv = s })
	work, err := meetings.New(meetings.Config{
		Dir: filepath.Join(t.TempDir(), "meetings"), Store: w.svc.Meetings(), Usage: sayingUsage{},
		Models: askingModel{sayingModel: sayingModel{text: "Fine."}, last: &last},
	})
	require.NoError(t, err)
	srv.WithMeetings(work)

	m, err := work.StartLive(t.Context(), meetings.LiveStart{Kind: meetingstore.Online})
	require.NoError(t, err)

	_, secret, err := w.svc.AddToken(t.Context(), "web", bearertoken.Owner)
	require.NoError(t, err)
	w.loginWith(t, secret)

	screen := filepath.Join(t.TempDir(), "screen.gif")
	require.NoError(t, os.WriteFile(screen, []byte("GIF89a\x01\x00\x01\x00"), 0o600))

	for _, c := range []struct {
		flags []string
		asks  string
	}{
		{[]string{"--action", "assist", "--picture", screen}, "data:image/gif;base64,"},
		{[]string{"--action", "follow-up"}, "Suggest 2-3 follow-up questions"},
		{[]string{"--action", "recap"}, "Produce a concise recap"},
		{[]string{"--action", "tell-me-more"}, "Expand on your most recent response"},
		{[]string{"--question", "Who is it?", "--picture", screen}, "USER QUESTION: Who is it?"},
	} {
		out, err := w.cmd(t, append([]string{"meetings", "say", m.ID}, c.flags...)...)
		require.NoError(t, err, "%v", c.flags)
		assert.Equal(t, "Fine.\n", out)
		assert.Contains(t, last, c.asks)
	}

	out, err := w.cmd(t, "meetings", "answers", m.ID)
	require.NoError(t, err)

	for _, line := range []string{
		"  Assist  (with a picture of the tab)\n", "  Follow-up\n", "  Recap\n", "  Tell me more\n",
		"  Who is it?  (with a picture of the tab)\n",
	} {
		assert.Contains(t, out, line)
	}

	for _, flags := range [][]string{
		{"--action", "recap", "--question", "Why?"}, {"--action", "sources"}, {"--question", " "},
		{"--action", "recap", "--picture", screen}, {"--action", "assist", "--picture", screen + ".none"},
	} {
		_, err := w.cmd(t, append([]string{"meetings", "say", m.ID}, flags...)...)
		require.Error(t, err, "%v", flags)
	}
}

// heldModel answers once it is let go, unless its call ends first.
type heldModel struct {
	sayingModel

	letGo chan struct{}
}

func (m heldModel) CompleteStream(ctx context.Context, key string, body []byte, onText func(string)) (string, error) {
	select {
	case <-m.letGo:
	case <-ctx.Done():
		return "", ctx.Err()
	}

	return m.sayingModel.CompleteStream(ctx, key, body, onText)
}

// The model held in a test is let go with its call, so that a test which fails first leaves nothing waiting.
func TestTheHeldModelEndsWithItsContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	left := make(chan error, 1)

	go func() {
		_, err := heldModel{letGo: make(chan struct{})}.CompleteStream(ctx, "", nil, nil)
		left <- err
	}()

	cancel()

	select {
	case err := <-left:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("the model is still held")
	}
}

// Scenario: a recap asked in another page is being written when the owner asks a question from the terminal. The
// question is not asked, and the command says so and fails at once: the recap is not printed as its answer.
func TestAQuestionBesideAnotherAnswerIsNotTakenForAsked(t *testing.T) {
	t.Parallel()

	var srv *clientapi.Server

	w := newWorldWith(t, nil, func(s *clientapi.Server) { srv = s })
	model := heldModel{sayingModel: sayingModel{text: "This is the recap."}, letGo: make(chan struct{})}
	work, err := meetings.New(meetings.Config{
		Dir: filepath.Join(t.TempDir(), "meetings"), Store: w.svc.Meetings(), Usage: sayingUsage{}, Models: model,
	})
	require.NoError(t, err)
	srv.WithMeetings(work)

	m, err := work.StartLive(t.Context(), meetings.LiveStart{Kind: meetingstore.Online})
	require.NoError(t, err)

	_, secret, err := w.svc.AddToken(t.Context(), "web", bearertoken.Owner)
	require.NoError(t, err)
	w.loginWith(t, secret)

	_, started, err := work.Ask(t.Context(), m.ID, meetings.Ask{Action: meetingstore.Recap})
	require.NoError(t, err)
	require.True(t, started)

	for _, flags := range [][]string{{"--question", "Who owns the launch?"}, {"--action", "assist"}, {"--json"}} {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)

		var out bytes.Buffer

		err = Command(ctx, w.home, append([]string{"meetings", "say", m.ID}, flags...), strings.NewReader(""), &out)

		cancel()
		require.ErrorContains(t, err, "nothing was asked", "%v", flags)
		assert.Empty(t, out.String())
	}

	close(model.letGo)
	require.Eventually(t, func() bool {
		all, err := work.Answers(t.Context(), m.ID)

		return err == nil && len(all) == 1 && all[0].State == meetingstore.AnswerDone
	}, 10*time.Second, 10*time.Millisecond)
}

// Scenario: the owner asks what to say from the terminal. A whole suggestion is printed and the command succeeds; one
// that failed or was cut short is printed with why, and the command fails, so a script does not take it for one to say.
func TestTheOwnerAsksWhatToSayFromTheTerminal(t *testing.T) {
	t.Parallel()

	broken := &modelgateway.CompletionError{Message: "the model's answer ended early"}

	const why = "AI error: the model's answer ended early. Try again.\n"

	for _, tc := range []struct {
		name    string
		model   sayingModel
		printed string
		fails   string
	}{
		{"whole", sayingModel{text: "We ship Friday."}, "We ship Friday.\n", ""},
		{"failed", sayingModel{err: broken}, "Failed: " + why, "failed"},
		{"cut short", sayingModel{text: "We ship", err: broken}, "We ship\nCut short: " + why, "cut short"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var srv *clientapi.Server

			w := newWorldWith(t, nil, func(s *clientapi.Server) { srv = s })
			work, err := meetings.New(meetings.Config{
				Dir: filepath.Join(t.TempDir(), "meetings"), Store: w.svc.Meetings(), Models: tc.model, Usage: sayingUsage{},
			})
			require.NoError(t, err)
			srv.WithMeetings(work)

			m, err := work.StartLive(t.Context(), meetings.LiveStart{Kind: meetingstore.Online})
			require.NoError(t, err)

			_, secret, err := w.svc.AddToken(t.Context(), "web", bearertoken.Owner)
			require.NoError(t, err)
			w.loginWith(t, secret)

			out, err := w.cmd(t, "meetings", "say", m.ID)
			if tc.fails == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.fails)
			}

			assert.Equal(t, tc.printed, out)
		})
	}
}

// Scenario (issue #3006): the owner reads which model writes the suggestions, picks another and goes back to the
// default; the notes' model stays.
func TestTheOwnerPicksTheSuggestionsModelFromTheTerminal(t *testing.T) {
	t.Parallel()

	var srv *clientapi.Server

	w := newWorldWith(t, nil, func(s *clientapi.Server) { srv = s })
	work, err := meetings.New(meetings.Config{
		Dir: filepath.Join(t.TempDir(), "meetings"), Store: w.svc.Meetings(), Usage: sayingUsage{}, Models: sayingModel{},
	})
	require.NoError(t, err)
	srv.WithMeetings(work)

	_, secret, err := w.svc.AddToken(t.Context(), "web", bearertoken.Owner)
	require.NoError(t, err)
	w.loginWith(t, secret)

	byDefault := "Suggestions model: " + meetings.DefaultAnswerModel + " (default)\n"

	for _, c := range []struct {
		flags []string
		want  string
	}{
		{nil, "Notes model: none picked\n" + byDefault},
		{[]string{"--notes-model", "notes"}, "Notes model: notes\n" + byDefault},
		{[]string{"--answer-model", "codex/gpt"}, "Notes model: notes\nSuggestions model: codex/gpt\n"},
		{[]string{"--answer-model", ""}, "Notes model: notes\n" + byDefault},
	} {
		out, err := w.cmd(t, append([]string{"meetings", "settings"}, c.flags...)...)
		require.NoError(t, err)
		assert.Contains(t, out, c.want)
	}
}

// Scenario (issue #3006): the owner lists what a meeting's suggestions may read, leaves some out by flag and puts it
// back in with none. A name that is not there is refused and changes nothing.
func TestTheOwnerLeavesSourcesOutFromTheTerminal(t *testing.T) {
	t.Parallel()

	var srv *clientapi.Server

	w := newWorldWith(t, nil, func(s *clientapi.Server) { srv = s })
	ctx := t.Context()
	work, err := meetings.New(meetings.Config{
		Dir: filepath.Join(t.TempDir(), "meetings"), Store: w.svc.Meetings(), Usage: sayingUsage{}, Models: sayingModel{},
		NotesOf: orchestration.DefaultBotID,
	})
	require.NoError(t, err)
	srv.WithMeetings(work)

	_, err = w.svc.Memories().WriteNote(ctx, memorystore.BotDir(orchestration.DefaultBotID), "/memories/falcon.md", "Hi.")
	require.NoError(t, err)

	past, err := work.StartLive(ctx, meetings.LiveStart{Kind: meetingstore.Online, Title: "Kickoff"})
	require.NoError(t, err)
	_, err = w.svc.Meetings().EndLive(ctx, past.ID, meetingstore.Ended{})
	require.NoError(t, err)
	m, err := work.StartLive(ctx, meetings.LiveStart{Kind: meetingstore.Online, Title: "Now"})
	require.NoError(t, err)

	_, secret, err := w.svc.AddToken(ctx, "web", bearertoken.Owner)
	require.NoError(t, err)
	w.loginWith(t, secret)

	out, err := w.cmd(t, "meetings", "sources")
	require.NoError(t, err)
	assert.Contains(t, out, "  falcon.md\n")
	assert.Contains(t, out, past.ID)
	assert.NotContains(t, out, m.ID, "not the meeting being held")

	for _, c := range []struct {
		flags []string
		want  meetingstore.LeftOut
		says  string
	}{
		{[]string{"--memory"}, meetingstore.LeftOut{Memory: true}, "what Hypomnema remembers about you"},
		{[]string{"--all-notes", "--all-meetings"}, meetingstore.LeftOut{AllNotes: true, AllMeetings: true},
			"every note, every past meeting"},
		{[]string{"--notes", "falcon.md", "--meetings", past.ID},
			meetingstore.LeftOut{Notes: []string{"falcon.md"}, Meetings: []string{past.ID}}, "falcon.md, " + past.ID},
		{nil, meetingstore.LeftOut{}, "reads your memory, notes and past meetings"},
	} {
		out, err = w.cmd(t, append([]string{"meetings", "leave-out", m.ID}, c.flags...)...)
		require.NoError(t, err, "%v", c.flags)
		assert.Contains(t, out, c.says)

		kept, err := w.svc.Meetings().Get(ctx, m.ID)
		require.NoError(t, err)
		assert.Equal(t, c.want, kept.LeftOut)

		shown, err := w.cmd(t, "meetings", "show", m.ID)
		require.NoError(t, err)
		assert.Equal(t, c.flags != nil, strings.Contains(shown, "do not read: "+c.says), shown)
	}

	for flag, name := range map[string]string{"--notes": "typo.md", "--meetings": "mtg_typo"} {
		_, err = w.cmd(t, "meetings", "leave-out", m.ID, flag, name)
		require.ErrorContains(t, err, name)
	}

	kept, err := w.svc.Meetings().Get(ctx, m.ID)
	require.NoError(t, err)
	assert.Equal(t, meetingstore.LeftOut{}, kept.LeftOut)
}
