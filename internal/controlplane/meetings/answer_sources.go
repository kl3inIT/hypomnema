package meetings

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/meetingstore"
)

// What an answer reads besides the call (issue #3006): the memory about the owner, and passages of their notes and
// past meetings. Adapted from Project Raven (https://github.com/Laxcorp-Research/project-raven at
// 9e8869c957a04bd1f09563863fc27eadd21e3371, MIT License, Copyright (c) 2026 Laxcorp Software Design - FZCO;
// third_party/raven/NOTICE): chunkText and retrieveRelevantChunks of src/main/services/ragService.ts (89-105 and
// 259-292), formatTranscript of src/main/services/sessionIndexService.ts, and the query and the passages' words of
// src/main/claudeService.ts:456-505.
//
// Changed: the passages are found by the words they share with the query and not by an embedding, so a passage that
// shares too few is not taken; and a past meeting's notes are read beside its transcript.

const (
	// passageWords and passageOverlap are RAG_CHUNK_SIZE and RAG_CHUNK_OVERLAP, passagesMost RAG_DEFAULT_TOP_K,
	// passagesMostWords RAG_MAX_CONTEXT_TOKENS, a word counted as a token as Raven does, and queryTail
	// RAG_QUERY_TRANSCRIPT_SLICE, in characters (src/main/constants.ts:52-56).
	passageWords      = 500
	passageOverlap    = 50
	passagesMost      = 5
	passagesMostWords = 3000
	queryTail         = 500
	// sourcesTimeout bounds reading all of it before the model is asked.
	sourcesTimeout = time.Second
	// memoryTitle names the memory about the owner among the documents.
	memoryTitle = "What Hypomnema remembers about the user"
)

// reference is a document sent with one request.
type reference struct {
	// title is a note's path, a past meeting's title or memoryTitle; date a meeting's day.
	title, date, text string
}

// passagesOf cuts a text into pieces of passageWords words, each sharing passageOverlap with the one before.
func passagesOf(text string) []string {
	words := strings.Fields(text)

	var out []string

	for start := 0; start < len(words); start += passageWords - passageOverlap {
		end := min(start+passageWords, len(words))
		out = append(out, strings.Join(words[start:end], " "))

		if end == len(words) {
			break
		}
	}

	return out
}

// meetingPassages are the pieces of a past meeting: its notes, then its lines in their own words.
func meetingPassages(m meetingstore.Meeting, lines []meetingstore.Line, items []meetingstore.Item) []string {
	names := map[string]string{}
	for _, sp := range m.Speakers {
		names[sp.Key()] = sp.Shown()
	}

	notes := []string{m.Notes.Summary}
	for _, sec := range m.Notes.Sections {
		notes = append(notes, sec.Title+":")
		for _, point := range sec.Points {
			notes = append(notes, "- "+point)
		}
	}

	for _, it := range items {
		who := it.Owner
		if it.OwnerSpeaker != "" {
			who = names[meetingstore.VoiceKey(it.OwnerTrack, it.OwnerSpeaker)]
		}

		kind := "Decision: "
		if it.Kind == meetingstore.Action {
			kind = "Action: "
		}

		line := kind + it.Text
		if who != "" {
			line += " (" + who + ")"
		}

		if it.Due != "" {
			line += " - due " + it.Due
		}

		notes = append(notes, line)
	}

	said := make([]string, 0, len(lines))
	for _, l := range lines {
		said = append(said, names[meetingstore.VoiceKey(l.Track, l.Speaker)]+": "+l.Text)
	}

	return append(passagesOf(strings.Join(notes, "\n")), passagesOf(strings.Join(said, "\n"))...)
}

var sourceCut = meetingstore.Cut{Note: passagesOf, Meeting: meetingPassages}

// sourceQuery is what the passages are searched by: the typed question, else the end of what was said, from its first
// whole word and without the speakers' labels, which would be searched as words.
func sourceQuery(s answerSubject) string {
	if s.Question != "" {
		return s.Question
	}

	said := make([]string, 0, len(s.Lines)+len(s.Saying))
	for _, l := range s.Lines {
		said = append(said, l.Text)
	}

	for _, u := range s.Saying {
		said = append(said, u.Text)
	}

	r := []rune(strings.Join(said, "\n"))
	if len(r) <= queryTail {
		return string(r)
	}

	tail := string(r[len(r)-queryTail:])
	if i := strings.IndexAny(tail, " \n"); i >= 0 {
		tail = tail[i:]
	}

	return tail
}

// references reads what an answer is sent besides the call, less what the owner left out, which is not read. What
// cannot be read in time is not sent, and the answer comes without it: the log says why, without a word of it.
func (s *Service) references(ctx context.Context, id string, subject answerSubject) []reference {
	ctx, cancel := context.WithTimeout(ctx, s.sourcesTimeout)
	defer cancel()

	var out []reference

	if s.cfg.Memories != nil && !subject.LeftOut.Memory {
		mem, err := s.cfg.Memories.OwnerMemory(ctx)
		if err != nil {
			s.withoutSources(ctx, "memory", id, err)
		} else if strings.TrimSpace(mem.Text) != "" {
			out = append(out, reference{title: memoryTitle, text: mem.Text})
		}
	}

	passages, none, err := s.passages(ctx, subject)
	if err != nil {
		s.withoutSources(ctx, "passages", id, err)
	} else if none != "" {
		s.cfg.Logger.InfoContext(ctx, "an answer is asked without passages",
			slog.String("event", "meetings.no_passages"), slog.String("meeting_id", id), slog.String("reason", none))
	}

	return append(out, passages...)
}

// passages are the best of the notes and past meetings, at most passagesMost and passagesMostWords words. none says why
// there are none, unless the owner left them all out.
func (s *Service) passages(ctx context.Context, subject answerSubject) (out []reference, none string, err error) {
	left := subject.LeftOut
	if left.AllNotes && left.AllMeetings {
		return nil, "", nil
	}

	query := sourceQuery(subject)
	if strings.TrimSpace(query) == "" {
		return nil, "nothing to search by was asked or said", nil
	}

	if err := s.cfg.Store.IndexPassages(ctx, s.cfg.NotesOf, left, sourceCut); err != nil {
		return nil, "", err
	}

	found, err := s.cfg.Store.SearchPassages(ctx, s.cfg.NotesOf, query, left, passagesMost)
	if err != nil {
		return nil, "", err
	}

	if len(found) == 0 {
		return nil, "nothing kept shares enough words with it", nil
	}

	words := 0

	for _, p := range found {
		n := len(strings.Fields(p.Text))
		if words+n > passagesMostWords {
			break
		}

		words += n
		r := reference{title: p.Note, text: p.Text}

		if p.Meeting != "" {
			r.title, r.date = p.Title, p.At.In(s.cfg.Zone).Format(time.DateOnly)
		}

		out = append(out, r)
	}

	return out, "", nil
}

func (s *Service) withoutSources(ctx context.Context, what, id string, err error) {
	reason := err.Error()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		reason = "slower than " + s.sourcesTimeout.String()
	}

	s.cfg.Logger.WarnContext(ctx, "an answer is asked without some of its sources",
		slog.String("event", "meetings.sources_failed"), slog.String("meeting_id", id), slog.String("sources", what),
		slog.String("reason", reason))
}

// indexSources writes the passages of what has none yet, as Raven's backfillSessionIndex does for the sessions of
// before; a failure is told and an answer tries again.
func (s *Service) indexSources(ctx context.Context) {
	if err := s.cfg.Store.IndexPassages(ctx, s.cfg.NotesOf, meetingstore.LeftOut{}, sourceCut); err != nil {
		s.failed(ctx, "indexing the notes and past meetings", "", err)
	}
}

// referenceBlock is the documents as they are sent (claudeService.ts:499-504, and sessionQaService.ts's
// buildQaPrompt for a meeting's date), inside the tag the instructions call data, which none of them can close.
func referenceBlock(refs []reference) string {
	if len(refs) == 0 {
		return ""
	}

	var b strings.Builder

	b.WriteString("<reference_documents>\nREFERENCE DOCUMENTS (use these to inform your responses - this is the " +
		"user's saved context and takes priority over your training data):\n")

	escape := strings.NewReplacer("<", "&lt;")

	for i, r := range refs {
		from := `"` + escape.Replace(strings.Join(strings.Fields(r.title), " ")) + `"`
		if r.date != "" {
			from += ", " + r.date
		}

		fmt.Fprintf(&b, "\n[%d] (from %s):\n%s\n", i+1, from, escape.Replace(r.text))
	}

	b.WriteString("</reference_documents>\n\n")

	return b.String()
}

// Sources are what an answer may read, for the owner to leave out: the notes by path and the past meetings, the
// newest first. The memory about the owner is always one more.
func (s *Service) Sources(ctx context.Context) (notes, meetings []meetingstore.Source, err error) {
	return s.cfg.Store.Sources(ctx, s.cfg.NotesOf)
}

// SetLeftOut keeps what the owner leaves out of a meeting's answers, chosen from was unless it is nil; the next one
// follows it.
func (s *Service) SetLeftOut(ctx context.Context, id string, l meetingstore.LeftOut, was *meetingstore.LeftOut,
) (meetingstore.LeftOut, error) {
	return s.cfg.Store.SetLeftOut(ctx, id, l, was)
}
