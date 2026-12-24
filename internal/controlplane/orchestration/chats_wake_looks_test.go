package orchestration

import (
	"database/sql"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// chatWithRun is a new chat and a Task of its Run.
func (w *world) chatWithRun(title string) (Chat, Run, Task) {
	w.t.Helper()

	chat, err := w.s.CreateChat(w.t.Context(), "", title)
	require.NoError(w.t, err)
	w.run, err = w.s.CreateRun(w.t.Context(), NewRun{Objective: title, CreatedBy: "pi", ChatID: chat.ID})
	require.NoError(w.t, err)

	return chat, w.run, w.tasks(NewTask{Ref: title, Spec: title})[0]
}

func (w *world) event(run Run, task Task, kind EventKind, payload string) {
	w.t.Helper()

	w.exec("INSERT INTO events (kind, run_id, task_id, payload, created_at) VALUES (?, ?, ?, ?, ?)",
		string(kind), run.ID, task.ID, payload, w.clock.now.UnixMilli())
}

// WakeChats takes the writer only for a chat with a wake-up to add (issue #2921).
func TestWakeChatsWritesOnlyForAChatWithANewEvent(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	_, woken, wokenTask := w.chatWithRun("woken")
	chat, run, task := w.chatWithRun("quiet")
	w.chatWithRun("without events")

	w.event(woken, wokenTask, EventTaskStatus, `{"to":"failed"}`)
	added, err := w.s.WakeChats(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, added)

	// Events that ask nothing of a coordinator: wakeText answers "" for each.
	w.event(run, task, EventTaskStatus, `{"to":"running"}`)
	w.event(run, task, EventTaskStatus, `{"to":"succeeded","review_status_pending":true}`)
	w.event(run, task, EventQuestionOpened, `{"addressed_to":"owner"}`)

	s, log := w.observed()

	added, err = s.WakeChats(t.Context())
	require.NoError(t, err)
	assert.Zero(t, added)
	assert.Empty(t, log.writes(), "nothing is new")

	w.event(run, task, EventTaskStatus, `{"to":"blocked"}`)
	log.reset()

	added, err = s.WakeChats(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 1, added)
	assert.Len(t, log.writes(), 1, "one chat has a new event")

	wakes, err := w.s.Undelivered(t.Context(), chat.ID)
	require.NoError(t, err)
	assert.Len(t, wakes, 1)
}

// Two callers that both saw an event before either wrote add one wake-up (issue #2921).
func TestWakeChatsCalledTwiceAtOnceWakesOnce(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	chat, run, task := w.chatWithRun("raced")
	w.event(run, task, EventTaskStatus, `{"to":"failed"}`)

	var path string
	require.NoError(t, w.db.QueryRowContext(t.Context(),
		"SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&path))

	var looked sync.WaitGroup

	looked.Add(2)

	// Each caller's read pool holds what it read until the other has read too, so neither has written by then.
	reader := func() *sql.DB {
		var once sync.Once

		db, err := sqlitetest.OpenObservedRows(t.Context(), sqlite.Config{Path: path}, func(query string) {
			if strings.Contains(query, "name: ChatRunEvents ") {
				once.Do(func() {
					looked.Done()
					looked.Wait()
				})
			}
		})
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		return db
	}

	var (
		callers sync.WaitGroup
		added   [2]int
		errs    [2]error
	)

	for i := range added {
		s := New(w.db, w.clock, w.s.newID, WithReadDB(reader()))

		callers.Go(func() { added[i], errs[i] = s.WakeChats(t.Context()) })
	}

	callers.Wait()

	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	assert.Equal(t, 1, added[0]+added[1])

	wakes, err := w.s.Undelivered(t.Context(), chat.ID)
	require.NoError(t, err)
	assert.Len(t, wakes, 1)
}
