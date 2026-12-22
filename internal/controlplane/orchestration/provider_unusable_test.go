package orchestration

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

const (
	unusableFirst  = "codex-subscription/gpt-6.2-sol"
	unusableSecond = "claude-subscription/claude-opus-5-5"
	unusableLast   = "opencode-go/deepseek-v4.1-flash"
	loginWords     = "This organization has been disabled."
)

// unusableWorld gives the implementer's broad kind three entries, DeepSeek the last.
func unusableWorld(t *testing.T) *world {
	t.Helper()
	w := fiveEntryWorld(t)
	applyBroad(t, w, `    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}
    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}
    - {runtime: omp, provider: opencode-go, model: deepseek-v4.1-flash}
`)

	return w
}

func routeOf(model string) string {
	switch {
	case strings.HasPrefix(model, "codex-"):
		return "/v1/responses"
	case strings.HasPrefix(model, "claude-"):
		return "/v1/messages"
	default:
		return "/v1/chat/completions"
	}
}

// restModel writes the gateway's wait of a model with the provider's words, as recordModelCooling does.
func (w *world) restModel(model, words string, until time.Time) {
	w.t.Helper()
	_, err := w.db.ExecContext(w.t.Context(), `INSERT INTO gateway_model_cooling
		(route, model, observed_at, resets_at, reason) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (route, model) DO UPDATE SET observed_at = excluded.observed_at, resets_at = excluded.resets_at,
		reason = excluded.reason`,
		routeOf(model), model, w.clock.Now().UnixMilli(), until.UnixMilli(), words)
	require.NoError(w.t, err)
}

// next is the one Dispatch the next pass makes.
func (w *world) next() Dispatch {
	w.t.Helper()
	w.alive(w.node)
	created := w.schedule().Created
	require.Len(w.t, created, 1)

	return w.dispatchOf(created[0])
}

// endsNeedsAuth ends a Dispatch as a worker whose account the provider refused.
func (w *world) endsNeedsAuth(c NodeCall) {
	w.t.Helper()
	require.NoError(w.t, w.finish(c, Outcome{Class: FailureNeedsAuth, Result: Result{Summary: loginWords}}))
}

func (w *world) escalations(taskID string, kind EscalationKind) []map[string]any {
	w.t.Helper()
	var out []map[string]any
	for _, e := range w.taskEvents(taskID) {
		var p map[string]any
		require.NoError(w.t, json.Unmarshal([]byte(e.Payload), &p))
		if EventKind(e.Kind) == EventEscalation && p["kind"] == string(kind) {
			out = append(out, p)
		}
	}

	return out
}

// Scenario (issue #2895): whatever makes the provider of a Task's entry unusable, the next pass runs the Task on the
// next entry of its chain. A worker that had begun is handed off in its worktree; one that had not leaves its unstarted
// Conversation. "Every account busy" is TestAFullAgyEntryFallsDownItsChainAfterEntryFullWait.
func TestAnUnusableProviderMovesATaskDownItsChain(t *testing.T) {
	t.Parallel()

	limited := func(words string) func(*world, NodeCall) {
		return func(w *world, c NodeCall) {
			w.restModel(unusableFirst, words, w.clock.Now().Add(time.Hour))
			require.NoError(w.t, w.finish(c, Outcome{Class: FailureRateLimited, Result: Result{Summary: words}}))
		}
	}
	failed := func(words string) func(*world, NodeCall) {
		return func(w *world, c NodeCall) {
			require.NoError(w.t, w.finish(c, Outcome{Class: FailureWorkerError, Result: Result{Summary: words}}))
		}
	}

	for name, tc := range map[string]struct {
		end func(*world, NodeCall)
		// startedOnly: a failure a worker reports only once it runs.
		startedOnly bool
	}{
		"usage limit":            {end: limited("You've hit your usage limit.")},
		"credits spent":          {end: limited("Usage credits are required for this model.")},
		"login expired":          {end: (*world).endsNeedsAuth},
		"account disabled":       {end: (*world).endsNeedsAuth},
		"refused for the region": {end: limited("This OpenCode Go model is hosted outside Europe and the United States.")},
		"egress node offline":    {end: limited("egress node unreachable")},
		"unknown model":          {end: failed("404 model_not_served"), startedOnly: true},
		"endpoint unavailable":   {end: failed("502 transport_error"), startedOnly: true},
		"circuit breaker open": {startedOnly: true, end: func(w *world, c NodeCall) {
			w.restModel(unusableFirst, "model circuit breaker open", w.clock.Now().Add(time.Hour))
			failed("503 circuit open")(w, c)
		}},
	} {
		for _, started := range []bool{false, true} {
			if tc.startedOnly && !started {
				continue
			}
			t.Run(name+map[bool]string{true: ", started", false: ", fresh"}[started], func(t *testing.T) {
				t.Parallel()

				w := unusableWorld(t)
				task := w.tasks(NewTask{Ref: "a", Kind: "broad", Spec: "work"})[0]
				first := w.next()
				require.Equal(t, unusableFirst, first.Model)

				if started {
					tc.end(w, w.begin(first.ID))
				} else {
					tc.end(w, w.accept(first))
				}

				require.Equal(t, TaskReady, w.task(task.ID).Status, w.task(task.ID).BlockedReason)
				second := w.next()
				assert.Equal(t, unusableSecond, second.Model)
				if started {
					assert.True(t, second.Handoff, "it goes on in the worktree")
				}
				assert.Zero(t, w.task(task.ID).FailureCount)
			})
		}
	}

	t.Run("no active account", func(t *testing.T) {
		t.Parallel()

		w := unusableWorld(t)
		require.NoError(t, w.s.DisableAccount(t.Context(), "acc_gateway_codex"))
		w.tasks(NewTask{Ref: "a", Kind: "broad", Spec: "work"})
		assert.Equal(t, unusableSecond, w.next().Model)
	})
}

// Scenario (issue #2895): each entry in turn needs a login. The Task walks its whole chain, the owner is told of each
// account, and only the last one, DeepSeek, blocks it, with the provider's words. The owner's reopen runs it again.
func TestATaskIsBlockedOnALoginOnlyWhenNoEntryIsLeft(t *testing.T) {
	t.Parallel()

	w := unusableWorld(t)
	task := w.tasks(NewTask{Ref: "a", Kind: "broad", Spec: "work"})[0]

	for i, model := range []string{unusableFirst, unusableSecond, unusableLast} {
		d := w.next()
		require.Equal(t, model, d.Model)
		w.endsNeedsAuth(w.begin(d.ID))
		if i < 2 {
			require.Equal(t, "ready:", w.statuses()["work"])
			told := w.escalations(task.ID, EscalationNeedsLogin)
			require.Len(t, told, i+1)
			assert.Equal(t, loginWords, told[i]["reason"])
		}
	}

	assert.Equal(t, "blocked:needs_auth", w.statuses()["work"])
	events := w.taskEvents(task.ID)
	last := events[len(events)-1]
	assert.Contains(t, last.Payload, loginWords)
	assert.Contains(t, last.Payload, unusableLast)

	require.NoError(t, w.s.ReopenTask(t.Context(), task.ID, false))
	assert.Equal(t, unusableLast, w.next().Model)
}

// Scenario (issue #2895): the first entry only waits for its limit when the last one, DeepSeek, needs a login. An entry
// that rests is left, so the Task waits for it and runs on it, and never again on the one that refused its login.
func TestALoginRefusedOnTheLastEntryGoesBackUpTheChain(t *testing.T) {
	t.Parallel()

	w := unusableWorld(t)
	reset := t0.Add(time.Hour)
	w.restModel(unusableFirst, "used up", reset)
	w.restModel(unusableSecond, "used up", reset.Add(time.Hour))
	task := w.tasks(NewTask{Ref: "a", Kind: "broad", Spec: "work"})[0]

	last := w.next()
	require.Equal(t, unusableLast, last.Model)
	w.endsNeedsAuth(w.begin(last.ID))
	require.Equal(t, "ready:", w.statuses()["work"])

	w.alive(w.node)
	require.Empty(t, w.schedule().Created)
	assert.Contains(t, w.task(task.ID).WaitingReason, unusableLast+": skipped, its login was refused")

	w.advance(time.Hour + time.Second)
	back := w.next()
	assert.Equal(t, unusableFirst, back.Model)
	assert.True(t, back.Handoff)
}

// Scenario (issue #2895): the owner signs the first entry's account in again while the Task runs further down. The
// entry is left again, so a login refused on the last one does not block the Task.
func TestAnAccountSignedInAgainIsLeftForTheTask(t *testing.T) {
	t.Parallel()

	w := unusableWorld(t)
	w.tasks(NewTask{Ref: "a", Kind: "broad", Spec: "work"})
	for _, model := range []string{unusableFirst, unusableSecond} {
		d := w.next()
		require.Equal(t, model, d.Model)
		w.endsNeedsAuth(w.begin(d.ID))
	}
	last := w.next()
	c := w.begin(last.ID)
	w.advance(time.Minute)
	require.NoError(t, w.s.DisableAccount(t.Context(), "acc_gateway_codex"))
	require.NoError(t, w.s.EnableAccount(t.Context(), "acc_gateway_codex"))
	w.endsNeedsAuth(c)

	assert.Equal(t, unusableFirst, w.next().Model)
}

// Scenario (issue #2895): an agy worker runs under one of the control plane's accounts. When that one needs a login
// the Task goes on under the other account of the entry; with no other it goes to the next entry. The account rests
// so that no other Task is sent to it meanwhile, and stays in use.
func TestALoginRefusedMovesToAnotherAccountOfTheEntryFirst(t *testing.T) {
	t.Parallel()

	for _, started := range []bool{false, true} {
		t.Run(map[bool]string{true: "started", false: "fresh"}[started], func(t *testing.T) {
			t.Parallel()

			w, accounts, node := newAgyOpusWorld(t, 2)
			task := w.tasks(NewTask{Ref: "a", Kind: "narrow", Spec: "work"})[0]
			end := func(d Dispatch) {
				if started {
					w.endsNeedsAuth(w.begin(d.ID))
				} else {
					w.endsNeedsAuth(w.accept(d))
				}
				w.alive(node)
			}

			for i := range accounts {
				d := w.next()
				require.Equal(t, "gemini-4-neon-high", d.Model)
				require.Equal(t, accounts[i].ID, w.conversation(d.ConversationID).AccountRef)
				end(d)
				require.Equal(t, TaskReady, w.task(task.ID).Status)
				assert.Equal(t, AccountActive, w.account(accounts[i].ID).Status)
				told := w.escalations(task.ID, EscalationNeedsLogin)
				require.Len(t, told, i+1)
				assert.Equal(t, accounts[i].ID, told[i]["account_ref"])
			}

			next := w.next()
			assert.Equal(t, unusableSecond, next.Model)
			if started {
				assert.True(t, next.Handoff, "it goes on in the worktree")
			}
		})
	}
}

// Scenario (issue #2895): the owner approved a request to a service for the Task. What its worker did outside the
// worktree could be done twice, so a login blocks it as before.
func TestALoginBlocksATaskWithAnApprovedWrite(t *testing.T) {
	t.Parallel()

	w := unusableWorld(t)
	task := w.tasks(NewTask{Ref: "a", Kind: "broad", Spec: "work"})[0]
	d := w.next()
	c := w.begin(d.ID)
	w.approveRequestOf(task.ID, d.ID, w.run.ID)
	w.endsNeedsAuth(c)
	assert.Equal(t, "blocked:needs_auth", w.statuses()["work"])
}

// Scenario (issue #2895): the last entry, DeepSeek, meets a limit. The Task is not stuck there: it waits, saying why
// for each entry, and runs on the first entry whose rest ends.
func TestALimitOnTheLastEntryWaitsForTheFirstEntryFree(t *testing.T) {
	t.Parallel()

	w := unusableWorld(t)
	reset := t0.Add(30 * time.Minute)
	w.restModel(unusableFirst, "used up", reset)
	w.restModel(unusableSecond, "used up", t0.Add(3*time.Hour))
	task := w.tasks(NewTask{Ref: "a", Kind: "broad", Spec: "work"})[0]

	last := w.next()
	require.Equal(t, unusableLast, last.Model)
	c := w.begin(last.ID)
	w.restModel(unusableLast, "Insufficient balance.", t0.Add(2*time.Hour))
	require.NoError(t, w.finish(c, Outcome{Class: FailureRateLimited}))

	w.alive(w.node)
	require.Empty(t, w.schedule().Created)
	reason := w.task(task.ID).WaitingReason
	assert.True(t, strings.HasPrefix(reason, "no account free for "+unusableLast), reason)
	assert.Contains(t, reason, unusableLast+": Insufficient balance.")

	w.advance(30*time.Minute + time.Second)
	assert.Equal(t, unusableFirst, w.next().Model)
}

// Scenario (issue #2895): a Task names its model, so it has no chain. While the model rests the Task says until when,
// in the provider's own words why, and that only this model may run it.
func TestAPinnedTaskSaysWhyItWaits(t *testing.T) {
	t.Parallel()

	for _, words := range []string{
		"This Google account doesn't have an eligible Google AI Ultra plan (https://ai.dev/ultra).",
		"This OpenCode Go model is hosted outside Europe and the United States.",
	} {
		w := unusableWorld(t)
		task := w.tasks(NewTask{Ref: "a", Kind: "broad", Model: unusableLast, Spec: "work"})[0]
		d := w.next()
		c := w.begin(d.ID)
		w.restModel(unusableLast, words, t0.Add(time.Hour))
		require.NoError(t, w.finish(c, Outcome{Class: FailureRateLimited}))

		want := gatewayCoolingReason(unusableLast, t0.Add(time.Hour).UnixMilli()) + "\n" +
			unusableLast + ": " + words + "\n" + unusableLast + ": " + pinnedWait
		assert.Equal(t, want, w.task(task.ID).WaitingReason, "said as soon as its Dispatch ends")

		w.alive(w.node)
		require.Empty(t, w.schedule().Created)
		assert.Equal(t, want, w.task(task.ID).WaitingReason)

		w.advance(time.Hour + time.Second)
		assert.Equal(t, unusableLast, w.next().Model)
	}
}

// Scenario (issue #2895): a Task that names its model has nothing else to run on when its login is refused through the
// gateway, which already tried every account: it blocks, and the event says the model, the account and the words.
func TestAPinnedTaskBlocksOnALoginWithTheCause(t *testing.T) {
	t.Parallel()

	w := unusableWorld(t)
	task := w.tasks(NewTask{Ref: "a", Kind: "broad", Model: unusableLast, Spec: "work"})[0]
	d := w.next()
	w.endsNeedsAuth(w.begin(d.ID))

	assert.Equal(t, "blocked:needs_auth", w.statuses()["work"])
	events := w.taskEvents(task.ID)
	last := events[len(events)-1]
	assert.Contains(t, last.Payload, loginWords)
	assert.Contains(t, last.Payload, unusableLast)
	assert.Contains(t, wakeText(store.Event{Kind: last.Kind, RunID: last.RunID, TaskID: last.TaskID,
		Payload: last.Payload}), loginWords)
}

// Scenario (issue #2895): the node was silent, so its Dispatch is unknown, when its worker ends on a refused login. The
// report settles it and the Task moves on, as every other failure class does; it was refused, and the Task stood still.
func TestALoginReportedAfterTheNodeWasSilentMovesTheTask(t *testing.T) {
	t.Parallel()

	w := unusableWorld(t)
	w.tasks(NewTask{Ref: "a", Kind: "broad", Spec: "work"})
	first := w.next()
	c := w.begin(first.ID)
	w.advance(LeaseDuration + time.Second)
	_, err := w.s.Reap(t.Context())
	require.NoError(t, err)
	require.Equal(t, DispatchUnknown, w.dispatchOf(first.ID).Status)

	w.endsNeedsAuth(c)
	assert.Equal(t, unusableSecond, w.next().Model)
}

// Scenario (issue #2895): the owner is told which account needs a login, in the provider's words, though its Task goes
// on and nothing blocks.
func TestTheWakeNamesTheAccountThatNeedsALogin(t *testing.T) {
	t.Parallel()

	w, accounts, _ := newAgyOpusWorld(t, 2)
	task := w.tasks(NewTask{Ref: "a", Kind: "narrow", Spec: "work"})[0]
	w.endsNeedsAuth(w.begin(w.next().ID))

	var texts []string
	for _, e := range w.taskEvents(task.ID) {
		if text := wakeText(e); text != "" {
			texts = append(texts, text)
		}
	}
	require.Len(t, texts, 1)
	assert.Contains(t, texts[0], accounts[0].ID)
	assert.Contains(t, texts[0], loginWords)
	assert.Contains(t, texts[0], "needs a login")
}
