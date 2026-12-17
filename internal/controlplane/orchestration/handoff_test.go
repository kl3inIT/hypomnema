package orchestration

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/secretmask"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

func handoffCall(seq int64, tool, input string) Item {
	return Item{Seq: seq, Kind: ItemToolCall, Tool: tool, Input: json.RawMessage(input)}
}

func handoffResult(seq int64, text string) Item {
	return Item{Seq: seq, Kind: ItemToolResult, Text: text}
}

// transcriptOf is the text between the hand-off's transcript tags.
func transcriptOf(t *testing.T, spec string) string {
	t.Helper()

	_, rest, ok := strings.Cut(spec, "<previous_transcript>\n")
	require.True(t, ok, spec)
	inside, _, ok := strings.Cut(rest, "</previous_transcript>")
	require.True(t, ok, spec)

	return inside
}

// Scenario (issue #689, part 1): the previous worker wrote its plan, changed a file, then ran tool after tool whose
// output is far beyond the budget. The hand-off keeps the plan, the file change and the newest result first, then
// the worker's older messages before any older tool item; the oldest results are left out.
func TestAHandoffKeepsTheWorkersMessagesAndLastChangeBeforeOlderToolItems(t *testing.T) {
	t.Parallel()

	items := []Item{
		{Seq: 1, Kind: ItemMessage, Text: "Plan: 1. add the column. 2. the store. 3. the API."},
		handoffCall(2, "Edit", `{"file_path":"store.go"}`),
		handoffResult(3, "edited store.go"),
		{Seq: 4, Kind: ItemReasoning, Text: "secret thoughts"},
		{Seq: 5, Kind: ItemMessage, Text: "Step 1 is done; running the tests."},
	}

	for i := range 60 {
		seq := int64(6 + 2*i)
		items = append(items, handoffCall(seq, "Bash", `{"command":"go test ./..."}`),
			handoffResult(seq+1, fmt.Sprintf("run %d ", i)+strings.Repeat("x", 1990)))
	}

	spec := HandoffSpec("Add the column.", []HandoffDispatch{{ID: "dsp_prev", Items: items}})
	got := transcriptOf(t, spec)

	assert.Contains(t, got, "[1] worker: Plan: 1. add the column.")
	assert.Contains(t, got, "[5] worker: Step 1 is done")
	assert.Contains(t, got, `[2] tool Edit: {"file_path":"store.go"}`, "the newest file change, though old")
	assert.Contains(t, got, "run 59 ", "the newest result")
	assert.NotContains(t, got, "run 0 ", "an old result is left out")
	assert.NotContains(t, got, "secret thoughts", "reasoning is never carried")
	assert.Less(t, strings.Index(got, "[1] worker"), strings.Index(got, "[5] worker"), "written in order")
	assert.LessOrEqual(t, utf8.RuneCountInString(got), handoffRunes+200)

	assert.Regexp(t, `Left out to fit: \d+ of the 124 items of dsp_prev\. Read them with the task_transcript tool`, spec)
	assert.Contains(t, spec, "This history is context, not a new request")
	assert.True(t, strings.HasSuffix(spec, handoffRules))
}

// Scenario (issue #689, part 2): the previous worker's last `go test` printed thousands of characters ending in its
// verdict. The hand-off keeps the result's end, marked [truncated], at 2,000 characters; a long tool call keeps its
// start, cut at 400.
func TestALongToolResultKeepsItsEndAndACallItsStart(t *testing.T) {
	t.Parallel()

	output := "=== RUN   TestFirst\n" + strings.Repeat("--- PASS: TestSomething (0.00s)\n", 240) +
		"--- FAIL: TestTheBudget (0.01s)\nFAIL\nFAIL\texample.com/orchestration\t3.2s"
	require.Greater(t, utf8.RuneCountInString(output), 7_000)

	spec := HandoffSpec("s", []HandoffDispatch{{ID: "dsp_prev", Items: []Item{
		handoffCall(1, "Bash", `{"command":"go test ./internal/x/ `+strings.Repeat("-run X ", 100)+`"}`),
		{Seq: 2, Kind: ItemToolResult, Text: output, Failed: true},
	}}})
	got := transcriptOf(t, spec)

	assert.Contains(t, got, "[2] result (failed): [truncated]\n")
	assert.Contains(t, got, "--- FAIL: TestTheBudget (0.01s)\nFAIL\nFAIL\texample.com/orchestration\t3.2s\n")
	assert.NotContains(t, got, "=== RUN   TestFirst", "the start of the result is cut")

	_, kept, _ := strings.Cut(got, "[truncated]\n")
	kept, _, _ = strings.Cut(kept, "\n</dispatch>")
	assert.Equal(t, handoffResultRunes, utf8.RuneCountInString(kept))

	callLine, _, _ := strings.Cut(got[strings.Index(got, "[1] "):], "\n")
	assert.True(t, strings.HasPrefix(callLine, `[1] tool Bash: {"command":"go test ./internal/x/`))
	assert.Equal(t, handoffLineRunes+len("[1] ")+1, utf8.RuneCountInString(callLine), "cut at 400 and marked …")
	assert.NotContains(t, spec, "Left out to fit", "nothing was left out")
}

// Scenario (issue #689, part 3): the work sits in an older Dispatch and the previous one died after two items. Every
// earlier Dispatch is read, each block naming its Dispatch, written oldest first; the budget is filled from the
// newest Dispatch first, so when it is short the older Dispatch's tool items go first, not its messages.
func TestEveryEarlierDispatchIsReadNewestFirstAndNamed(t *testing.T) {
	t.Parallel()

	older := []Item{{Seq: 1, Kind: ItemMessage, Text: "I added the migration and the store."}}
	for i := range 20 {
		older = append(older, handoffResult(int64(2+i), fmt.Sprintf("older %d ", i)+strings.Repeat("o", 1990)))
	}

	newer := []Item{{Seq: 1, Kind: ItemMessage, Text: "Continuing."}}
	for i := range 16 {
		newer = append(newer, handoffResult(int64(2+i), fmt.Sprintf("newer %d ", i)+strings.Repeat("n", 1990)))
	}

	spec := HandoffSpec("s", []HandoffDispatch{{ID: "dsp_newer", Items: newer}, {ID: "dsp_older", Items: older}})
	got := transcriptOf(t, spec)

	first := strings.Index(got, `<dispatch id="dsp_older" worker="1 of 2">`)
	second := strings.Index(got, `<dispatch id="dsp_newer" worker="2 of 2, the one before you">`)
	require.GreaterOrEqual(t, first, 0, got)
	require.Greater(t, second, first, "oldest first")

	assert.Contains(t, got, "I added the migration and the store.", "an older worker's message is kept")
	assert.Contains(t, got, "newer 0 ", "the newer Dispatch's items fill the budget first")
	assert.NotContains(t, got, "older 0 ", "the older Dispatch's oldest tool item is left out")
	assert.Regexp(t, `Left out to fit: \d+ of the 21 items of dsp_older\.`, spec)
	assert.NotContains(t, spec, "items of dsp_newer", "nothing of the newer Dispatch was left out")

	dead := HandoffSpec("s", []HandoffDispatch{{ID: "dsp_dead"}, {ID: "dsp_older", Items: older[:1]}})
	assert.Contains(t, dead, "<dispatch id=\"dsp_dead\" worker=\"2 of 2, the one before you\">\n(no transcript)\n")
}

// Scenario (issue #689, part 4): the budget is 36,000 characters with no count of items: a hundred short items are
// all carried, which the old forty would not; with much more, what is carried stays within the budget.
func TestTheBudgetIsCharactersWithNoItemCount(t *testing.T) {
	t.Parallel()

	var short []Item
	for i := range 100 {
		short = append(short, handoffResult(int64(i+1), fmt.Sprintf("ok %d", i)))
	}

	spec := HandoffSpec("s", []HandoffDispatch{{ID: "dsp_prev", Items: short}})
	assert.Contains(t, spec, "[1] result: ok 0\n")
	assert.Contains(t, spec, "[100] result: ok 99\n")
	assert.NotContains(t, spec, "Left out to fit")

	var long []Item
	for i := range 400 {
		long = append(long, handoffResult(int64(i+1), strings.Repeat("y", 300)))
	}

	got := transcriptOf(t, HandoffSpec("s", []HandoffDispatch{{ID: "dsp_prev", Items: long}}))
	lines := strings.Count(got, "] result: ")
	assert.Greater(t, lines, 100)
	assert.Less(t, lines, 400)

	used := 0
	for _, line := range strings.Split(strings.TrimSuffix(got, "\n"), "\n") {
		if strings.HasPrefix(line, "[") {
			used += utf8.RuneCountInString(line) + 1
		}
	}

	assert.LessOrEqual(t, used, handoffRunes)
}

// Scenario (issue #689, part 5): a Task with no earlier Dispatch is told no transcript and no left-out note.
func TestAHandoffWithoutAnEarlierDispatch(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "s\n\n"+handoffIntro+handoffRules, HandoffSpec("s", nil))
}

// Scenario (issue #689, parts 3 and 5, through the store): a worker writes its plan and runs tools, then meets a
// usage limit; its profile's fallback takes over. The offer it is sent carries the plan under its Dispatch's name.
func TestAHandoffOfferCarriesTheEarlierWorkersTranscript(t *testing.T) {
	t.Parallel()

	w := fallbackWorld(t)
	ctx := t.Context()

	w.tasks(NewTask{Ref: "a", Profile: "writer", Spec: "do a"})
	first := w.dispatchOf(w.schedule().Created[0])
	call := w.begin(first.ID)

	items := []Item{{Seq: 1, Kind: ItemMessage, Text: "Plan: write the migration, then the API."}}
	for i := range 45 {
		items = append(items, handoffCall(int64(2+i), "Bash", `{"command":"ls"}`))
	}

	for start := 0; start < len(items); start += 200 {
		end := min(start+200, len(items))
		_, err := w.s.AddItems(ctx, first.NodeID, first.ID, items[start:end])
		require.NoError(t, err)
	}

	resets := w.clock.Now().Add(time.Hour)
	w.gatewayCooling("/v1/messages", first.Model, resets)
	require.NoError(t, w.finish(call, Outcome{Class: FailureRateLimited, ResetsAt: &resets}))

	created := w.schedule().Created
	require.Len(t, created, 1)
	second := w.dispatchOf(created[0])
	require.True(t, second.Handoff)

	spec := w.offerOf(second.ID).Spec
	assert.True(t, strings.HasPrefix(spec, "do a\n\n"+handoffIntro))
	assert.Contains(t, spec, `<dispatch id="`+first.ID+`" worker="1 of 1, the one before you">`+"\n"+
		"[1] worker: Plan: write the migration, then the API.\n")
	assert.Contains(t, spec, `[46] tool Bash: {"command":"ls"}`)
}

// Scenario (issue #689, part 5): a worker reads its Task's earlier Dispatch with task_transcript: the list marks its
// own, a page is read from a seq on and gives where to go on, reasoning is left out, and a Dispatch of another Task
// is not found.
func TestTaskTranscriptReadsOnlyTheCallersTask(t *testing.T) {
	t.Parallel()

	w := fallbackWorld(t)
	ctx := t.Context()

	w.tasks(NewTask{Ref: "a", Profile: "writer", Spec: "do a"})
	first := w.dispatchOf(w.schedule().Created[0])
	call := w.begin(first.ID)

	items := []Item{{Seq: 1, Kind: ItemMessage, Text: "plan"}, {Seq: 2, Kind: ItemReasoning, Text: "hidden"}}
	for i := range 30 {
		items = append(items, handoffResult(int64(3+i), fmt.Sprintf("r%d", i)))
	}

	for start := 0; start < len(items); start += 200 {
		end := min(start+200, len(items))
		_, err := w.s.AddItems(ctx, first.NodeID, first.ID, items[start:end])
		require.NoError(t, err)
	}

	resets := w.clock.Now().Add(time.Hour)
	w.gatewayCooling("/v1/messages", first.Model, resets)
	require.NoError(t, w.finish(call, Outcome{Class: FailureRateLimited, ResetsAt: &resets}))

	second := w.dispatchOf(w.schedule().Created[0])

	listPage, err := w.s.TaskDispatches(ctx, second.ID, 0, 0)
	require.NoError(t, err)
	require.Len(t, listPage.Dispatches, 2)
	assert.False(t, listPage.HasMore)
	assert.Equal(t, first.ID, listPage.Dispatches[0].ID)
	assert.Equal(t, int64(31), listPage.Dispatches[0].Items, "reasoning is not counted")
	assert.False(t, listPage.Dispatches[0].You)
	assert.True(t, listPage.Dispatches[1].You)
	assert.True(t, listPage.Dispatches[1].Handoff)

	page, err := w.s.TaskTranscript(ctx, second.ID, first.ID, 0, 10, 0)
	require.NoError(t, err)
	require.Len(t, page.Items, 10)
	assert.Equal(t, "plan", page.Items[0].Text)
	assert.Equal(t, int64(3), page.Items[1].Seq, "reasoning is passed over")
	assert.True(t, page.HasMore)

	rest, err := w.s.TaskTranscript(ctx, second.ID, first.ID, page.NextAfter, 100, 0)
	require.NoError(t, err)
	require.Len(t, rest.Items, 21)
	assert.Equal(t, "r29", rest.Items[20].Text)
	assert.False(t, rest.HasMore)

	w.tasks(NewTask{Ref: "b", Profile: "writer", Spec: "do b"})
	w.advance(2 * time.Hour)
	w.alive(w.node)

	var other string

	for _, id := range w.schedule().Created {
		if d := w.dispatchOf(id); w.task(d.TaskID).Spec == "do b" {
			other = id
		}
	}

	require.NotEmpty(t, other)

	_, err = w.s.TaskTranscript(ctx, other, first.ID, 0, 10, 0)
	require.ErrorIs(t, err, ErrNotFound, "another Task's worker reads nothing of this one")
	_, err = w.s.TaskTranscript(ctx, second.ID, "dsp_nowhere", 0, 10, 0)
	require.ErrorIs(t, err, ErrNotFound)
}

// Scenario (issue #689, part 5): a page of task_transcript is bounded: each item cut at max_chars (a result keeping
// its end), at most 100 items, and the whole answer at most 30,000 bytes, reading on by next_after.
func TestATranscriptPageIsBounded(t *testing.T) {
	t.Parallel()

	big := []Item{
		handoffResult(1, "start "+strings.Repeat("z", 30_000)+" verdict"),
		handoffResult(2, strings.Repeat("a", 19_000)),
		handoffResult(3, "small"),
	}

	page := TranscriptPageOf("dsp_a", big, 0, TranscriptCharsMax)
	require.Len(t, page.Items, 1, "a second 19,000 would pass 30,000 bytes")
	assert.True(t, strings.HasSuffix(page.Items[0].Text, " verdict"))
	assert.True(t, strings.HasPrefix(page.Items[0].Text, "[truncated]\n"))
	assert.Equal(t, 30_014, page.Items[0].Chars)
	assert.Equal(t, int64(1), page.NextAfter)
	assert.True(t, page.HasMore)

	raw, err := json.Marshal(page)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(raw), TranscriptAnswerBytes)

	call := TranscriptPageOf("dsp_a", []Item{handoffCall(1, "Bash", `{"command":"`+strings.Repeat("c", 50)+`"}`)},
		0, 10)
	assert.Equal(t, `{"command"`+"…", call.Items[0].Text, "a call keeps its start")

	var many []Item
	for i := range 150 {
		many = append(many, handoffResult(int64(i+1), "ok"))
	}

	assert.Len(t, TranscriptPageOf("dsp_a", many, 500, 0).Items, TranscriptPageMax)
	assert.Len(t, TranscriptPageOf("dsp_a", many, 0, 0).Items, TranscriptPageDefault)
}

// Scenario (issue #689, review): a single item whose multi-byte runes exceed TranscriptAnswerBytes when JSON-encoded
// is still bounded to TranscriptAnswerBytes; operational errors from GetDispatch are not turned into ErrNotFound.
func TestTranscriptPageBoundsMultiByteItemAndPreservesOperationalError(t *testing.T) {
	t.Parallel()

	fourByte := []Item{handoffResult(1, strings.Repeat("😀", 9_000)+" verdict")}
	page := TranscriptPageOf("dsp_a", fourByte, 0, TranscriptCharsMax)
	require.Len(t, page.Items, 1)
	assert.True(t, strings.HasSuffix(page.Items[0].Text, " verdict"))

	raw, err := json.Marshal(page)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(raw), TranscriptAnswerBytes)

	hugeTool := []Item{{Seq: 1, Kind: ItemToolCall, Tool: strings.Repeat("t", 40_000), Input: json.RawMessage(`"ok"`)}}
	toolPage := TranscriptPageOf("dsp_a", hugeTool, 0, TranscriptCharsMax)
	require.Len(t, toolPage.Items, 1)

	toolRaw, err := json.Marshal(toolPage)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(toolRaw), TranscriptAnswerBytes)

	w := fallbackWorld(t)
	w.tasks(NewTask{Ref: "a", Profile: "writer", Spec: "do a"})
	first := w.dispatchOf(w.schedule().Created[0])

	canceled, cancel := context.WithCancel(t.Context())
	cancel()

	_, err = w.s.TaskTranscript(canceled, first.ID, first.ID, 0, 10, 0)
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrNotFound)
}

// Scenario (issue #689, review): a failed edit call does not take the newest-file-change slot over an earlier
// successful ACP patch call; when task_transcript is disallowed by the receiving worker's switches (e.g. report
// preset), the omission note does not advertise it; a tail-cut tool result still masks a split secret.
func TestHandoffFileChangePredicatesSwitchGatingAndTailSecretMask(t *testing.T) {
	t.Parallel()

	items := []Item{
		{Seq: 1, Kind: ItemToolCall, CallID: "c1", Tool: "patch", Input: json.RawMessage(`{"path":"good.go"}`)},
		{Seq: 2, Kind: ItemToolResult, CallID: "c1", Text: "patched good.go"},
		{Seq: 3, Kind: ItemToolCall, CallID: "c2", Tool: "Edit", Input: json.RawMessage(`{"path":"bad.go"}`)},
		{Seq: 4, Kind: ItemToolResult, CallID: "c2", Text: "old_string not found", Failed: true},
	}

	for i := range 200 {
		seq := int64(5 + 2*i)
		items = append(items, handoffCall(seq, "Bash", `{"command":"go test ./... `+strings.Repeat("a", 200)+`"}`),
			handoffResult(seq+1, fmt.Sprintf("run %d ", i)+strings.Repeat("x", 1990)))
	}

	got := transcriptOf(t, HandoffSpec("s", []HandoffDispatch{{ID: "dsp_prev", Items: items}}))
	assert.Contains(t, got, `[1] tool patch: {"path":"good.go"}`, "successful ACP patch takes the file-change slot")
	assert.NotContains(t, got, `[3] tool Edit: {"path":"bad.go"}`, "failed Edit does not take the file-change slot")

	// Switch gating through the store: a report-preset worker has no task_transcript tool, so its hand-off does not
	// advertise it.
	w := fallbackWorld(t)
	ctx := t.Context()

	_, _, err := w.s.Profiles().ApplyProfile(ctx, "",
		"name: reporter\ndescription: d\nruntime: claude\n"+
			"model: {provider: claude-subscription, name: claude-opus-5-5, effort: high}\n"+
			"fallbacks: [claude-subscription/claude-sonnet-5-5]\n"+
			"preset: "+agenttool.PresetReport+"\n")
	require.NoError(t, err)

	w.tasks(NewTask{Ref: "r", Profile: "reporter", Spec: "do r"})
	first := w.dispatchOf(w.schedule().Created[0])
	call := w.begin(first.ID)

	longItems := make([]Item, 0, 60)
	for i := range 30 {
		seq := int64(1 + 2*i)
		longItems = append(longItems, handoffCall(seq, "Bash", `{"command":"echo x"}`),
			handoffResult(seq+1, fmt.Sprintf("run %d ", i)+strings.Repeat("x", 1990)))
	}

	_, err = w.s.AddItems(ctx, first.NodeID, first.ID, longItems)
	require.NoError(t, err)

	resets := w.clock.Now().Add(time.Hour)
	w.gatewayCooling("/v1/messages", first.Model, resets)
	require.NoError(t, w.finish(call, Outcome{Class: FailureRateLimited, ResetsAt: &resets}))

	second := w.dispatchOf(w.schedule().Created[0])
	spec := w.offerOf(second.ID).Spec
	assert.Contains(t, spec, "Left out to fit:")
	assert.NotContains(t, spec, "task_transcript")

	// A secret split across the start of a tail-cut tool result is masked by maskCut, even when the retained text
	// also ends with the legacy trailing cut marker.
	w.s.mask = secretmask.New()
	w.s.mask.Add("sk-live-secret-token-99999")
	masked := w.s.maskCut("[51272 earlier bytes not kept] …\nret-token-99999\n--- FAIL: TestX")
	assert.NotContains(t, masked, "ret-token-99999")
	assert.Contains(t, masked, "--- FAIL: TestX")

	both := w.s.maskCut("[51272 earlier bytes not kept] …\nret-token-99999\nmid\nsk-live-sec\n… [12 more bytes not kept]")
	assert.NotContains(t, both, "ret-token-99999")
	assert.NotContains(t, both, "sk-live-sec")
	assert.Contains(t, both, "mid")
}

// Scenario (issue #689, review): a long Dispatch with 600 items (plan at seq 1 behind 599 tool items) is loaded with
// bounded queries, keeps seq 1 and the newest items, and reports the exact total item count in the omission note.
func TestHandoffSpecBoundsReadsOnLongDispatch(t *testing.T) {
	t.Parallel()

	w := fallbackWorld(t)
	ctx := t.Context()

	w.tasks(NewTask{Ref: "long", Profile: "writer", Spec: "do long"})
	first := w.dispatchOf(w.schedule().Created[0])
	call := w.begin(first.ID)

	items := make([]Item, 0, 600)
	items = append(items, Item{Seq: 1, Kind: ItemMessage, Text: "Plan: keep expired keys 30 days."})

	for i := range 599 {
		seq := int64(2 + i)
		if i%2 == 0 {
			items = append(items, handoffCall(seq, "Bash", `{"command":"go test ./..."}`))
		} else {
			items = append(items, handoffResult(seq, fmt.Sprintf("run %d ", i)+strings.Repeat("x", 1500)))
		}
	}

	for start := 0; start < len(items); start += 200 {
		end := min(start+200, len(items))
		_, err := w.s.AddItems(ctx, first.NodeID, first.ID, items[start:end])
		require.NoError(t, err)
	}

	resets := w.clock.Now().Add(time.Hour)
	w.gatewayCooling("/v1/messages", first.Model, resets)
	require.NoError(t, w.finish(call, Outcome{Class: FailureRateLimited, ResetsAt: &resets}))

	second := w.dispatchOf(w.schedule().Created[0])
	spec := w.offerOf(second.ID).Spec
	assert.Contains(t, spec, "[1] worker: Plan: keep expired keys 30 days.")
	assert.Contains(t, spec, "run 597 ")
	assert.Regexp(t, `Left out to fit: \d+ of the 600 items of `+first.ID, spec)
}

type countingDBTX struct {
	db          store.DBTX
	itemQueries int
}

func (c *countingDBTX) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return c.db.ExecContext(ctx, query, args...)
}

func (c *countingDBTX) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	return c.db.PrepareContext(ctx, query)
}

func (c *countingDBTX) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if strings.Contains(query, "FROM dispatch_items") || strings.Contains(query, "JOIN dispatch_items") {
		c.itemQueries++
	}

	return c.db.QueryContext(ctx, query, args...)
}

func (c *countingDBTX) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if strings.Contains(query, "FROM dispatch_items") || strings.Contains(query, "JOIN dispatch_items") {
		c.itemQueries++
	}

	return c.db.QueryRowContext(ctx, query, args...)
}

// Scenario (issue #2819): when a newer Dispatch has large messages whose loaded total exceeds 36,000 runes (so one
// does not fit and is skipped), an older Dispatch's short message that still fits in the remaining budget is kept.
func TestHandoffKeepsOlderShortMessageAfterLargeSkippedMessages(t *testing.T) {
	t.Parallel()

	w := fallbackWorld(t)
	ctx := t.Context()

	w.tasks(NewTask{Ref: "msg-budget", Profile: "writer", Spec: "do msg budget"})
	first := w.dispatchOf(w.schedule().Created[0])
	call1 := w.begin(first.ID)

	_, err := w.s.AddItems(ctx, first.NodeID, first.ID, []Item{
		{Seq: 1, Kind: ItemMessage, Text: "Plan: older short message must be kept."},
		handoffResult(2, "older result"),
	})
	require.NoError(t, err)

	resets1 := w.clock.Now().Add(time.Hour)
	w.gatewayCooling("/v1/messages", first.Model, resets1)
	require.NoError(t, w.finish(call1, Outcome{Class: FailureRateLimited, ResetsAt: &resets1}))

	second := w.dispatchOf(w.schedule().Created[0])
	call2 := w.begin(second.ID)

	// Newer Dispatch: 25,000-rune message (fits) + 20,000-rune message (skipped; leaves ~11,000 runes) + file change +
	// enough tool results to saturate otherRunes (>= 36,000) so the older Dispatch is not fetched as recent items.
	newerItems := []Item{
		{Seq: 1, Kind: ItemMessage, Text: "skipped-large: " + strings.Repeat("b", 20_000)},
		{Seq: 2, Kind: ItemMessage, Text: "kept-large: " + strings.Repeat("a", 25_000)},
		{Seq: 3, Kind: ItemToolCall, CallID: "e1", Tool: "Edit", Input: json.RawMessage(`{"path":"a.go"}`)},
		{Seq: 4, Kind: ItemToolResult, CallID: "e1", Text: "edited"},
	}
	for i := range 20 {
		newerItems = append(newerItems, handoffResult(int64(5+i), fmt.Sprintf("r%d ", i)+strings.Repeat("x", 1990)))
	}

	_, err = w.s.AddItems(ctx, second.NodeID, second.ID, newerItems)
	require.NoError(t, err)

	w.advance(2 * time.Hour)
	w.alive(w.node)

	resets2 := w.clock.Now().Add(time.Hour)
	w.gatewayCooling("/v1/messages", second.Model, resets2)
	require.NoError(t, w.finish(call2, Outcome{Class: FailureRateLimited, ResetsAt: &resets2}))

	third := w.dispatchOf(w.schedule().Created[0])
	spec := w.offerOf(third.ID).Spec
	assert.Contains(t, spec, "[1] worker: Plan: older short message must be kept.")
	assert.NotContains(t, spec, "skipped-large:")
}

// Scenario (issue #2819): a long Task with many earlier Dispatches builds its hand-off with a bounded number of
// dispatch_items queries, rather than reading up to 200 rows from every earlier Dispatch.
func TestHandoffBoundsQueriesAcrossManyEarlierDispatches(t *testing.T) {
	t.Parallel()

	w := fallbackWorld(t)
	ctx := t.Context()

	w.tasks(NewTask{Ref: "many-dsp", Profile: "writer", Spec: "do many"})
	first := w.dispatchOf(w.schedule().Created[0])
	call := w.begin(first.ID)
	_, err := w.s.AddItems(ctx, first.NodeID, first.ID, []Item{
		{Seq: 1, Kind: ItemMessage, Text: "Plan: first dispatch."},
	})
	require.NoError(t, err)

	now := w.clock.Now().UnixMilli()
	resets := w.clock.Now().Add(time.Hour)
	w.gatewayCooling("/v1/messages", first.Model, resets)
	require.NoError(t, w.finish(call, Outcome{Class: FailureRateLimited, ResetsAt: &resets}))

	w.advance(time.Minute)
	w.alive(w.node)
	next := w.dispatchOf(w.schedule().Created[0])

	// Insert 25 earlier Dispatches between first and next, each with 40 tool items and no file changes.
	for i := range 25 {
		did := fmt.Sprintf("dsp_hist_%02d", i)
		ts := now + int64(i+1)*1000
		_, err = w.db.ExecContext(ctx,
			`INSERT INTO dispatches (id, task_id, conversation_id, node_id, status, failure_class, model, handoff, created_at, updated_at, settled_at)
			 VALUES (?, ?, ?, ?, 'failed', 'rate_limited', ?, 1, ?, ?, ?)`,
			did, first.TaskID, first.ConversationID, first.NodeID, first.Model, ts, ts, ts)
		require.NoError(t, err)

		// Put one fitting tool result at seq 1 of the newest Dispatch so the 36,000-rune budget fills down below
		// minHandoffItemRunes within the first batch and reading stops before scanning older Dispatches.
		seqOffset := int64(1)
		if i == 24 {
			seqOffset = 2

			data, mErr := json.Marshal(Item{Text: strings.Repeat("y", 942)})
			require.NoError(t, mErr)
			_, err = w.db.ExecContext(ctx,
				`INSERT INTO dispatch_items (dispatch_id, seq, kind, data, created_at) VALUES (?, 1, 'tool_result', ?, ?)`,
				did, string(data), ts)
			require.NoError(t, err)
		}

		for j := range 40 {
			seq := int64(j) + seqOffset
			data, mErr := json.Marshal(Item{Text: fmt.Sprintf("d%d-r%d ", i, j) + strings.Repeat("x", 1500)})
			require.NoError(t, mErr)
			_, err = w.db.ExecContext(ctx,
				`INSERT INTO dispatch_items (dispatch_id, seq, kind, data, created_at) VALUES (?, ?, 'tool_result', ?, ?)`,
				did, seq, string(data), ts)
			require.NoError(t, err)
		}
	}

	rawD, err := store.New(w.db).GetDispatch(ctx, next.ID)
	require.NoError(t, err)

	counted := &countingDBTX{db: w.db}
	spec, err := handoffSpec(ctx, store.New(counted), rawD, "do many")
	require.NoError(t, err)

	assert.Contains(t, spec, "[1] worker: Plan: first dispatch.")
	assert.Contains(t, spec, "d24-r39 ")
	assert.LessOrEqual(t, counted.itemQueries, 6, "handoff should not query dispatch_items per earlier Dispatch")
}

// Scenario (issue #2819): TaskDispatches bounds its response to TranscriptAnswerBytes (like TaskTranscript) and
// preserves operational errors from the caller lookup without collapsing them into ErrNotFound.
func TestTaskDispatchesIsBoundedToTranscriptAnswerBytes(t *testing.T) {
	t.Parallel()

	w := fallbackWorld(t)
	ctx := t.Context()

	w.tasks(NewTask{Ref: "many-list", Profile: "writer", Spec: "do many list"})
	first := w.dispatchOf(w.schedule().Created[0])

	now := w.clock.Now().UnixMilli()
	for i := range 300 {
		did := fmt.Sprintf("dsp_list_%04d", i)
		ts := now + int64(i+1)*1000
		_, err := w.db.ExecContext(ctx,
			`INSERT INTO dispatches (id, task_id, conversation_id, node_id, status, failure_class, model, handoff, created_at, updated_at, settled_at)
			 VALUES (?, ?, ?, ?, 'failed', 'rate_limited', 'claude-subscription/claude-opus-5-5', 1, ?, ?, ?)`,
			did, first.TaskID, first.ConversationID, first.NodeID, ts, ts, ts)
		require.NoError(t, err)
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()

	_, err := w.s.TaskDispatches(canceled, first.ID, 0, 0)
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrNotFound)

	var seen []string

	after := int64(0)
	pages := 0

	for {
		page, err := w.s.TaskDispatches(ctx, first.ID, after, 0)
		require.NoError(t, err)

		raw, err := json.Marshal(page)
		require.NoError(t, err)
		assert.LessOrEqual(t, len(raw), TranscriptAnswerBytes)

		for _, d := range page.Dispatches {
			seen = append(seen, d.ID)
		}

		pages++
		if !page.HasMore {
			break
		}

		assert.Contains(t, page.Hint, "next_after")
		require.Greater(t, page.NextAfter, after)
		after = page.NextAfter
	}

	assert.Greater(t, pages, 1, "301 dispatches should page under TranscriptAnswerBytes / TranscriptPageMax")
	assert.Len(t, seen, 301, "every Dispatch of the Task is reached by paging")
	assert.Equal(t, first.ID, seen[0])
	assert.Equal(t, "dsp_list_0299", seen[len(seen)-1])

	// Also bound a single entry with an oversized Model label.
	huge := TranscriptDispatchPageOf([]TranscriptDispatch{{ID: "dsp_big", Model: strings.Repeat("m", 40_000)}}, 0, 0)
	rawHuge, err := json.Marshal(huge)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(rawHuge), TranscriptAnswerBytes)
}

// Scenario (issue #2819 review): when earlier Dispatches together hold more than 200 short messages and more than 200
// short notices whose combined length still fits inside the 36,000-rune hand-off budget, the hand-off reads further
// batches and keeps every fitting item rather than stopping at 200 across the Task.
func TestHandoffKeepsAllFittingItemsBeyondBatchLimit(t *testing.T) {
	t.Parallel()

	w := fallbackWorld(t)
	ctx := t.Context()

	w.tasks(NewTask{Ref: "batch-fit", Profile: "writer", Spec: "do batch fit"})
	first := w.dispatchOf(w.schedule().Created[0])
	call1 := w.begin(first.ID)

	var firstItems []Item
	for i := range 101 {
		firstItems = append(firstItems,
			Item{Seq: int64(2*i + 1), Kind: ItemMessage, Text: fmt.Sprintf("d1-m%03d", i)},
			Item{Seq: int64(2*i + 2), Kind: ItemNotice, Text: fmt.Sprintf("d1-n%03d", i)},
		)
	}

	_, err := w.s.AddItems(ctx, first.NodeID, first.ID, firstItems)
	require.NoError(t, err)

	resets1 := w.clock.Now().Add(time.Hour)
	w.gatewayCooling("/v1/messages", first.Model, resets1)
	require.NoError(t, w.finish(call1, Outcome{Class: FailureRateLimited, ResetsAt: &resets1}))

	second := w.dispatchOf(w.schedule().Created[0])
	call2 := w.begin(second.ID)

	var secondItems []Item
	for i := range 101 {
		secondItems = append(secondItems,
			Item{Seq: int64(2*i + 1), Kind: ItemMessage, Text: fmt.Sprintf("d2-m%03d", i)},
			Item{Seq: int64(2*i + 2), Kind: ItemNotice, Text: fmt.Sprintf("d2-n%03d", i)},
		)
	}

	_, err = w.s.AddItems(ctx, second.NodeID, second.ID, secondItems)
	require.NoError(t, err)

	w.advance(2 * time.Hour)
	w.alive(w.node)

	resets2 := w.clock.Now().Add(time.Hour)
	w.gatewayCooling("/v1/messages", second.Model, resets2)
	require.NoError(t, w.finish(call2, Outcome{Class: FailureRateLimited, ResetsAt: &resets2}))

	third := w.dispatchOf(w.schedule().Created[0])
	spec := w.offerOf(third.ID).Spec

	assert.Contains(t, spec, "[1] worker: d1-m000")
	assert.Contains(t, spec, "[2] notice: d1-n000")
	assert.Contains(t, spec, "[201] worker: d2-m100")
	assert.Contains(t, spec, "[202] notice: d2-n100")
	assert.NotContains(t, spec, "Left out to fit:")
}

type queryCaptureDBTX struct {
	db      store.DBTX
	queries []string
}

func (c *queryCaptureDBTX) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return c.db.ExecContext(ctx, query, args...)
}

func (c *queryCaptureDBTX) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	return c.db.PrepareContext(ctx, query)
}

func (c *queryCaptureDBTX) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	c.queries = append(c.queries, query)

	return c.db.QueryContext(ctx, query, args...)
}

func (c *queryCaptureDBTX) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	c.queries = append(c.queries, query)

	return c.db.QueryRowContext(ctx, query, args...)
}

// Scenario (issue #2819 review): LatestEarlierFileChange must not use a correlated subquery over dispatch_items per
// failed file-changing tool call (which is O(N^2) on Dispatches with many failed Edits) while still ignoring failed
// calls only within the same Dispatch.
func TestLatestEarlierFileChangeAvoidsCorrelatedScan(t *testing.T) {
	t.Parallel()

	w := fallbackWorld(t)
	ctx := t.Context()

	w.tasks(NewTask{Ref: "failed-edits", Profile: "writer", Spec: "do failed edits"})
	first := w.dispatchOf(w.schedule().Created[0])
	call1 := w.begin(first.ID)

	items1 := make([]Item, 0, 200)
	for i := range 100 {
		cid := fmt.Sprintf("e-%d", i)
		items1 = append(items1,
			Item{Seq: int64(2*i + 1), Kind: ItemToolCall, CallID: cid, Tool: "Edit", Input: json.RawMessage(`{"path":"a.go"}`)},
			Item{Seq: int64(2*i + 2), Kind: ItemToolResult, CallID: cid, Failed: true, Text: "old_string not found"},
		)
	}

	_, err := w.s.AddItems(ctx, first.NodeID, first.ID, items1)
	require.NoError(t, err)

	resets1 := w.clock.Now().Add(time.Hour)
	w.gatewayCooling("/v1/messages", first.Model, resets1)
	require.NoError(t, w.finish(call1, Outcome{Class: FailureRateLimited, ResetsAt: &resets1}))

	w.advance(time.Minute)
	w.alive(w.node)
	second := w.dispatchOf(w.schedule().Created[0])

	capDB := &queryCaptureDBTX{db: w.db}
	_, err = store.New(capDB).LatestEarlierFileChange(ctx, second.ID)
	require.ErrorIs(t, err, sql.ErrNoRows)
	require.Len(t, capDB.queries, 1)

	rows, err := w.db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+capDB.queries[0], second.ID)
	require.NoError(t, err)
	defer func() { assert.NoError(t, rows.Close()) }()

	var plan []string
	for rows.Next() {
		var (
			id, parent, notused int
			detail              string
		)
		require.NoError(t, rows.Scan(&id, &parent, &notused, &detail))
		plan = append(plan, detail)
	}
	require.NoError(t, rows.Err())

	planText := strings.Join(plan, "\n")
	assert.NotContains(t, planText, "CORRELATED SCALAR SUBQUERY",
		"LatestEarlierFileChange should avoid per-call correlated scans:\n%s", planText)

	// A successful Edit in an earlier Dispatch with the same call_id as a failed Edit in a different Dispatch is kept.
	call2 := w.begin(second.ID)
	_, err = w.s.AddItems(ctx, second.NodeID, second.ID, []Item{
		{Seq: 1, Kind: ItemToolCall, CallID: "e-0", Tool: "Edit", Input: json.RawMessage(`{"path":"b.go"}`)},
		{Seq: 2, Kind: ItemToolResult, CallID: "e-0", Failed: false, Text: "ok"},
	})
	require.NoError(t, err)

	w.advance(2 * time.Hour)
	w.alive(w.node)

	resets2 := w.clock.Now().Add(time.Hour)
	w.gatewayCooling("/v1/messages", second.Model, resets2)
	require.NoError(t, w.finish(call2, Outcome{Class: FailureRateLimited, ResetsAt: &resets2}))

	third := w.dispatchOf(w.schedule().Created[0])
	got, err := store.New(w.db).LatestEarlierFileChange(ctx, third.ID)
	require.NoError(t, err)
	assert.Equal(t, second.ID, got.DispatchID)
	assert.Equal(t, int64(1), got.Seq)
}
