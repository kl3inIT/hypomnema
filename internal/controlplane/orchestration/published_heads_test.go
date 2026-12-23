package orchestration

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPublishedHeadsRequireTheDispatchNodeAndEpoch(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()
	run, err := w.s.CreateRun(ctx, NewRun{Objective: "implementation", Repo: "owner/repo", CreatedBy: "owner"})
	require.NoError(t, err)
	otherRun := w.run
	w.run = run
	task := w.tasks(NewTask{Ref: "impl", Profile: "implementer", Spec: "implement"})[0]
	head := PublishedHead{Branch: "hyp/" + task.ID, SHA: "0123456789012345678901234567890123456789"}
	d := w.dispatch(task.ID)
	call := w.accept(d)
	require.ErrorIs(t, w.s.RecordPublishedHead(ctx, w.again(call), head), ErrConflict)
	require.NoError(t, w.s.ReportStarted(ctx, w.again(call), "pid:1", "sess_1"))
	wrongNode := w.again(call)
	wrongNode.NodeID = "another_node"
	require.ErrorIs(t, w.s.RecordPublishedHead(ctx, wrongNode, head), ErrConflict)
	stale := w.again(call)
	stale.Epoch--
	require.ErrorIs(t, w.s.RecordPublishedHead(ctx, stale, head), ErrConflict)
	wrongBranch := PublishedHead{Branch: "hyp/other", SHA: head.SHA}
	require.ErrorIs(t, w.s.RecordPublishedHead(ctx, w.again(call), wrongBranch), ErrConflict)
	require.ErrorIs(t, w.s.RecordEffect(ctx, w.again(call), Effect{
		Seq: 1, Kind: "git_push", Phase: EffectDone, Ref: head.Branch, Payload: head.SHA,
	}), ErrInvalid)
	before, err := w.s.ListPublishedHeads(ctx, run.ID)
	require.NoError(t, err)
	assert.Empty(t, before)

	require.NoError(t, w.s.RecordPublishedHead(ctx, w.again(call), head))
	require.NoError(t, w.s.RecordPublishedHead(ctx, w.again(call), head))
	saved, err := w.s.ListPublishedHeads(ctx, run.ID)
	require.NoError(t, err)
	assert.Equal(t, []PublishedHead{head}, saved)
	effects, err := w.s.ListEffects(ctx, d.ID)
	require.NoError(t, err)
	assert.Len(t, effects, 1)
	other, err := w.s.ListPublishedHeads(ctx, otherRun.ID)
	require.NoError(t, err)
	assert.Empty(t, other)
}

// publishedBodies are the sha256 of the pull request bodies recorded for a Dispatch, oldest first.
func (w *world) publishedBodies(dispatchID string) []string {
	w.t.Helper()

	effects, err := w.s.ListEffects(w.t.Context(), dispatchID)
	require.NoError(w.t, err)

	var out []string

	for _, e := range effects {
		var p publishedPRBodyPayload
		require.NoError(w.t, json.Unmarshal([]byte(e.Payload), &p))
		out = append(out, p.SHA256)
	}

	return out
}

// bodyWorld is a Run with a repository whose one Task runs.
func bodyWorld(t *testing.T) (*world, Dispatch, NodeCall) {
	t.Helper()

	w := newWorld(t)
	run, err := w.s.CreateRun(t.Context(), NewRun{Objective: "implementation", Repo: "owner/repo", CreatedBy: "owner"})
	require.NoError(t, err)
	w.run = run
	d, c := w.start(w.tasks(NewTask{Ref: "impl", Profile: "implementer", Spec: "implement"})[0].ID)

	return w, d, c
}

func bodyOf(digit string) PublishedPRBody {
	return PublishedPRBody{
		PullRequest: startedPR, SHA256: strings.Repeat(digit, 64), UpdatedAt: "2026-12-18T08:00:00Z",
	}
}

// Scenario (issue #2848): a worker publishes a body, another, and the first again, within one second of the host's
// clock. Each change is kept in order, so the newest record is the body the host holds.
func TestPublishedPRBodiesKeepEveryChangeInOrder(t *testing.T) {
	t.Parallel()

	w, d, c := bodyWorld(t)
	a, b := bodyOf("a"), bodyOf("b")

	for _, body := range []PublishedPRBody{a, b, a, a} {
		require.NoError(t, w.s.RecordPublishedPRBody(t.Context(), w.again(c), body))
	}

	assert.Equal(t, []string{a.SHA256, b.SHA256, a.SHA256}, w.publishedBodies(d.ID),
		"the same body again right after changes nothing")
}

// Scenario (issue #2848): a body update reported by a Dispatch that ended is refused, as an effect is.
func TestASettledDispatchCannotPublishAPRBody(t *testing.T) {
	t.Parallel()

	w, d, c := bodyWorld(t)
	kept := w.again(c)
	require.NoError(t, w.s.RecordPublishedPRBody(t.Context(), kept, bodyOf("a")))
	require.NoError(t, w.finish(c, success("done")))

	require.ErrorIs(t, w.s.RecordPublishedPRBody(t.Context(), w.again(c), bodyOf("b")), ErrConflict)
	require.NoError(t, w.s.RecordPublishedPRBody(t.Context(), kept, bodyOf("a")), "the one kept before is answered")
	assert.Equal(t, []string{bodyOf("a").SHA256}, w.publishedBodies(d.ID))
}

// Scenario (issue #2848): the control plane kept a body update and its answer was lost; the node reattached, moved the
// report to the new epoch and sends it again under its id. It is answered as kept, and recorded once.
func TestAPublishedPRBodySentAgainAfterAReattachIsKeptOnce(t *testing.T) {
	t.Parallel()

	w, d, c := bodyWorld(t)
	report := w.again(c)
	require.NoError(t, w.s.RecordPublishedPRBody(t.Context(), report, bodyOf("a")))

	w.advance(LeaseDuration + time.Minute)
	_, err := w.s.Reap(t.Context())
	require.NoError(t, err)
	acc, err := w.s.ReattachDispatch(t.Context(), w.again(c), "pid:42@1")
	require.NoError(t, err)
	require.Greater(t, acc.Epoch, c.Epoch)

	report.Epoch = acc.Epoch
	require.NoError(t, w.s.RecordPublishedPRBody(t.Context(), report, bodyOf("a")))
	require.ErrorIs(t, w.s.RecordPublishedPRBody(t.Context(), report, bodyOf("b")), ErrConflict,
		"its id answers for that body only")
	assert.Equal(t, []string{bodyOf("a").SHA256}, w.publishedBodies(d.ID))
}
