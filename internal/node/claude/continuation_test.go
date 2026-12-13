package claude

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestSlowModelWithNoPartialFramesIsNotIdle(t *testing.T) {
	t.Parallel()

	worker := (&ClaudeRuntime{}).newTurn()
	worker.wait.Held = true
	worker.result = &event{Type: "result", Result: "waiting"}
	worker.Line(t.Context(), nil, []byte(`{"type":"system","subtype":"session_state_changed","state":"running"}`))
	assert.True(t, worker.wait.IdleAt.IsZero(), "Claude may be streaming a model response without emitting partial frames")
}

func TestRepeatedIdleDoesNotExtendTheGracePeriod(t *testing.T) {
	t.Parallel()
	worker := (&ClaudeRuntime{}).newTurn()
	worker.wait.Held, worker.wait.Idle = true, true
	worker.result = &event{Type: "result", Result: "waiting", Queued: 1}
	deadline := time.Now().Add(staleWorkGrace)
	worker.wait.IdleAt = deadline
	worker.Line(t.Context(), nil, []byte(`{"type":"system","subtype":"session_state_changed","state":"idle"}`))
	assert.Equal(t, deadline, worker.wait.IdleAt)
}

// Scenario (issue #2647): a turn held for a queued message ends in prose without finish, and the worker is nudged.
// Claude Code's idle for the turn before arrives after the nudge was sent: it does not close the input the worker
// answers the nudge on.
func TestALateIdleDoesNotCloseTheNudgedTurn(t *testing.T) {
	t.Parallel()

	worker := (&ClaudeRuntime{}).newTurn()
	worker.wait.Held = true
	worker.result = &event{Type: "result", Result: "I added the button."}
	assert.True(t, worker.awaitNudge())

	worker.Line(t.Context(), nil, []byte(`{"type":"system","subtype":"session_state_changed","state":"idle"}`))
	assert.True(t, worker.wait.IdleAt.IsZero(), "the nudge's turn has not started yet")
}
