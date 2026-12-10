package acp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

func TestACPSteerRefusesWhenUnsupportedOrInactive(t *testing.T) {
	t.Parallel()

	assert.False(t, agents["omp"].promptSteers)
	assert.False(t, agents["opencode"].promptSteers)
	assert.True(t, agents["agy"].promptSteers)

	tr := &turn{session: "s1", steeringSupported: false}
	ok, reason := tr.Steer(t.Context(), nil, nodeproto.SteerMessage{ID: "msg_1", Body: "hi"})
	assert.False(t, ok)
	assert.Contains(t, reason, "_session/steering")

	trDone := &turn{session: "s1", steeringSupported: true, done: true}
	ok, reason = trDone.Steer(t.Context(), nil, nodeproto.SteerMessage{ID: "msg_2", Body: "hi"})
	assert.False(t, ok)
	assert.Contains(t, reason, "not active")

	// Native agy promptSteers also refuses when inactive, during startup, or after interrupt.
	for _, tc := range []struct {
		name string
		tr   *turn
	}{
		{"done", &turn{session: "s1", promptSteers: true, done: true}},
		{"no_session", &turn{promptSteers: true}},
		{"startup", &turn{session: "s1", promptSteers: true, startupStep: "session/set_model"}},
		{"interrupted", &turn{session: "s1", promptSteers: true, interrupted: true, promptSent: true}},
		{"failed", &turn{session: "s1", promptSteers: true, failure: "boom", promptSent: true}},
		{"cancel_pending", &turn{session: "s1", promptSteers: true, cancelBy: time.Now().Add(time.Minute), promptSent: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ok, reason := tc.tr.Steer(t.Context(), nil, nodeproto.SteerMessage{ID: "msg_" + tc.name, Body: "hi"})
			assert.False(t, ok)
			assert.Contains(t, reason, "not active")
		})
	}
}

func TestACPSteerAnsweredParsesInjectedAndPromptRequired(t *testing.T) {
	t.Parallel()

	tr := &turn{steerWaiters: map[int]chan steerReply{}}

	ch1 := make(chan steerReply, 1)
	tr.steerWaiters[1000] = ch1
	tr.steerAnswered(1000, message{Result: json.RawMessage(`{"outcome":"injected"}`)})
	rep1 := <-ch1
	assert.True(t, rep1.ok)

	ch2 := make(chan steerReply, 1)
	tr.steerWaiters[1001] = ch2
	tr.steerAnswered(1001, message{Result: json.RawMessage(`{"outcome":"promptRequired","reason":"noRunningTurn"}`)})
	rep2 := <-ch2
	assert.False(t, rep2.ok)
	assert.Equal(t, "noRunningTurn", rep2.reason)

	// Pending steer waiters are unblocked immediately when the turn ends.
	ch3 := make(chan steerReply, 1)
	tr.mu.Lock()
	tr.steerWaiters[1002] = ch3
	tr.failSteerWaitersLocked("acp turn ended")
	tr.mu.Unlock()
	rep3 := <-ch3
	assert.False(t, rep3.ok)
	assert.Equal(t, "acp turn ended", rep3.reason)

	// State persistence preserves steeringSupported across daemon adoption.
	tr.steeringSupported = true
	rt := &ACPRuntime{}
	adopted, ok := rt.Adopted(tr.State()).(*turn)
	require.True(t, ok)
	require.True(t, adopted.steeringSupported)
}

func TestACPPromptSteerStateAndEdgeCases(t *testing.T) {
	t.Parallel()

	t.Run("adoption preserves promptSteers and in-flight steer state", func(t *testing.T) {
		t.Parallel()

		now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
		tr := &turn{
			session:       "s1",
			signsIn:       true,
			promptSteers:  true,
			promptID:      idPrompt,
			lastPromptID:  6,
			promptSent:    true,
			steerPromptID: 6,
			steerPromptAt: now,
			steerSettled:  &steerOutcome{result: json.RawMessage(`{"stopReason":"end_turn"}`)},
		}

		rt := &ACPRuntime{}
		adopted, ok := rt.Adopted(tr.State()).(*turn)
		require.True(t, ok)
		assert.True(t, adopted.promptSteers)
		assert.True(t, adopted.promptSent)
		assert.Equal(t, 6, adopted.steerPromptID)
		assert.Equal(t, 6, adopted.lastPromptID)
		assert.True(t, adopted.steerPromptAt.Equal(now))
		require.NotNil(t, adopted.steerSettled)
		assert.JSONEq(t, `{"stopReason":"end_turn"}`, string(adopted.steerSettled.result))
	})

	t.Run("promotion preserves background executeCalls and resets per-prompt state", func(t *testing.T) {
		t.Parallel()

		tr := &turn{
			session:       "s1",
			signsIn:       true,
			promptSteers:  true,
			promptID:      idPrompt,
			lastPromptID:  6,
			promptSent:    true,
			steerPromptID: 6,
			turnWorked:    true,
			nudges:        1,
			executeCalls:  map[string]bool{"call_bg": true},
		}
		tr.text.WriteString("working on prompt 1")

		promoted := tr.promoteSteerOnYield(t.Context(), nil)
		assert.True(t, promoted)
		assert.Equal(t, 6, tr.promptID)
		assert.Equal(t, 0, tr.steerPromptID)
		assert.True(t, tr.BackgroundWork())
		assert.Empty(t, tr.text.String())
		assert.False(t, tr.turnWorked)
		assert.Equal(t, 0, tr.nudges)
	})

	t.Run("quota fault on active prompt prevents steer promotion", func(t *testing.T) {
		t.Parallel()

		tr := &turn{
			rt:            &ACPRuntime{},
			session:       "s1",
			signsIn:       true,
			promptSteers:  true,
			promptID:      idPrompt,
			promptSent:    true,
			steerPromptID: 6,
			fault:         &nodeproto.AgyError{Kind: nodeproto.AgyErrQuota, Message: "exhausted your quota on this model"},
		}

		tr.turnEnded(t.Context(), nil, json.RawMessage(`{"stopReason":"end_turn"}`))
		assert.True(t, tr.done)
		assert.Equal(t, 0, tr.steerPromptID)
		out := tr.Outcome(nodeproto.Exit{})
		assert.Equal(t, "rate_limited", out.Class)
		assert.Equal(t, "usage_limit", out.CoolingCode)
	})

	t.Run("permission cancel carries over to unsettled steer prompt", func(t *testing.T) {
		t.Parallel()

		deadline := time.Now().Add(time.Minute)
		tr := &turn{
			session:       "s1",
			signsIn:       true,
			promptSteers:  true,
			promptID:      idPrompt,
			promptSent:    true,
			steerPromptID: 6,
			cancelBy:      deadline,
			failure:       "permission canceled",
		}

		promoted := tr.promoteSteerOnYield(t.Context(), nil)
		assert.True(t, promoted)
		assert.Equal(t, 6, tr.promptID)
		assert.Equal(t, 0, tr.steerPromptID)
		assert.False(t, tr.cancelBy.IsZero())
	})

	t.Run("waiting steer unblocks when context is canceled", func(t *testing.T) {
		t.Parallel()

		tr := &turn{
			session:       "s1",
			signsIn:       true,
			promptSteers:  true,
			promptID:      idPrompt,
			promptSent:    true,
			steerPromptID: 6,
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		ok, reason := tr.Steer(ctx, nil, nodeproto.SteerMessage{ID: "msg_cancel", Body: "later"})
		assert.False(t, ok)
		assert.Contains(t, reason, "context canceled")
	})

	t.Run("non-fatal steer refusal clears slot without disrupting active prompt", func(t *testing.T) {
		t.Parallel()

		tr := &turn{
			session:       "s1",
			signsIn:       true,
			promptSteers:  true,
			promptID:      idPrompt,
			lastPromptID:  6,
			promptSent:    true,
			steerPromptID: 6,
		}

		tr.steerPromptRefused(t.Context(), nil, 6, "Invalid prompt")
		assert.Equal(t, 0, tr.steerPromptID)
		assert.False(t, tr.done)
		assert.Empty(t, tr.failure)
		// Next prompt id must not reuse 6.
		tr.mu.Lock()
		nextID := tr.allocPromptIDLocked()
		tr.mu.Unlock()
		assert.Equal(t, 7, nextID)
	})
}

func waitStarted(t *testing.T, r *reporter) {
	t.Helper()

	select {
	case <-r.startedCh:
	case <-time.After(agyPermissionWait):
		t.Fatal("timed out waiting for agy worker to start")
	}
}

func waitAck(t *testing.T, r *reporter) nodeproto.MessageAck {
	t.Helper()

	select {
	case ack := <-r.acked:
		return ack
	case <-time.After(agyPermissionWait):
		t.Fatal("timed out waiting for steer MessageAck")
		return nodeproto.MessageAck{}
	}
}

func TestAgySteerInPlace(t *testing.T) {
	t.Parallel()

	g := newAgyRig(t, "steer-in-place",
		"FAKE_AGY_STEER_BG=1",
		`FAKE_AGY_TURN_USAGES=[{"inputTokens":100,"outputTokens":20},{"inputTokens":250,"outputTokens":40}]`,
	)
	d := g.dispatch("")

	r := newReporter()
	require.NoError(t, g.sup.Start(t.Context(), g.rt, d, r))
	waitStarted(t, r)

	g.sup.Steer(d.Offer.DispatchID, nodeproto.SteerMessage{
		ID: "msg_1", Seq: 1, DispatchID: d.Offer.DispatchID, Body: "change direction",
	})

	ack := waitAck(t, r)
	assert.Equal(t, "msg_1", ack.MessageID)
	assert.False(t, ack.Fallback, "agy should steer in place, not fall back: %s", ack.Reason)

	r.wait(t)

	require.Len(t, r.finished, 1)
	assert.Empty(t, r.finished[0].Class)
	assert.Equal(t, "steered: change direction", r.finished[0].Summary)

	// Both prompts' usage must be reported and summed.
	require.Len(t, r.turns, 2)
	assert.Equal(t, int64(100), r.turns[0].Usage.Input)
	assert.Equal(t, int64(250), r.turns[1].Usage.Input)
	require.NotNil(t, r.finished[0].Usage)
	assert.Equal(t, int64(350), r.finished[0].Usage.Input)
	assert.Equal(t, int64(60), r.finished[0].Usage.Output)

	log := g.said()
	assert.Contains(t, log, "yield 3 for 6")
	assert.NotContains(t, log, "cancel s-1")
}

func TestAgySteerBurstCapsConcurrentPrompts(t *testing.T) {
	t.Parallel()

	g := newAgyRig(t, "steer-burst")
	d := g.dispatch("")

	r := newReporter()
	require.NoError(t, g.sup.Start(t.Context(), g.rt, d, r))
	waitStarted(t, r)

	g.sup.Steer(d.Offer.DispatchID, nodeproto.SteerMessage{
		ID: "msg_1", Seq: 1, DispatchID: d.Offer.DispatchID, Body: "second",
	})
	g.sup.Steer(d.Offer.DispatchID, nodeproto.SteerMessage{
		ID: "msg_2", Seq: 2, DispatchID: d.Offer.DispatchID, Body: "third",
	})

	ack1 := waitAck(t, r)
	ack2 := waitAck(t, r)
	assert.Equal(t, "msg_1", ack1.MessageID)
	assert.False(t, ack1.Fallback)
	assert.Equal(t, "msg_2", ack2.MessageID)
	assert.False(t, ack2.Fallback)

	r.wait(t)

	require.Len(t, r.finished, 1)
	assert.Empty(t, r.finished[0].Class)
	assert.Equal(t, "burst: third", r.finished[0].Summary)

	log := g.said()
	assert.NotContains(t, log, "cancel s-1")
	yieldIdx := strings.Index(log, "yield 3 for 6")
	thirdIdx := strings.Index(log, `prompt s-1 "third"`)
	require.Greater(t, yieldIdx, -1, "expected prompt 1 to yield for prompt 2: %s", log)
	require.Greater(t, thirdIdx, -1, "expected prompt 3 in log: %s", log)
	assert.Less(t, yieldIdx, thirdIdx, "prompt 3 must not be sent before prompt 1 yields (2-prompt wire cap)")
}

func TestAgySteerRefusalPreservesActiveTurn(t *testing.T) {
	t.Parallel()

	g := newAgyRig(t, "steer-refuse")
	d := g.dispatch("")

	r := newReporter()
	require.NoError(t, g.sup.Start(t.Context(), g.rt, d, r))
	waitStarted(t, r)

	g.sup.Steer(d.Offer.DispatchID, nodeproto.SteerMessage{
		ID: "msg_1", Seq: 1, DispatchID: d.Offer.DispatchID, Body: "bad steer",
	})

	ack := waitAck(t, r)
	assert.Equal(t, "msg_1", ack.MessageID)
	assert.False(t, ack.Fallback)

	r.wait(t)

	require.Len(t, r.finished, 1)
	assert.Empty(t, r.finished[0].Class)
	assert.Equal(t, "active survived refusal", r.finished[0].Summary)
}

func TestAgySteerOutOfOrderReply(t *testing.T) {
	t.Parallel()

	g := newAgyRig(t, "steer-out-of-order")
	d := g.dispatch("")

	r := newReporter()
	require.NoError(t, g.sup.Start(t.Context(), g.rt, d, r))
	waitStarted(t, r)

	g.sup.Steer(d.Offer.DispatchID, nodeproto.SteerMessage{
		ID: "msg_1", Seq: 1, DispatchID: d.Offer.DispatchID, Body: "fast steer",
	})

	ack := waitAck(t, r)
	assert.Equal(t, "msg_1", ack.MessageID)
	assert.False(t, ack.Fallback)

	r.wait(t)

	require.Len(t, r.finished, 1)
	assert.Empty(t, r.finished[0].Class)
	assert.Equal(t, "out-of-order: fast steer", r.finished[0].Summary)
}

func TestAgySteerStopWhileActive(t *testing.T) {
	t.Parallel()

	g := newAgyRig(t, "steer-in-place")
	d := g.dispatch("")

	r := newReporter()
	require.NoError(t, g.sup.Start(t.Context(), g.rt, d, r))
	waitStarted(t, r)

	g.sup.Stop(d.Offer.DispatchID)
	r.wait(t)

	assert.Equal(t, 1, r.stopped)
	assert.Contains(t, g.said(), "cancel s-1")
}
