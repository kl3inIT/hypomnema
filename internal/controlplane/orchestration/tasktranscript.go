package orchestration

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// task_transcript (issue #689): a worker reads the transcripts of its own Task's Dispatches, what a hand-off left
// out, after t3code's t3_thread_read (apps/server/src/mcp/toolkits/orchestrator/tools.ts:259-271): paged by an
// item's place, at most 100 items a page, each item cut at a size the caller chooses up to 20,000 characters
// (packages/contracts/src/orchestratorMcp.ts:504-519), and the whole answer at most 30,000 bytes, below what Claude
// Code saves to a file (apps/server/src/mcp/OrchestratorMcpService.ts:189-191). The Task is the caller's Dispatch's:
// a Dispatch key reads no other Task. A worker's reasoning is left out, as a hand-off leaves it out.
const (
	TranscriptPageDefault  = 20
	TranscriptPageMax      = 100
	TranscriptCharsDefault = 2_000
	TranscriptCharsMax     = 20_000
	TranscriptAnswerBytes  = 30_000
)

// TranscriptDispatch is a Dispatch of the caller's Task, as task_transcript lists it.
type TranscriptDispatch struct {
	ID        string `json:"dispatch"`
	Status    string `json:"status"`
	Model     string `json:"model,omitempty"`
	Handoff   bool   `json:"handoff,omitempty"`
	Items     int64  `json:"items"`
	CreatedAt string `json:"created_at"`
	You       bool   `json:"you,omitempty"`
}

// TranscriptDispatchPage is one page of a Task's Dispatches, oldest first, bounded to TranscriptAnswerBytes.
// NextAfter is the count of Dispatches returned so far: pass it as after while HasMore is true to read on.
type TranscriptDispatchPage struct {
	Dispatches []TranscriptDispatch `json:"dispatches"`
	NextAfter  int64                `json:"next_after,omitempty"`
	HasMore    bool                 `json:"has_more"`
	Hint       string               `json:"hint,omitempty"`
}

// TranscriptEntry is an item of a transcript as task_transcript gives it. Chars is the length of a text that was
// cut: a tool's result keeps its end, any other item its start.
type TranscriptEntry struct {
	Seq    int64  `json:"seq"`
	Kind   string `json:"kind"`
	Tool   string `json:"tool,omitempty"`
	Text   string `json:"text"`
	Failed bool   `json:"failed,omitempty"`
	Chars  int    `json:"chars,omitempty"`
}

// TranscriptPage is one page of a Dispatch's transcript, oldest first. NextAfter is the seq to read on from.
type TranscriptPage struct {
	Dispatch  string            `json:"dispatch"`
	Items     []TranscriptEntry `json:"items"`
	NextAfter int64             `json:"next_after,omitempty"`
	HasMore   bool              `json:"has_more"`
}

// TaskDispatches lists one page of the Dispatches of the caller's Task, oldest first, the caller's own marked,
// bounded to TranscriptAnswerBytes (issues #689, #2819). Pass next_after as after while has_more is true to read on.
func (s *Service) TaskDispatches(ctx context.Context, caller string, after int64, limit int,
) (TranscriptDispatchPage, error) {
	q := s.read()

	d, err := q.GetDispatch(ctx, caller)
	if err != nil {
		return TranscriptDispatchPage{}, notFound(err, "dispatch", caller)
	}

	rows, err := q.TranscriptsOfTask(ctx, d.TaskID)
	if err != nil {
		return TranscriptDispatchPage{}, fmt.Errorf("listing the dispatches of %s: %w", d.TaskID, err)
	}

	all := make([]TranscriptDispatch, 0, len(rows))
	for _, r := range rows {
		all = append(all, TranscriptDispatch{
			ID: r.ID, Status: r.Status, Model: r.Model.String, Handoff: r.Handoff == 1, Items: r.Items,
			CreatedAt: millis(r.CreatedAt).UTC().Format(time.RFC3339), You: r.ID == caller,
		})
	}

	return TranscriptDispatchPageOf(all, after, limit), nil
}

const (
	dispatchListHintDone = "Read one with its dispatch; after 0 reads from its start."
	dispatchListHintMore = "More Dispatches follow: call again with after set to next_after while has_more is true, " +
		"or read one with its dispatch."
)

// TranscriptDispatchPageOf is one page of Dispatches, oldest first, starting after the given count, at most limit
// (default TranscriptPageMax) and bounded to TranscriptAnswerBytes.
func TranscriptDispatchPageOf(dispatches []TranscriptDispatch, after int64, limit int) TranscriptDispatchPage {
	if after < 0 {
		after = 0
	}

	if limit <= 0 {
		limit = TranscriptPageMax
	}

	limit = min(limit, TranscriptPageMax)

	page := TranscriptDispatchPage{
		Dispatches: []TranscriptDispatch{},
		Hint:       dispatchListHintDone,
	}

	if after >= int64(len(dispatches)) {
		return page
	}

	// Reserve overhead for the wrapper JSON including the longer Hint, has_more, and next_after.
	size := len(dispatchListHintMore) + 120

	for _, d := range dispatches[after:] {
		if len(page.Dispatches) == limit {
			page.HasMore = true

			break
		}

		entry, raw, ok := boundedTranscriptDispatch(d, len(page.Dispatches) == 0, TranscriptAnswerBytes-size-1)
		if !ok {
			continue
		}

		if len(page.Dispatches) > 0 && size+len(raw)+1 > TranscriptAnswerBytes {
			page.HasMore = true

			break
		}

		size += len(raw) + 1
		page.Dispatches = append(page.Dispatches, entry)
		page.NextAfter = after + int64(len(page.Dispatches))
	}

	if page.HasMore {
		page.Hint = dispatchListHintMore
	}

	return page
}

func boundedTranscriptDispatch(d TranscriptDispatch, shrinkToFit bool, byteBudget int,
) (TranscriptDispatch, []byte, bool) {
	raw, err := json.Marshal(d)
	if err != nil {
		return TranscriptDispatch{}, nil, false
	}

	if !shrinkToFit || len(raw) <= byteBudget {
		return d, raw, true
	}

	if r := []rune(d.Model); len(r) > 64 {
		d.Model = string(r[:64]) + "…"
		raw, err = json.Marshal(d)
		if err != nil {
			return TranscriptDispatch{}, nil, false
		}
	}

	return d, raw, true
}

// TaskTranscript reads a page of the transcript of a Dispatch of the caller's Task: the items after a seq, at most
// limit of them, each cut at maxChars. A Dispatch of another Task is not found.
func (s *Service) TaskTranscript(ctx context.Context, caller, dispatchID string, after int64, limit, maxChars int,
) (TranscriptPage, error) {
	if limit <= 0 {
		limit = TranscriptPageDefault
	}

	limit = min(limit, TranscriptPageMax)
	q := s.read()

	own, err := q.GetDispatch(ctx, caller)
	if err != nil {
		return TranscriptPage{}, notFound(err, "dispatch", caller)
	}

	d, err := q.GetDispatch(ctx, dispatchID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return TranscriptPage{}, fmt.Errorf("%w: dispatch %s is not a Dispatch of your Task", ErrNotFound, dispatchID)
		}

		return TranscriptPage{}, fmt.Errorf("reading dispatch %s: %w", dispatchID, err)
	}

	if d.TaskID != own.TaskID {
		return TranscriptPage{}, fmt.Errorf("%w: dispatch %s is not a Dispatch of your Task", ErrNotFound, dispatchID)
	}

	// Reasoning is passed over, so a page reads on until it holds limit items or the transcript ends.
	var items []Item

	from := after
	for {
		rows, err := q.ListDispatchItemsAfter(ctx, store.ListDispatchItemsAfterParams{
			DispatchID: dispatchID, After: from, Lim: int64(limit) + 1,
		})
		if err != nil {
			return TranscriptPage{}, fmt.Errorf("listing the items of %s: %w", dispatchID, err)
		}

		for _, r := range rows {
			if r.Kind != string(ItemReasoning) {
				items = append(items, itemOf(r))
			}

			from = r.Seq
		}

		if len(rows) <= limit || len(items) > limit {
			break
		}
	}

	return TranscriptPageOf(dispatchID, items, limit, maxChars), nil
}

// TranscriptPageOf is the page of items, oldest first, that task_transcript answers: at most limit of them, each cut
// at maxChars, while the answer stays within TranscriptAnswerBytes; HasMore says items are left after it. The evals
// answer their stand-in task_transcript with it.
func TranscriptPageOf(dispatchID string, items []Item, limit, maxChars int) TranscriptPage {
	if limit <= 0 {
		limit = TranscriptPageDefault
	}

	if maxChars <= 0 {
		maxChars = TranscriptCharsDefault
	}

	limit, maxChars = min(limit, TranscriptPageMax), min(maxChars, TranscriptCharsMax)
	page := TranscriptPage{Dispatch: dispatchID, Items: []TranscriptEntry{}}
	size := 200

	for _, it := range items {
		if it.Kind == ItemReasoning {
			continue
		}

		if len(page.Items) == limit {
			page.HasMore = true

			break
		}

		e, raw, ok := boundedTranscriptEntry(it, maxChars, len(page.Items) == 0, TranscriptAnswerBytes-size-1)
		if !ok {
			continue
		}

		if len(page.Items) > 0 && size+len(raw)+1 > TranscriptAnswerBytes {
			page.HasMore = true

			break
		}

		size += len(raw) + 1
		page.Items = append(page.Items, e)
		page.NextAfter = it.Seq
	}

	return page
}

func boundedTranscriptEntry(it Item, maxChars int, shrinkToFit bool, byteBudget int) (TranscriptEntry, []byte, bool) {
	chars := maxChars

	for {
		e := transcriptEntry(it, chars)

		raw, err := json.Marshal(e)
		if err != nil {
			return TranscriptEntry{}, nil, false
		}

		if !shrinkToFit || len(raw) <= byteBudget || chars <= 64 {
			return e, raw, true
		}

		chars = max(chars/2, 64)
	}
}

func transcriptEntry(it Item, maxChars int) TranscriptEntry {
	tool := it.Tool
	if utf8.RuneCountInString(tool) > maxChars {
		tool = string([]rune(tool)[:maxChars]) + "…"
	}

	e := TranscriptEntry{Seq: it.Seq, Kind: string(it.Kind), Tool: tool, Failed: it.Failed}

	text := it.Text
	if it.Kind == ItemToolCall {
		text = string(it.Input)
	}

	text = strings.TrimSpace(text)
	if n := utf8.RuneCountInString(text); n > maxChars {
		e.Chars = n
		r := []rune(text)

		if it.Kind == ItemToolResult {
			text = "[truncated]\n" + string(r[n-maxChars:])
		} else {
			text = string(r[:maxChars]) + "…"
		}
	}

	e.Text = text

	return e
}
