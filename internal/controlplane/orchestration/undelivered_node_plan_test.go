package orchestration

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// Scenario: issue #2921. A node is sent the steer messages that wait for its running Dispatches, oldest first, and
// none for a Dispatch in any other state or on another node, whatever status the message still has.
func TestUndeliveredMessagesOfNodeAreThoseOfItsRunningDispatches(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	other := w.addNode("node_b", 4, "claude")
	tasks := w.tasks(
		NewTask{Ref: "a", Profile: "implementer", Spec: "a"},
		NewTask{Ref: "b", Profile: "implementer", Spec: "b"},
		NewTask{Ref: "c", Profile: "implementer", Spec: "c"},
		NewTask{Ref: "d", Profile: "implementer", Spec: "d"},
		NewTask{Ref: "e", Profile: "implementer", Spec: "e"},
	)

	first, _ := w.start(tasks[0].ID)
	second, _ := w.start(tasks[1].ID)
	starting := w.dispatch(tasks[2].ID)
	w.accept(starting)
	settled, settledCall := w.start(tasks[3].ID)
	require.NoError(t, w.finish(settledCall, success("done")))

	elsewhere := w.dispatch(tasks[4].ID)
	_, err := w.db.ExecContext(t.Context(), `UPDATE dispatches SET node_id = ?, status = 'running' WHERE id = ?`,
		other.ID, elsewhere.ID)
	require.NoError(t, err)

	messages := []struct {
		id, task, mode, status string
		dispatch               any
	}{
		{id: "m1", task: tasks[1].ID, dispatch: second.ID, mode: "auto", status: "pending"},
		{id: "m2", task: tasks[0].ID, dispatch: first.ID, mode: "steer", status: "sent"},
		{id: "m3", task: tasks[1].ID, dispatch: second.ID, mode: "steer", status: "pending"},
		{id: "no_acked", task: tasks[0].ID, dispatch: first.ID, mode: "auto", status: "acked"},
		{id: "no_follow_up", task: tasks[0].ID, dispatch: first.ID, mode: "follow_up", status: "pending"},
		{id: "no_starting", task: tasks[2].ID, dispatch: starting.ID, mode: "auto", status: "pending"},
		{id: "no_settled", task: tasks[3].ID, dispatch: settled.ID, mode: "auto", status: "pending"},
		{id: "no_elsewhere", task: tasks[4].ID, dispatch: elsewhere.ID, mode: "auto", status: "pending"},
		{id: "no_dispatch", task: tasks[0].ID, mode: "auto", status: "pending"},
	}
	for _, m := range messages {
		_, err := w.db.ExecContext(t.Context(), `INSERT INTO dispatch_messages
			(msg_id, task_id, dispatch_id, sender_kind, body, mode, status, created_at)
			VALUES (?, ?, ?, 'owner', 'x', ?, ?, 1)`, m.id, m.task, m.dispatch, m.mode, m.status)
		require.NoError(t, err)
	}

	pending, err := w.s.NodePending(t.Context(), w.node.ID)
	require.NoError(t, err)

	got := make([]string, 0, len(pending.Messages))
	for _, m := range pending.Messages {
		got = append(got, m.ID)
	}

	assert.Equal(t, []string{"m1", "m2", "m3"}, got)
}

// Scenario: issue #2921. Every wake asks this for each connected node. Reading it through every Dispatch the node
// ever had read megabytes a time; it starts from the running Dispatches.
func TestUndeliveredMessagesOfNodeStartFromRunningDispatches(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openMigrated(t)

	recorder := &queryRecorder{DB: db}
	_, err := store.New(recorder).ListUndeliveredMessagesOfNode(ctx, "nod_a")
	require.NoError(t, err)

	plan := queryPlan(ctx, t, db, recorder.query, recorder.args...)
	assert.Contains(t, plan, "SEARCH d USING INDEX dispatches_status (status=?)", plan)
	assert.Contains(t, plan, "SEARCH m USING INDEX dispatch_messages_dispatch_pending (dispatch_id=?)", plan)
	assert.NotContains(t, plan, "dispatches_node_created", plan)
}
