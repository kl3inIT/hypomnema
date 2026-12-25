package githubapp_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/githubapp/githubapptest"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/githubstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// The deliveries of a pull request may be handled out of their order: one that failed is handled again when it is
// redelivered, and one that waited for the busy writer ends after a later one (issue #2973). What GitHub says of the
// pull request now decides.

const orderedPR = "https://github.com/kl3inIT/hypomnema/pull/1802"

// newOrderWorld is an open Run whose Task's pull request, number 1802, is open and whose CI someone waits for.
func newOrderWorld(t *testing.T) (*mainWorld, string) {
	t.Helper()

	w := newMainApp(t)
	_, run, _ := w.succeededTask(1802)

	st, err := w.app.WaitCI(t.Context(), orderedPR, 0)
	require.NoError(t, err)
	require.Equal(t, "pending", st.State)

	return w, run
}

// changedBody is a pull_request delivery of number 1802 whose pull request last changed at updated.
func changedBody(action, state string, updated time.Time) []byte {
	return []byte(fmt.Sprintf(`{"action":%q,"installation":{"id":77},"repository":{"full_name":"kl3inIT/hypomnema"},`+
		`"pull_request":{"number":1802,"state":%q,"merged":false,"updated_at":%q,"head":{"sha":%q,"ref":"hyp/fix"},`+
		`"base":{"ref":"main"}}}`, action, state, updated.UTC().Format(time.RFC3339), githubapptest.Head))
}

func (w *mainWorld) keptCI() githubstore.CIState {
	w.t.Helper()

	ci, ok, err := w.svc.GitHub().CIOf(w.t.Context(), "kl3init/hypomnema", 1802)
	require.NoError(w.t, err)
	require.True(w.t, ok)

	return ci.State
}

// Scenario: a closed delivery settles the pull request, then its Routine event fails, so it is not recorded. The pull
// request is reopened, and the owner redelivers the closed one. It must reach the Routine, and leave the pull request
// open for the wait and for the Run.
func TestAnOldCloseHandledAgainKeepsTheReopen(t *testing.T) {
	t.Parallel()

	w, run := newOrderWorld(t)
	closedAt := time.Now().Add(-time.Hour)

	var fail error

	var triggered []string

	w.app.WithRoutineEvents(func(_ context.Context, ev routinestore.IncomingEvent) error {
		if fail == nil {
			triggered = append(triggered, ev.Kind)
		}

		return fail
	})

	fail = errors.New("the writer is busy")

	w.gh.SetStateAt("CLOSED", closedAt)
	require.Equal(t, http.StatusInternalServerError,
		w.deliver("pull_request", "closed-old", changedBody("closed", "closed", closedAt)))
	require.Equal(t, githubstore.CIClosed, w.keptCI())

	fail = nil

	reopenedAt := closedAt.Add(time.Minute)
	w.gh.SetStateAt("OPEN", reopenedAt)
	require.Equal(t, http.StatusAccepted,
		w.deliver("pull_request", "reopened", changedBody("reopened", "open", reopenedAt)))
	require.Equal(t, githubstore.CIPending, w.keptCI())

	require.Equal(t, http.StatusAccepted,
		w.deliver("pull_request", "closed-old", changedBody("closed", "closed", closedAt)))

	assert.Equal(t, []string{routinestore.GitHubEventPRClosed}, triggered, "the Routine gets the event it missed")
	assert.Equal(t, githubstore.CIPending, w.keptCI())
	assert.Equal(t, []string{"closed", "reopened"}, pullRequestStates(t, w.svc, run))

	st, err := w.app.WaitCI(t.Context(), orderedPR, 0)
	require.NoError(t, err)
	assert.Equal(t, "pending", st.State, "the wait goes on")

	finished, err := w.svc.FinishSettledRuns(t.Context(),
		func(_ context.Context, f orchestration.FollowedRequest) (githost.Request, githost.RequestState, error) {
			return *f.Hint, githost.RequestState{Status: githost.RequestOpen, Head: githubapptest.Head}, nil
		})
	require.NoError(t, err)
	assert.Empty(t, finished, "the Run waits for its open pull request")
}

// Scenario: the reverse order. A reopened delivery is handled only after the pull request was closed again.
func TestAnOldReopenHandledAfterANewerCloseKeepsTheClose(t *testing.T) {
	t.Parallel()

	w, run := newOrderWorld(t)
	reopenedAt := time.Now().Add(-time.Hour)
	closedAt := reopenedAt.Add(time.Minute)

	w.gh.SetStateAt("CLOSED", closedAt)
	require.Equal(t, http.StatusAccepted,
		w.deliver("pull_request", "closed-new", changedBody("closed", "closed", closedAt)))
	require.Equal(t, http.StatusAccepted,
		w.deliver("pull_request", "reopened-old", changedBody("reopened", "open", reopenedAt)))

	assert.Equal(t, githubstore.CIClosed, w.keptCI())
	assert.Equal(t, []string{"closed"}, pullRequestStates(t, w.svc, run))
}

// Scenario: GitHub's answer is older than the delivery (its read lags the event), so the delivery stands: a reopen
// left out here would keep the wait closed for good.
func TestADeliveryNewerThanGitHubsAnswerIsActedOn(t *testing.T) {
	t.Parallel()

	w, run := newOrderWorld(t)
	closedAt := time.Now().Add(-time.Hour)

	w.gh.SetStateAt("OPEN", closedAt.Add(-time.Minute))
	require.Equal(t, http.StatusAccepted,
		w.deliver("pull_request", "closed", changedBody("closed", "closed", closedAt)))
	require.Equal(t, githubstore.CIClosed, w.keptCI())

	w.gh.SetStateAt("CLOSED", closedAt)
	require.Equal(t, http.StatusAccepted,
		w.deliver("pull_request", "reopened", changedBody("reopened", "open", closedAt.Add(time.Minute))))

	assert.Equal(t, githubstore.CIPending, w.keptCI())
	assert.Equal(t, []string{"closed", "reopened"}, pullRequestStates(t, w.svc, run))
}

// Scenario: a closed delivery read GitHub's answer, closed, and is held there while the pull request is reopened. The
// reopened delivery waits for it, so it is the last one kept.
func TestAReopenDuringACloseIsKeptLast(t *testing.T) {
	t.Parallel()

	w, run := newOrderWorld(t)
	closedAt := time.Now().Add(-time.Hour)
	reopenedAt := closedAt.Add(time.Minute)

	w.gh.SetStateAt("CLOSED", closedAt)

	read, release := w.gh.HoldNextRead()
	t.Cleanup(release)

	closed, reopened := make(chan int, 1), make(chan int, 1)

	go func() { closed <- w.deliver("pull_request", "closed", changedBody("closed", "closed", closedAt)) }()

	select {
	case <-read:
	case code := <-closed:
		t.Fatalf("the closed delivery answered %d without reading GitHub", code)
	}

	w.gh.SetStateAt("OPEN", reopenedAt)

	go func() { reopened <- w.deliver("pull_request", "reopened", changedBody("reopened", "open", reopenedAt)) }()

	select {
	case <-reopened:
		t.Fatal("the reopened delivery did not wait for the closed one")
	case <-time.After(300 * time.Millisecond):
	}

	release()
	require.Equal(t, http.StatusAccepted, <-closed)
	require.Equal(t, http.StatusAccepted, <-reopened)

	assert.Equal(t, githubstore.CIPending, w.keptCI())
	assert.Equal(t, []string{"closed", "reopened"}, pullRequestStates(t, w.svc, run))
}

// Scenario: GitHub cannot be read. A close is not acted on, and its redelivery is; a reopen is acted on at once, since
// a wait kept closed never reads GitHub again, while one kept pending does.
func TestAStateChangeWhenGitHubCannotBeRead(t *testing.T) {
	t.Parallel()

	w, run := newOrderWorld(t)
	closedAt := time.Now().Add(-time.Hour)
	body := changedBody("closed", "closed", closedAt)

	w.gh.SetStateAt("CLOSED", closedAt)
	w.gh.FailNextRead(http.StatusBadGateway)
	require.Equal(t, http.StatusInternalServerError, w.deliver("pull_request", "closed", body))
	require.Equal(t, githubstore.CIPending, w.keptCI())

	require.Equal(t, http.StatusAccepted, w.deliver("pull_request", "closed", body))
	require.Equal(t, githubstore.CIClosed, w.keptCI())

	reopenedAt := closedAt.Add(time.Minute)
	w.gh.SetStateAt("OPEN", reopenedAt)
	w.gh.FailNextRead(http.StatusBadGateway)
	require.Equal(t, http.StatusInternalServerError,
		w.deliver("pull_request", "reopened", changedBody("reopened", "open", reopenedAt)))

	assert.Equal(t, githubstore.CIPending, w.keptCI())
	assert.Equal(t, []string{"closed", "reopened"}, pullRequestStates(t, w.svc, run))
}

// Scenario: an old synchronize is handled after the pull request closed. It resets the kept CI to pending and never
// read, so the wait reads GitHub and ends closed.
func TestAnOldPushHandledAfterACloseLeavesTheWaitClosed(t *testing.T) {
	t.Parallel()

	w, _ := newOrderWorld(t)
	closedAt := time.Now().Add(-time.Hour)

	w.gh.SetStateAt("CLOSED", closedAt)
	require.Equal(t, http.StatusAccepted,
		w.deliver("pull_request", "closed", changedBody("closed", "closed", closedAt)))

	old := []byte(`{"action":"synchronize","installation":{"id":77},"repository":{"full_name":"kl3inIT/hypomnema"},` +
		`"pull_request":{"number":1802,"state":"open","head":{"sha":"0c0ffee1","ref":"hyp/fix"},"base":{"ref":"main"}}}`)
	require.Equal(t, http.StatusAccepted, w.deliver("pull_request", "push-old", old))

	st, err := w.app.WaitCI(t.Context(), orderedPR, 0)
	require.NoError(t, err)
	assert.Equal(t, "closed", st.State)
	assert.Equal(t, githubapptest.Head, st.Head)
}
