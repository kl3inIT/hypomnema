package orchestration

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// The parts of issue #3023 behind the scenarios of webpush/blocked_test.go: what the scheduler notes of a Task on a
// chain, what the reads of a pull request keep, and what the watcher's minute costs.

const (
	codexSol  = "codex-subscription/gpt-6.2-sol"
	claudeOps = "claude-subscription/claude-opus-5-5"
)

// watched is a role world whose watcher has run, so that the scheduler notes what waits.
func watched(t *testing.T) *world {
	t.Helper()

	w := roleWorld(t)
	require.NoError(t, w.s.TellBlocked(t.Context()))
	w.advance(2 * time.Minute)
	w.alive(w.node)

	return w
}

// minutes runs the scheduler and the watcher once a minute.
func (w *world) minutes(n int) {
	w.t.Helper()

	for range n {
		w.advance(time.Minute)
		w.alive(w.node)
		w.schedule()
		require.NoError(w.t, w.s.TellBlocked(w.t.Context()))
	}
}

func (w *world) blockedPushes() []PushNotice {
	w.t.Helper()

	notices, err := w.s.QueuedPushes(w.t.Context(), 50)
	require.NoError(w.t, err)

	var out []PushNotice

	for _, n := range notices {
		if n.Kind == PushBlocked {
			out = append(out, n)
		}
	}

	return out
}

// Scenario: the first entry of a Task's chain rests and the next one takes it: nothing is told of. Once every entry
// rests, and has for the wait, it is.
func TestOnlyAChainWithNoEntryLeftIsBlocked(t *testing.T) {
	t.Parallel()

	w := watched(t)
	w.gatewayCooling("/v1/responses", codexSol, t0.Add(10*time.Hour))
	w.tasks(NewTask{Ref: "goes on", Kind: "narrow", Spec: "work"})
	w.minutes(10)
	require.Empty(t, w.blockedPushes())
	assert.Zero(t, w.count(`SELECT count(*) FROM push_blocks`))

	w.gatewayCooling("/v1/messages", claudeOps, t0.Add(10*time.Hour))
	w.tasks(NewTask{Ref: "waits", Kind: "narrow", Spec: "Write the docs"})
	w.minutes(5)
	require.Empty(t, w.blockedPushes())
	w.minutes(2)
	told := w.blockedPushes()
	require.Len(t, told, 1)
	assert.True(t, told[0].Waiting)
	assert.Contains(t, told[0].Body, "“Write the docs”: every account it may use rests")
}

// Scenario: a worker meets a limit the gateway knows no reset of, and the Task is retried a minute later: not blocked.
func TestARetriedRateLimitIsNotBlocked(t *testing.T) {
	t.Parallel()

	w := watched(t)
	w.gatewayCooling("/v1/messages", claudeOps, t0.Add(10*time.Hour))
	w.tasks(NewTask{Ref: "retried", Kind: "narrow", Spec: "work"})
	created := w.schedule().Created
	require.Len(t, created, 1)
	require.NoError(t, w.finish(w.begin(created[0]), Outcome{Class: FailureRateLimited}))
	w.minutes(20)
	assert.Empty(t, w.blockedPushes())
}

// Scenario: a Task told of because every account rests starts when one is free, and the vendor refuses it at once: the
// same block.
func TestAStartTheVendorRefusesIsTheSameBlock(t *testing.T) {
	t.Parallel()

	w := watched(t)
	w.gatewayCooling("/v1/responses", codexSol, t0.Add(10*time.Hour))
	w.gatewayCooling("/v1/messages", claudeOps, t0.Add(10*time.Hour))
	w.tasks(NewTask{Ref: "refused", Kind: "narrow", Spec: "work"})
	w.minutes(7)
	told := w.blockedPushes()
	require.Len(t, told, 1)
	require.NoError(t, w.s.PushSent(t.Context(), told[0].Seq))

	w.exec(`DELETE FROM gateway_model_cooling WHERE route = '/v1/messages'`)
	w.advance(time.Minute)
	w.alive(w.node)
	created := w.schedule().Created
	require.Len(t, created, 1)
	started := w.begin(created[0])
	w.gatewayCooling("/v1/messages", claudeOps, t0.Add(10*time.Hour))
	require.NoError(t, w.finish(started, Outcome{Class: FailureRateLimited}))
	w.minutes(30)
	assert.Empty(t, w.blockedPushes())
	assert.Equal(t, 1, w.count(`SELECT count(*) FROM push_blocks WHERE cleared_at IS NULL AND told_at > 0`))
}

// Scenario: the rest runs out while no slot is free, another worker meets the limit first, and the accounts rest again.
// The Task told of never started: still the same block.
func TestARestThatStartsAgainIsTheSameBlock(t *testing.T) {
	t.Parallel()

	w := watched(t)
	w.tasks(NewTask{Ref: "runs", Kind: "narrow", Spec: "work"})
	created := w.schedule().Created
	require.Len(t, created, 1)
	w.begin(created[0])

	w.gatewayCooling("/v1/responses", codexSol, t0.Add(10*time.Hour))
	w.gatewayCooling("/v1/messages", claudeOps, t0.Add(10*time.Hour))
	w.tasks(NewTask{Ref: "waits", Kind: "narrow", Spec: "work"})
	w.minutes(7)
	told := w.blockedPushes()
	require.Len(t, told, 1)
	require.NoError(t, w.s.PushSent(t.Context(), told[0].Seq))

	w.exec(`DELETE FROM gateway_model_cooling`)
	w.exec(`UPDATE nodes SET max_dispatches = 1`)
	w.minutes(2)
	require.Equal(t, 1, w.count(`SELECT count(*) FROM push_blocks WHERE cleared_at IS NOT NULL`))
	w.gatewayCooling("/v1/responses", codexSol, t0.Add(10*time.Hour))
	w.gatewayCooling("/v1/messages", claudeOps, t0.Add(10*time.Hour))
	w.minutes(30)
	assert.Empty(t, w.blockedPushes())
}

func TestAnEntryThatOnlyWaitsForRoomKeepsATaskFromBeingBlocked(t *testing.T) {
	t.Parallel()

	for line, free := range map[string]bool{
		"a/b" + waitsForFirstAnswer:                               true,
		"a/b" + nothingFits:                                       true,
		"a/b" + nothingFits + " (" + ReasonNodesFull + ")":        true,
		"a/b" + nothingFits + " (" + ReasonLargeNodesFull + ")":   true,
		"a/b" + nothingFits + " (" + ReasonNodesBusy + ")":        true,
		"a/b" + nothingFits + " (named_node_offline:mac)":         true,
		"a/b" + nothingFits + " (nodes_low_disk)":                 false,
		"a/b" + nothingFits + " (" + ReasonNoNode + ")":           false,
		"a/b" + nothingFits + " (" + ReasonNoAccount + ")":        false,
		"a/b: no account free until 2026-12-28T10:00:00Z":         false,
		"a/b: skipped, its vendor refused this Task":              false,
		"codex/x: tried again at 2026-12-28T10:00:00Z":            false,
		"role entry unavailable: x/y: provider x is switched off": false,
	} {
		assert.Equal(t, free, entryFreesByItself(line), line)
	}
}

// Scenario: a notice is dropped because its block had ended just then; the block comes back and is told of.
func TestADroppedNoticeIsNotCountedAsTold(t *testing.T) {
	t.Parallel()

	w := watched(t)
	ctx := t.Context()
	task := w.tasks(NewTask{Ref: "stalls", Kind: "narrow", Spec: "work"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	w.begin(created[0])
	stalled := w.clock.now
	w.exec(`UPDATE dispatches SET stalled_at = ?`, stalled.UnixMilli())
	w.advance(61 * time.Minute)
	require.NoError(t, w.s.TellBlocked(ctx))
	told := w.blockedPushes()
	require.Len(t, told, 1)
	require.NoError(t, w.s.PushDropped(ctx, told[0].Seq))
	require.Empty(t, w.blockedPushes())
	require.NoError(t, w.s.TellBlocked(ctx))
	require.Len(t, w.blockedPushes(), 1)

	require.NoError(t, w.s.PushSent(ctx, w.blockedPushes()[0].Seq))
	require.NoError(t, w.s.TellBlocked(ctx))
	assert.Empty(t, w.blockedPushes(), "sent once")
	assert.Equal(t, "/team?task="+task.ID, told[0].Path, "a Run without a chat opens the Task")
}

// Scenario: a work chat fails, whose failure goes to the Bot that asked, and a compaction the owner asked for fails in
// front of him: neither chat is blocked.
func TestAWorkChatAndAnAskedCompactionAreNotBlocked(t *testing.T) {
	t.Parallel()

	w := watched(t)
	ctx := t.Context()

	for _, text := range []string{"Model call failed: 500", ChatCompactFailedPrefix + "no model"} {
		chat, err := w.s.CreateChat(ctx, "", "Chat")
		require.NoError(t, err)

		if text != ChatCompactFailedPrefix+"no model" {
			w.exec(`UPDATE chats SET consult = 1 WHERE id = ?`, chat.ID)
		}

		_, err = w.s.AddChatMessages(ctx, chat.ID, NewChatMessage{Role: ChatSystem, Kind: ChatFailed, Text: text})
		require.NoError(t, err)
	}

	w.advance(time.Hour)
	require.NoError(t, w.s.TellBlocked(ctx))
	assert.Empty(t, w.blockedPushes())
}

// Scenario: the reads of a pull request keep since when its head is what it is and its checks pass without a break; a
// webhook that says only a state changes neither, and a row from before these columns that passed counts as old.
func TestAPullRequestKeepsSinceWhenItIsGreen(t *testing.T) {
	t.Parallel()

	w := newReviewWorld(t)
	ctx := t.Context()
	author := w.author("narrow", "Fix it")

	var dispatch string
	require.NoError(t, w.db.QueryRowContext(ctx, `SELECT id FROM dispatches WHERE task_id = ?`, author.ID).Scan(&dispatch))

	read := func(at int64, checks, head string) (int64, int64) {
		t.Helper()

		q := store.New(w.db)
		require.NoError(t, recordPullRequestStateTx(ctx, q, at, w.run.ID, author.ID, dispatch, startedPR, "open", checks, "",
			head))

		row, err := q.PullRequestLookupAt(ctx, store.PullRequestLookupAtParams{DispatchID: dispatch, Url: startedPR})
		require.NoError(t, err)

		return row.HeadAt.Int64, row.GreenAt.Int64
	}

	for _, step := range []struct {
		at              int64
		checks, head    string
		headAt, greenAt int64
	}{
		{10, "pending", firstHead, 10, 0},
		{20, "passing", firstHead, 10, 20},
		{30, "passing", firstHead, 10, 20},
		{40, "", "", 10, 20},
		{50, "pending", firstHead, 10, 0},
		{60, "passing", firstHead, 10, 60},
		{70, "passing", secondHead, 70, 70},
		{80, "", firstHead, 80, 0},
	} {
		headAt, greenAt := read(step.at, step.checks, step.head)
		assert.Equal(t, step.headAt, headAt, "head at %d", step.at)
		assert.Equal(t, step.greenAt, greenAt, "green at %d", step.at)
	}

	w.exec(`UPDATE pull_request_lookups SET head = '', head_at = NULL, green_at = NULL, checks = 'passing', since = 5`)

	_, greenAt := read(90, "passing", firstHead)
	assert.Equal(t, int64(5), greenAt)
}

// Scenario: the migration keeps the pushes queued by the version before it, and goes back.
func TestThePushBlockedMigrationKeepsTheQueue(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	version := migrationVersion(t, "_push_blocked.sql")
	db, migrations := databaseAt(t, version-1)

	_, err := db.ExecContext(ctx,
		`INSERT INTO push_outbox (seq, kind, item_id, created_at) VALUES (7, 'todo', 'tdo_1', 1)`)
	require.NoError(t, err)
	_, err = migrations.UpTo(ctx, version)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO push_outbox (kind, item_id, created_at) VALUES ('blocked', 'turn:cht_1', 2)`)
	require.NoError(t, err)

	queued, err := store.New(db).ListPushOutbox(ctx, 10)
	require.NoError(t, err)
	assert.Equal(t, []store.PushOutbox{
		{Seq: 7, Kind: "todo", ItemID: "tdo_1", CreatedAt: 1}, {Seq: 8, Kind: "blocked", ItemID: "turn:cht_1", CreatedAt: 2},
	}, queued)

	_, err = migrations.DownTo(ctx, version-1)
	require.NoError(t, err)
	queued, err = store.New(db).ListPushOutbox(ctx, 10)
	require.NoError(t, err)
	assert.Len(t, queued, 1)
}

// Scenario: the watcher reads every minute. It reads no whole table of messages, Dispatches, Tasks or lookups.
func TestTheWatcherReadsByIndexes(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openMigrated(t)
	rec := &queryRecorder{DB: db}
	q := store.New(rec)

	for _, tc := range []struct {
		name string
		read func() error
		uses []string
	}{
		{"FailedTurns", func() error { _, err := q.FailedTurns(ctx, store.FailedTurnsParams{Since: 1}); return err },
			[]string{"SEARCH f USING INDEX chat_messages_failed (created_at>?)", "SEARCH b USING", "SEARCH n USING"}},
		{"StalledTasks", func() error { _, err := q.StalledTasks(ctx); return err },
			[]string{"SEARCH d USING INDEX dispatches_status (status=?)"}},
		{"OpenRunPullRequests", func() error { _, err := q.OpenRunPullRequests(ctx); return err },
			[]string{"SEARCH t USING INDEX tasks_run_status (run_id=?)",
				"SEARCH d USING INDEX dispatches_task_created (task_id=?)",
				"SEARCH l USING", "SEARCH n USING INDEX pull_request_lookups_url (url=?)"}},
		{"PushBlockTasks", func() error { _, err := q.PushBlockTasks(ctx); return err },
			[]string{"SEARCH b USING", "SEARCH t USING"}},
		{"PushSettings", func() error { _, err := q.PushSettings(ctx); return err },
			[]string{"SEARCH push_settings USING INTEGER PRIMARY KEY (rowid=?)"}},
		// What was told of, a handful of rows: all of them, by the key.
		{"ListPushBlocks", func() error { _, err := q.ListPushBlocks(ctx); return err },
			[]string{"SCAN push_blocks USING INDEX sqlite_autoindex_push_blocks_1"}},
		{"Waits", func() error { _, err := q.Waits(ctx); return err }, []string{"SCAN todos USING INDEX todos_wait"}},
		// The rest is read only for a pull request found incorrect an hour ago.
		{"ReviewerTasksOfOpenRuns", func() error { _, err := q.ReviewerTasksOfOpenRuns(ctx); return err },
			[]string{"SEARCH t USING INDEX tasks_run_status (run_id=?)"}},
		{"TasksPushingToOfOpenRuns", func() error {
			_, err := q.TasksPushingToOfOpenRuns(ctx, store.TasksPushingToOfOpenRunsParams{
				RepoHost: "h", Repo: "r", Branch: "b",
			})
			return err
		}, []string{"SEARCH t USING INDEX tasks_run_status (run_id=?)"}},
		{"OpenReviewStallTodosOfRequest", func() error {
			_, err := q.OpenReviewStallTodosOfRequest(ctx, "x")
			return err
		}, []string{"SEARCH s USING", "SEARCH t USING"}},
		{"LatestRunTaskEvent", func() error { _, err := q.LatestRunTaskEvent(ctx, nullString("x")); return err },
			[]string{"SEARCH e USING INDEX"}},
		{"LastDispatchOfTask", func() error {
			if _, err := q.LastDispatchOfTask(ctx, "x"); !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			return nil
		}, []string{"USING INDEX dispatches_task"}},
		{"ListReviewVerdicts", func() error { _, err := q.ListReviewVerdicts(ctx, "x"); return err },
			[]string{"SEARCH v USING INDEX review_verdicts_pull_request (pull_request=?)"}},
	} {
		require.NoError(t, tc.read())
		plan := queryPlan(ctx, t, db, rec.query, rec.args...)
		t.Logf("%s\n%s", tc.name, plan)

		for _, use := range tc.uses {
			assert.Contains(t, plan, use, tc.name)
		}

		for _, scan := range []string{
			"SCAN f\n", "SCAN d\n", "SCAN t\n", "SCAN l\n", "SCAN n\n", "SCAN m\n", "SCAN c\n",
			"SCAN e\n", "SCAN dispatches\n",
		} {
			assert.NotContains(t, plan+"\n", scan, tc.name)
		}
	}
}
