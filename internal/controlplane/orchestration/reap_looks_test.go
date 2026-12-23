package orchestration

import (
	"database/sql"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// statementLog keeps the statements a Service runs and when each began.
type statementLog struct {
	mu      sync.Mutex
	queries []string
	begun   []time.Time
}

func (l *statementLog) add(query string) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.queries = append(l.queries, query)
	// A write transaction reads this once after its BEGIN and once before its COMMIT (storeutil.WriteTx).
	if query == "SELECT total_changes()" {
		l.begun = append(l.begun, time.Now())
	}
}

// writes is when each write transaction that was committed began.
func (l *statementLog) writes() []time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()

	var out []time.Time
	for i := 0; i+1 < len(l.begun); i += 2 {
		out = append(out, l.begun[i])
	}

	return out
}

func (l *statementLog) reset() {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.queries, l.begun = nil, nil
}

// observed is a second Service over the world's database and clock, with the log of its statements.
func (w *world) observed() (*Service, *statementLog) {
	w.t.Helper()

	var path string
	require.NoError(w.t, w.db.QueryRowContext(w.t.Context(),
		"SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&path))

	log := &statementLog{}
	db, err := sqlitetest.OpenObserved(w.t.Context(), sqlite.Config{Path: path}, log.add)
	require.NoError(w.t, err)
	w.t.Cleanup(func() { _ = db.Close() })
	log.reset()

	n := 0
	s := New(db, w.clock, func(prefix string) string {
		n++

		return fmt.Sprintf("%s_observed_%04d", prefix, n)
	})
	// As in newTestService: the pauses of Housekeep must not be random.
	s.random = w.s.random

	return s, log
}

func (w *world) exec(query string, args ...any) sql.Result {
	w.t.Helper()

	res, err := w.db.ExecContext(w.t.Context(), query, args...)
	require.NoError(w.t, err)

	return res
}

// Each urgent look of the reaper finds its own work with nothing else due, and Reap opens its transaction for it; with
// nothing due it opens none (issue #2921).
func TestEachUrgentLookAloneMakesReapWrite(t *testing.T) {
	t.Parallel()

	ago := func(w *world, d time.Duration) int64 { return w.clock.now.Add(-d).UnixMilli() }
	set := func(assignments string, args ...any) func(*world, Dispatch) {
		return func(w *world, d Dispatch) {
			w.exec("UPDATE dispatches SET "+assignments+" WHERE id = '"+d.ID+"'", args...)
		}
	}
	now := t0.UnixMilli()
	before := func(d time.Duration) int64 { return now - d.Milliseconds() }
	question := func(w *world, d Dispatch, to Addressee, created int64, remindAt any) {
		w.exec(`INSERT INTO questions (id, dispatch_id, task_id, run_id, mode, addressed_to, text, options, status,
			remind_at, created_at, updated_at) VALUES ('q_1', ?, ?, ?, 'wait', ?, 'Which?', '[]', 'open', ?, ?, ?)`,
			d.ID, d.TaskID, w.run.ID, string(to), remindAt, created, created)
	}

	for name, due := range map[string]func(*world, Dispatch){
		"queued too long": set("status = 'queued', created_at = ?", before(QueueTimeout)),
		"lease ended":     set("lease_expires_at = ?", now),
		"stop not confirmed": set("status = 'stopping', stop_acked_at = ?",
			before(StopTimeout)),
		"unknown too long": set("status = 'unknown', unknown_cause = 'lease_lost', updated_at = ?",
			before(UnknownTimeout)),
		"no progress": set("stalled_at = 1, progress_at = ?", before(ZombieNoProgressAfter)),
		"silent since its start": set(`stalled_at = 1, chain_entry = 1, started_at = ?1, progress_at = ?1,
			role_chain = '[{"runtime":"claude","provider":"model-gateway","model":"claude-opus-5-5"}]'`,
			before(WorkerErrorFirstProgress)),
		"stalled": set("progress_at = ?", before(StallAfter)),
		"overrun": set("started_at = ?", before(MaxDuration)),
		"the owner's reminder": func(w *world, d Dispatch) {
			question(w, d, AddressOwner, now, now)
		},
		"the coordinator's first reminder": func(w *world, d Dispatch) {
			question(w, d, AddressCoordinator, ago(w, CoordinatorQuestionWait), nil)
			w.exec("UPDATE runs SET status = 'canceled'") // no Inbox item is due
		},
		"the coordinator's question goes to the owner": func(w *world, d Dispatch) {
			question(w, d, AddressCoordinator, now, nil)
			w.exec("INSERT INTO question_reminders (question_id, at) VALUES ('q_1', ?)", ago(w, CoordinatorQuestionWait))
		},
		"a question's Inbox item": func(w *world, d Dispatch) {
			question(w, d, AddressCoordinator, ago(w, QuestionInboxAfter), nil)
		},
		"the Inbox item of a closed question": func(w *world, d Dispatch) {
			question(w, d, AddressCoordinator, ago(w, QuestionInboxAfter), nil)
			w.reap()
			w.exec("UPDATE questions SET status = 'canceled', cancel_reason = 'superseded'")
		},
		"an account's ended cooldown": func(w *world, _ Dispatch) {
			require.NoError(w.t, w.s.CoolAccount(w.t.Context(), "codex", "acc_1", w.clock.now, CoolingUsageLimit, "used up"))
		},
		"a group's ended cooldown": func(w *world, _ Dispatch) {
			w.exec(`INSERT INTO account_group_cooldowns (runtime, account_ref, quota_group, until, code, reason)
				VALUES ('antigravity', 'acc_1', 'gemini', ?, 'usage_limit', 'used up')`, now)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			d, _ := w.start(w.tasks(NewTask{Ref: "a", Profile: "implementer", Spec: "a"})[0].ID)
			// Its first progress came after its start, so that only the look under test is due.
			w.exec("UPDATE dispatches SET started_at = started_at - 1, lease_expires_at = ?",
				w.clock.now.Add(time.Hour).UnixMilli())

			s, log := w.observed()
			_, err := s.Reap(t.Context())
			require.NoError(t, err)
			require.Empty(t, log.writes(), "nothing is due")

			due(w, d)

			_, err = s.Reap(t.Context())
			require.NoError(t, err)
			assert.Len(t, log.writes(), 1)
		})
	}
}

// The reaper drops an ended cooldown at its own pace, which is what makes ending that rest by hand say it changed: the
// owner's button reads the cooldown, asks the vendor, and only then ends it (issue #2921).
func TestReapMakesAnEndedCooldownChanged(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	require.NoError(t, w.s.CoolAccount(ctx, "codex", codexRef, w.clock.now.Add(time.Minute), CoolingUsageLimit, "used up"))

	seen, cooling, err := w.s.AccountCooldown(ctx, "codex", codexRef)
	require.NoError(t, err)
	require.True(t, cooling)

	w.advance(time.Minute)
	w.reap()

	_, err = w.s.EndUsageCooldown(ctx, seen, servesCodex)
	require.ErrorIs(t, err, ErrCooldownChanged)
}
