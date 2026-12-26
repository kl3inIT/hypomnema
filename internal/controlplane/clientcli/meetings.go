package clientcli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

// Meetings from the terminal (issue #721): everything the Meetings page does, as every page's operation is a
// command (docs/conventions.md, API). A recording is uploaded and heard in the background; `meetings show` prints
// where it stands, its notes, its decisions and actions, and with --transcript its lines.

func meetingsList(ctx context.Context, e *env, fs *flag.FlagSet) error {
	params := &openapi.ListMeetingsParams{Q: optional(fs, "q")}
	if n := number(fs, "limit"); n > 0 {
		params.Limit = &n
	}

	resp, err := e.api.ListMeetingsWithResponse(ctx, params)
	if err != nil {
		return fmt.Errorf("listing meetings: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("listing meetings", resp.StatusCode(), resp.JSONDefault)
	}

	list := resp.JSON200.Data

	return e.print(fs, list, func() {
		if len(list) == 0 {
			e.printf("No meetings.\n")

			return
		}

		for _, m := range list {
			e.printf("%s  %s  %s  %s  %s\n", m.Id, m.CreatedAt.Local().Format("2006-01-02 15:04"),
				minutes(m.DurationMs), meetingState(m), m.Title)
		}
	})
}

// meetingState is where a meeting stands, in the steps the page shows.
func meetingState(m openapi.Meeting) string {
	switch {
	case m.State == openapi.MeetingStateTranscribing:
		return "transcribing"
	case m.State == openapi.MeetingStateFailed:
		return "failed"
	case m.Notes.State == openapi.MeetingNotesStateWriting:
		return "writing notes"
	case m.Notes.State == openapi.MeetingNotesStateFailed:
		return "notes failed"
	case m.OpenActions > 0:
		return fmt.Sprintf("ready, %d open of %d actions", m.OpenActions, m.Actions)
	default:
		return "ready"
	}
}

func minutes(ms int64) string {
	return strconv.FormatInt((ms+30_000)/60_000, 10) + " min"
}

// at is a time in the recording as m:ss, or h:mm:ss past an hour.
func at(ms int64) string { return clock(float32(ms) / 1000) }

func meetingsShow(ctx context.Context, e *env, fs *flag.FlagSet) error {
	id := fs.Arg(0)

	resp, err := e.api.GetMeetingWithResponse(ctx, id)
	if err != nil {
		return fmt.Errorf("reading meeting %s: %w", id, err)
	}

	if resp.JSON200 == nil {
		return apiError("reading meeting "+id, resp.StatusCode(), resp.JSONDefault)
	}

	d := resp.JSON200

	return e.print(fs, d, func() { printMeeting(e, d, boolean(fs, "transcript")) })
}

func printMeeting(e *env, d *openapi.MeetingDetail, lines bool) {
	m := d.Meeting

	e.printf("%s\n%s · %s · %s\n", m.Title, m.CreatedAt.Local().Format("2006-01-02 15:04"), minutes(m.DurationMs),
		meetingState(m))

	if f := val(m.Failure); f != "" {
		e.printf("Failed: %s\n", f)
	}

	if f := val(m.Notes.Failure); f != "" && m.Notes.State == openapi.MeetingNotesStateFailed {
		e.printf("Notes failed: %s\n", f)
	}

	if note := val(d.PrepNote); note != "" {
		e.printf("\nPrep note:\n%s\n", note)
	}

	if out := leftOutText(val(d.LeftOut)); out != "" {
		e.printf("\nIts suggestions do not read: %s\n", out)
	}

	if len(m.Speakers) > 0 {
		e.printf("\nSpeakers:\n")

		for _, s := range m.Speakers {
			e.printf("  %-6s %s, %d%%\n", s.Label, s.Name, int(s.Share*100+0.5))
		}
	}

	if m.Notes.Summary != "" {
		e.printf("\n%s\n", m.Notes.Summary)
	}

	for _, sec := range m.Notes.Sections {
		if len(sec.Points) == 0 {
			continue
		}

		e.printf("\n%s:\n", sec.Title)

		for _, p := range sec.Points {
			e.printf("  - %s\n", p)
		}
	}

	for _, kind := range []openapi.MeetingItemKind{openapi.Decision, openapi.Action} {
		header := false

		for _, it := range d.Items {
			if it.Kind != kind {
				continue
			}

			if !header {
				header = true

				e.printf("\n%ss:\n", strings.ToUpper(string(kind[:1]))+string(kind[1:]))
			}

			e.printf("  %s\n", meetingItemLine(it))
		}
	}

	if !lines {
		return
	}

	names := map[string]string{}
	for _, s := range m.Speakers {
		names[s.Label] = s.Name
	}

	e.printf("\nTranscript:\n")

	for _, l := range d.Lines {
		e.printf("[%d %s] %s: %s\n", l.N, at(l.StartMs), names[l.Speaker], l.Text)
	}
}

func meetingItemLine(it openapi.MeetingItem) string {
	line := it.Text

	if it.Kind == openapi.Action {
		box := "[ ]"
		if it.Done {
			box = "[x]"
		}

		line = box + " " + it.Id + " " + line

		if who := val(it.Owner); who != "" {
			line += " · " + who
		}

		if due := val(it.Due); due != "" {
			line += " · due " + due
		}
	}

	if it.StartMs != nil {
		line += " · at " + at(*it.StartMs)
	}

	return line
}

func meetingsUpload(ctx context.Context, e *env, fs *flag.FlagSet) error {
	path := fs.Arg(0)

	f, err := os.Open(path) //nolint:gosec // the caller names the recording it wants uploaded
	if err != nil {
		return fmt.Errorf("opening %s: %w", path, err)
	}
	defer f.Close() //nolint:errcheck // read only

	params := &openapi.UploadMeetingParams{
		FileName: filepath.Base(path), Language: optional(fs, "language"), Title: optional(fs, "title"),
		People: commaList(str(fs, "people")),
	}

	if kind := mime.TypeByExtension(strings.ToLower(filepath.Ext(path))); kind != "" {
		params.MediaType = &kind
	}

	resp, err := e.api.UploadMeetingWithBodyWithResponse(ctx, params, "application/octet-stream", f)
	if err != nil {
		return fmt.Errorf("uploading %s: %w", path, err)
	}

	if resp.JSON201 == nil {
		return apiError("uploading "+path, resp.StatusCode(), resp.JSONDefault)
	}

	m := resp.JSON201

	return e.print(fs, m, func() {
		e.printf("%s %s: transcribing; `hypomnema meetings show %s` says how it goes.\n", m.Id, m.Title, m.Id)
	})
}

func commaList(s string) *[]string {
	var out []string

	for v := range strings.SplitSeq(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}

	if len(out) == 0 {
		return nil
	}

	return &out
}

func meetingsRemove(ctx context.Context, e *env, fs *flag.FlagSet) error {
	id := fs.Arg(0)

	resp, err := e.api.DeleteMeetingWithResponse(ctx, id)
	if err != nil {
		return fmt.Errorf("deleting meeting %s: %w", id, err)
	}

	if resp.StatusCode() != http.StatusNoContent {
		return apiError("deleting meeting "+id, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, map[string]string{"deleted": id}, func() { e.printf("Deleted %s and its recording.\n", id) })
}

func meetingsNotes(ctx context.Context, e *env, fs *flag.FlagSet) error {
	id := fs.Arg(0)

	resp, err := e.api.WriteMeetingNotesWithResponse(ctx, id)
	if err != nil {
		return fmt.Errorf("writing the notes of %s: %w", id, err)
	}

	if resp.JSON202 == nil {
		return apiError("writing the notes of "+id, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON202, func() { e.printf("Writing the notes of %s again.\n", id) })
}

func meetingsSpeaker(ctx context.Context, e *env, fs *flag.FlagSet) error {
	id, label := fs.Arg(0), fs.Arg(1)

	resp, err := e.api.NameMeetingSpeakerWithResponse(ctx, id, label, &openapi.NameMeetingSpeakerParams{},
		openapi.SpeakerName{Name: fs.Arg(2)})
	if err != nil {
		return fmt.Errorf("naming a voice of %s: %w", id, err)
	}

	if resp.JSON200 == nil {
		return apiError("naming a voice of "+id, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200.Meeting.Speakers, func() { printSpeakers(e, resp.JSON200.Meeting.Speakers) })
}

func meetingsLine(ctx context.Context, e *env, fs *flag.FlagSet) error {
	id := fs.Arg(0)

	n, err := strconv.Atoi(fs.Arg(1))
	if err != nil || n < 1 {
		return fmt.Errorf("%w: the line is a number from 1", ErrUsage)
	}

	resp, err := e.api.SetMeetingLineSpeakerWithResponse(ctx, id, n, openapi.SpeakerName{Name: fs.Arg(2)})
	if err != nil {
		return fmt.Errorf("saying who spoke line %d of %s: %w", n, id, err)
	}

	if resp.JSON200 == nil {
		return apiError("saying who spoke a line of "+id, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200.Meeting.Speakers, func() { printSpeakers(e, resp.JSON200.Meeting.Speakers) })
}

func printSpeakers(e *env, speakers []openapi.MeetingSpeaker) {
	for _, s := range speakers {
		e.printf("%-6s %s, %d%%\n", s.Label, s.Name, int(s.Share*100+0.5))
	}
}

func meetingsDone(ctx context.Context, e *env, fs *flag.FlagSet) error {
	id, item := fs.Arg(0), fs.Arg(1)
	done := !boolean(fs, "undo")

	resp, err := e.api.UpdateMeetingItemWithResponse(ctx, id, item, openapi.MeetingItemUpdate{Done: done})
	if err != nil {
		return fmt.Errorf("marking action %s: %w", item, err)
	}

	if resp.JSON200 == nil {
		return apiError("marking action "+item, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() { e.printf("%s\n", meetingItemLine(*resp.JSON200)) })
}

func meetingsActions(ctx context.Context, e *env, fs *flag.FlagSet) error {
	params := &openapi.ListMeetingActionsParams{Who: optional(fs, "who")}
	if s := str(fs, "state"); s != "" {
		state := openapi.ListMeetingActionsParamsState(s)
		params.State = &state
	}

	resp, err := e.api.ListMeetingActionsWithResponse(ctx, params)
	if err != nil {
		return fmt.Errorf("listing actions: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("listing actions", resp.StatusCode(), resp.JSONDefault)
	}

	list := resp.JSON200

	return e.print(fs, list, func() {
		if len(list.Data) == 0 {
			e.printf("No actions.\n")

			return
		}

		for _, a := range list.Data {
			box := "[ ]"
			if a.Done {
				box = "[x]"
			}

			line := box + " " + a.Text
			if who := val(a.Who); who != "" {
				line += " · " + who
			}

			if due := val(a.Due); due != "" {
				line += " · due " + due
			}

			line += " · " + a.MeetingTitle
			if a.StartMs != nil {
				line += " at " + at(*a.StartMs)
			}

			e.printf("%s (%s %s)\n", line, a.MeetingId, a.Id)
		}
	})
}

func meetingsRecording(ctx context.Context, e *env, fs *flag.FlagSet) error {
	id := fs.Arg(0)

	info, err := e.api.GetMeetingWithResponse(ctx, id)
	if err != nil {
		return fmt.Errorf("reading meeting %s: %w", id, err)
	}

	if info.JSON200 == nil {
		return apiError("reading meeting "+id, info.StatusCode(), info.JSONDefault)
	}

	resp, err := e.api.GetMeetingRecording(ctx, id)
	if err != nil {
		return fmt.Errorf("downloading the recording of %s: %w", id, err)
	}
	defer resp.Body.Close() //nolint:errcheck // read only

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("downloading the recording of %s: HTTP %d", id, resp.StatusCode)
	}

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("downloading the recording of %s: %w", id, err)
	}

	name := filepath.Base(info.JSON200.Meeting.FileName)
	if out := str(fs, "out"); out != "" {
		name = out
	}

	if err := saveNew(name, data); err != nil {
		return err
	}

	return e.print(fs, map[string]any{"file": name, "size": len(data)}, func() {
		e.printf("saved the recording of %s as %s (%s)\n", id, name, size(int64(len(data))))
	})
}

func meetingsSettings(ctx context.Context, e *env, fs *flag.FlagSet) error {
	var out *openapi.MeetingSettings

	var change openapi.MeetingSettingsUpdate

	if isSet(fs, "notes-model") {
		change.NotesModel = new(str(fs, "notes-model"))
	}

	if isSet(fs, "answer-model") {
		change.AnswerModel = new(str(fs, "answer-model"))
	}

	if isSet(fs, "user-name") {
		change.UserName = new(str(fs, "user-name"))
	}

	if change != (openapi.MeetingSettingsUpdate{}) {
		resp, err := e.api.SetMeetingSettingsWithResponse(ctx, change)
		if err != nil {
			return fmt.Errorf("changing the meetings' settings: %w", err)
		}

		if resp.JSON200 == nil {
			return apiError("changing the meetings' settings", resp.StatusCode(), resp.JSONDefault)
		}

		out = resp.JSON200
	} else {
		resp, err := e.api.GetMeetingSettingsWithResponse(ctx)
		if err != nil {
			return fmt.Errorf("reading the meetings' settings: %w", err)
		}

		if resp.JSON200 == nil {
			return apiError("reading the meetings' settings", resp.StatusCode(), resp.JSONDefault)
		}

		out = resp.JSON200
	}

	return e.print(fs, out, func() {
		model := out.NotesModel
		if model == "" {
			model = "none picked"
		}

		answers := out.AnswerModel
		if answers == "" {
			answers = out.DefaultAnswerModel + " (default)"
		}

		name := out.UserName
		if name == "" {
			name = "not set"
		}

		e.printf("Notes model: %s\nSuggestions model: %s\nYour name: %s\n", model, answers, name)
	})
}

// The words to hear right (issue #747), as Settings → Dictionary has them.

func meetingsWords(ctx context.Context, e *env, fs *flag.FlagSet) error {
	add, remove := commaList(str(fs, "add")), commaList(str(fs, "remove"))

	read, err := e.api.ListMeetingWordsWithResponse(ctx)
	if err != nil {
		return fmt.Errorf("reading the words to hear right: %w", err)
	}

	if read.JSON200 == nil {
		return apiError("reading the words to hear right", read.StatusCode(), read.JSONDefault)
	}

	out := read.JSON200

	if add != nil || remove != nil {
		own := []string{}

		for _, w := range out.Data {
			if w.From == openapi.MeetingWordSourceOwner && !holds(remove, w.Word) {
				own = append(own, w.Word)
			}
		}

		if add != nil {
			for _, w := range *add {
				if !holds(&own, w) {
					own = append(own, w)
				}
			}
		}

		set, err := e.api.SetMeetingWordsWithResponse(ctx, openapi.MeetingWordsUpdate{Words: own})
		if err != nil {
			return fmt.Errorf("setting the words to hear right: %w", err)
		}

		if set.JSON200 == nil {
			return apiError("setting the words to hear right", set.StatusCode(), set.JSONDefault)
		}

		out = set.JSON200
	}

	return e.print(fs, out, func() {
		if len(out.Data) == 0 {
			e.printf("No words yet.\n")

			return
		}

		for _, w := range out.Data {
			sent := ""
			if !w.Sent {
				sent = " (not sent: past the first " + strconv.Itoa(out.MaxSent) + ")"
			}

			e.printf("%-12s %s%s\n", w.From, w.Word, sent)
		}
	})
}

// holds says whether a list holds a word, in any case.
func holds(list *[]string, word string) bool {
	if list == nil {
		return false
	}

	for _, w := range *list {
		if strings.EqualFold(strings.TrimSpace(w), strings.TrimSpace(word)) {
			return true
		}
	}

	return false
}

func meetingsFix(ctx context.Context, e *env, fs *flag.FlagSet) error {
	id := fs.Arg(0)

	body := openapi.MeetingWordFix{From: fs.Arg(1), To: fs.Arg(2)}
	if n := number(fs, "line"); n > 0 {
		body.Line = &n
	}

	resp, err := e.api.FixMeetingWordWithResponse(ctx, id, body)
	if err != nil {
		return fmt.Errorf("fixing a word of %s: %w", id, err)
	}

	if resp.JSON200 == nil {
		return apiError("fixing a word of "+id, resp.StatusCode(), resp.JSONDefault)
	}

	fixed := resp.JSON200

	return e.print(fs, fixed, func() {
		e.printf("Replaced %d times.\n", fixed.Replaced)

		if fixed.Learned {
			e.printf("%q is in your words to hear right.\n", fs.Arg(2))
		} else {
			e.printf("%q is not in your words to hear right: the list is full or the words too long.\n", fs.Arg(2))
		}

		e.printf("The notes are as they were; `hypomnema meetings notes %s` writes them again.\n", id)
	})
}

// The answers while a meeting is recorded (issue #3006), as the live page's panel has them.

func meetingsPrep(ctx context.Context, e *env, fs *flag.FlagSet) error {
	id := fs.Arg(0)

	resp, err := e.api.SetMeetingPrepNoteWithResponse(ctx, id, openapi.MeetingPrepNote{PrepNote: fs.Arg(1)})
	if err != nil {
		return fmt.Errorf("writing the prep note of %s: %w", id, err)
	}

	if resp.JSON200 == nil {
		return apiError("writing the prep note of "+id, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() {
		if resp.JSON200.PrepNote == "" {
			e.printf("%s has no prep note.\n", id)

			return
		}

		e.printf("The next suggestion of %s follows it.\n", id)
	})
}

func meetingsSources(ctx context.Context, e *env, fs *flag.FlagSet) error {
	sources, err := meetingSources(ctx, e)
	if err != nil {
		return err
	}

	return e.print(fs, sources, func() {
		e.printf("What Hypomnema remembers about you\n\nNotes:\n")

		for _, n := range sources.Notes {
			e.printf("  %s\n", n.Path)
		}

		e.printf("\nPast meetings:\n")

		for _, m := range sources.Meetings {
			e.printf("  %s  %s  %s\n", m.Id, m.CreatedAt.Local().Format("2006-01-02"), m.Title)
		}
	})
}

func meetingSources(ctx context.Context, e *env) (*openapi.MeetingSources, error) {
	resp, err := e.api.ListMeetingSourcesWithResponse(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the notes and past meetings: %w", err)
	}

	if resp.JSON200 == nil {
		return nil, apiError("listing the notes and past meetings", resp.StatusCode(), resp.JSONDefault)
	}

	return resp.JSON200, nil
}

// meetingsLeaveOut keeps exactly what its flags name as left out. A note or a meeting that is not there is refused, so
// that a name typed wrong is not taken for one left out.
func meetingsLeaveOut(ctx context.Context, e *env, fs *flag.FlagSet) error {
	id := fs.Arg(0)
	left := openapi.MeetingLeftOut{
		Memory: boolean(fs, "memory"), AllNotes: boolean(fs, "all-notes"), AllMeetings: boolean(fs, "all-meetings"),
		Notes:    append([]string{}, val(commaList(str(fs, "notes")))...),
		Meetings: append([]string{}, val(commaList(str(fs, "meetings")))...),
	}

	if len(left.Notes)+len(left.Meetings) > 0 {
		sources, err := meetingSources(ctx, e)
		if err != nil {
			return err
		}

		for _, path := range left.Notes {
			if !slices.ContainsFunc(sources.Notes, func(n openapi.MeetingSourceNote) bool { return n.Path == path }) {
				return fmt.Errorf("there is no note %s; `hypomnema meetings sources` lists them", path)
			}
		}

		for _, past := range left.Meetings {
			if !slices.ContainsFunc(sources.Meetings, func(m openapi.MeetingSourceMeeting) bool { return m.Id == past }) {
				return fmt.Errorf("there is no past meeting %s; `hypomnema meetings sources` lists them", past)
			}
		}
	}

	resp, err := e.api.SetMeetingLeftOutWithResponse(ctx, id, openapi.MeetingLeftOutChange{LeftOut: left})
	if err != nil {
		return fmt.Errorf("leaving sources out of %s: %w", id, err)
	}

	if resp.JSON200 == nil {
		return apiError("leaving sources out of "+id, resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() {
		if out := leftOutText(*resp.JSON200); out != "" {
			e.printf("The next suggestion of %s does not read: %s\n", id, out)
		} else {
			e.printf("The next suggestion of %s reads your memory, notes and past meetings.\n", id)
		}
	})
}

// leftOutText names what is left out; empty for nothing.
func leftOutText(l openapi.MeetingLeftOut) string {
	var out []string

	if l.Memory {
		out = append(out, "what Hypomnema remembers about you")
	}

	if l.AllNotes {
		out = append(out, "every note")
	} else {
		out = append(out, l.Notes...)
	}

	if l.AllMeetings {
		out = append(out, "every past meeting")
	} else {
		out = append(out, l.Meetings...)
	}

	return strings.Join(out, ", ")
}

func meetingsAnswers(ctx context.Context, e *env, fs *flag.FlagSet) error {
	list, err := answersOf(ctx, e, fs.Arg(0))
	if err != nil {
		return err
	}

	return e.print(fs, list, func() {
		if len(list) == 0 {
			e.printf("Nothing was asked in it.\n")
		}

		for _, a := range list {
			e.printf("%s  %s\n", a.CreatedAt.Local().Format("15:04:05"), pressed(a))
			printAnswer(e, a)
		}
	})
}

// pressed is what was asked, as the live page shows it.
func pressed(a openapi.MeetingAnswer) string {
	asked := map[openapi.MeetingAnswerAction]string{
		openapi.MeetingAnswerActionAssist:         "Assist",
		openapi.MeetingAnswerActionWhatShouldISay: "What should I say?",
		openapi.MeetingAnswerActionFollowUp:       "Follow-up",
		openapi.MeetingAnswerActionRecap:          "Recap",
		openapi.MeetingAnswerActionTellMeMore:     "Tell me more",
		openapi.MeetingAnswerActionQuestion:       val(a.Question),
	}[a.Action]

	if a.Picture {
		return asked + "  (with a picture of the tab)"
	}

	return asked
}

func answersOf(ctx context.Context, e *env, id string) ([]openapi.MeetingAnswer, error) {
	resp, err := e.api.ListMeetingAnswersWithResponse(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("reading the answers of %s: %w", id, err)
	}

	if resp.JSON200 == nil {
		return nil, apiError("reading the answers of "+id, resp.StatusCode(), resp.JSONDefault)
	}

	return resp.JSON200.Data, nil
}

func printAnswer(e *env, a openapi.MeetingAnswer) {
	if a.Text != "" {
		e.printf("%s\n", a.Text)
	}

	switch a.State {
	case openapi.MeetingAnswerStateCutShort:
		e.printf("Cut short: %s\n", val(a.Failure))
	case openapi.MeetingAnswerStateFailed:
		e.printf("Failed: %s\n", val(a.Failure))
	case openapi.MeetingAnswerStateWriting:
		e.printf("Still being written.\n")
	case openapi.MeetingAnswerStateDone:
	}
}

// answerPoll is how often meetings say reads the answer it waits for.
const answerPoll = 500 * time.Millisecond

// meetingsSay presses a button of the thread or asks a question, and reads the answer again until it has ended, as
// followVideo does a video (video.go). One that is not whole is printed and fails the command.
func meetingsSay(ctx context.Context, e *env, fs *flag.FlagSet) error {
	id := fs.Arg(0)

	ask, err := askOf(fs)
	if err != nil {
		return err
	}

	resp, err := e.api.AskMeetingWithResponse(ctx, id, ask)
	if err != nil {
		return fmt.Errorf("asking in %s: %w", id, err)
	}

	// Another answer is being written, maybe to something else asked in another page: it is not this one's.
	if resp.JSON200 != nil {
		return fmt.Errorf("another answer is being written in %s, so nothing was asked; try again when it has ended", id)
	}

	if resp.JSON201 == nil {
		return apiError("asking in "+id, resp.StatusCode(), resp.JSONDefault)
	}

	a := *resp.JSON201

	for a.State == openapi.MeetingAnswerStateWriting {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(answerPoll):
		}

		list, err := answersOf(ctx, e, id)
		if err != nil {
			return err
		}

		for _, l := range list {
			if l.Id == a.Id {
				a = l
			}
		}
	}

	if err := e.print(fs, a, func() { printAnswer(e, a) }); err != nil {
		return err
	}

	switch a.State {
	case openapi.MeetingAnswerStateFailed:
		return fmt.Errorf("answer %s failed", a.Id)
	case openapi.MeetingAnswerStateCutShort:
		return fmt.Errorf("answer %s was cut short", a.Id)
	case openapi.MeetingAnswerStateDone, openapi.MeetingAnswerStateWriting:
	}

	return nil
}

// askOf reads what is asked from the flags: --question asks it, else --action, else what to say.
func askOf(fs *flag.FlagSet) (openapi.MeetingAsk, error) {
	ask := openapi.MeetingAsk{Action: openapi.MeetingAnswerAction(strings.ReplaceAll(str(fs, "action"), "-", "_"))}

	if isSet(fs, "question") {
		if isSet(fs, "action") {
			return ask, errors.New("give --question or --action, not both")
		}

		ask.Action, ask.Question = openapi.MeetingAnswerActionQuestion, new(str(fs, "question"))
	}

	if path := str(fs, "picture"); path != "" {
		data, err := os.ReadFile(path) //nolint:gosec // the caller names the picture it wants sent
		if err != nil {
			return ask, fmt.Errorf("reading the picture: %w", err)
		}

		ask.Picture = &data
	}

	return ask, nil
}

func isSet(fs *flag.FlagSet, name string) bool {
	set := false

	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			set = true
		}
	})

	return set
}

func meetingsCommands() []command {
	return []command{
		{
			name: "meetings list", summary: "the meetings, the newest first, with where each stands",
			flags: func(fs *flag.FlagSet) {
				fs.String("q", "", "only those whose title or transcript holds this")
				fs.Int("limit", 0, "how many (default 200)")
				jsonFlag(fs)
			},
			run: meetingsList,
		},
		{
			name: "meetings show", args: "<meeting_id>", min: 1, max: 1,
			summary: "a meeting: where it stands, its speakers, notes, decisions and actions",
			flags: func(fs *flag.FlagSet) {
				fs.Bool("transcript", false, "print its transcript too")
				jsonFlag(fs)
			},
			run: meetingsShow,
		},
		{
			name: "meetings upload", args: "<file>", min: 1, max: 1, long: true,
			summary: "upload a meeting's recording (at most 128 MB); it is heard and written up in the background (owner)",
			flags: func(fs *flag.FlagSet) {
				fs.String("language", "", "the meeting's language, an ISO-639-1 code such as vi (default: found)")
				fs.String("title", "", "the meeting's title (default: written from the meeting)")
				fs.String("people", "", "who was there, separated by commas; they help name the speakers")
				jsonFlag(fs)
			},
			run: meetingsUpload,
		},
		{
			name: "meetings rm", args: "<meeting_id>", min: 1, max: 1,
			summary: "delete a meeting with its recording, transcript and notes (owner)", flags: jsonFlag,
			run: meetingsRemove,
		},
		{
			name: "meetings notes", args: "<meeting_id>", min: 1, max: 1,
			summary: "write a meeting's notes again (owner)", flags: jsonFlag,
			run: meetingsNotes,
		},
		{
			name: "meetings speaker", args: "<meeting_id> <label> <name>", min: 3, max: 3,
			summary: "name a voice for the whole meeting; another voice's name merges the two, \"\" unnames it (owner)",
			flags:   jsonFlag, run: meetingsSpeaker,
		},
		{
			name: "meetings line", args: "<meeting_id> <n> <name>", min: 3, max: 3,
			summary: "say who spoke one line of a meeting (owner)", flags: jsonFlag, run: meetingsLine,
		},
		{
			name: "meetings done", args: "<meeting_id> <action_id>", min: 2, max: 2,
			summary: "mark an action of a meeting done (owner)",
			flags: func(fs *flag.FlagSet) {
				fs.Bool("undo", false, "mark it not done")
				jsonFlag(fs)
			},
			run: meetingsDone,
		},
		{
			name: "meetings actions", summary: "the actions of every meeting, the newest meeting first",
			flags: func(fs *flag.FlagSet) {
				fs.String("who", "", "only this person's, by the name shown")
				fs.String("state", "", "open, done or all (default all)")
				jsonFlag(fs)
			},
			run: meetingsActions,
		},
		{
			name: "meetings recording", args: "<meeting_id>", min: 1, max: 1, long: true,
			summary: "save a meeting's recording",
			flags: func(fs *flag.FlagSet) {
				fs.String("out", "", "the file to write (default its own name)")
				jsonFlag(fs)
			},
			run: meetingsRecording,
		},
		{
			name: "meetings settings", summary: "the models that write notes and suggestions, and your name; a flag sets one",
			flags: func(fs *flag.FlagSet) {
				fs.String("notes-model", "", "the gateway chat model that writes notes; \"\" for none (owner)")
				fs.String("answer-model", "", "the gateway chat model that writes a live meeting's suggestions, from the next "+
					"one; \"\" for the default (owner)")
				fs.String("user-name", "", "what you are called, for the suggestions of a live meeting; \"\" for none (owner)")
				jsonFlag(fs)
			},
			run: meetingsSettings,
		},
		{
			name:    "meetings words",
			summary: "the words to hear right every transcription is given; --add and --remove change yours",
			flags: func(fs *flag.FlagSet) {
				fs.String("add", "", "words to add, separated by commas (owner)")
				fs.String("remove", "", "words to remove, separated by commas (owner)")
				jsonFlag(fs)
			},
			run: meetingsWords,
		},
		{
			name: "meetings prep", args: "<meeting_id> <note>", min: 2, max: 2,
			summary: "write the brief the suggestions of a meeting being recorded follow; \"\" for none (owner)",
			flags:   jsonFlag, run: meetingsPrep,
		},
		{
			name:    "meetings sources",
			summary: "the notes and past meetings the suggestions of a meeting may read, for leave-out (owner)",
			flags:   jsonFlag, run: meetingsSources,
		},
		{
			name: "meetings leave-out", args: "<meeting_id>", min: 1, max: 1,
			summary: "say what a meeting's suggestions may not read; no flag puts everything back in (owner)",
			flags: func(fs *flag.FlagSet) {
				fs.Bool("memory", false, "leave out what Hypomnema remembers about you")
				fs.Bool("all-notes", false, "leave out every note")
				fs.Bool("all-meetings", false, "leave out every past meeting")
				fs.String("notes", "", "leave out these notes, by path, separated by commas")
				fs.String("meetings", "", "leave out these past meetings, by id, separated by commas")
				jsonFlag(fs)
			},
			run: meetingsLeaveOut,
		},
		{
			name: "meetings say", args: "<meeting_id>", min: 1, max: 1, long: true,
			summary: "ask what to say next in a meeting being recorded, or what a flag names (owner)",
			flags: func(fs *flag.FlagSet) {
				fs.String("action", "what-should-i-say", "assist, what-should-i-say, follow-up, recap or tell-me-more")
				fs.String("question", "", "ask this instead")
				fs.String("picture", "", "with assist or a question, an image of the screen to send; it is not kept")
				jsonFlag(fs)
			},
			run: meetingsSay,
		},
		{
			name: "meetings answers", args: "<meeting_id>", min: 1, max: 1,
			summary: "what was asked while a meeting was recorded, with the answers (owner)", flags: jsonFlag,
			run: meetingsAnswers,
		},
		{
			name: "meetings fix", args: "<meeting_id> <heard> <said>", min: 3, max: 3,
			summary: "replace a word heard wrong in a meeting's transcript; the right word joins your words (owner)",
			flags: func(fs *flag.FlagSet) {
				fs.Int("line", 0, "only this line (default: the whole meeting)")
				jsonFlag(fs)
			},
			run: meetingsFix,
		},
	}
}
