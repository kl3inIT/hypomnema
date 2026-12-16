package acp

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stepClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *stepClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *stepClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(d)
}

// Scenario (issue #2782, part 2): an agy worker started `glab ci status --live` as a backgrounded run_command with
// NotificationTimeoutSeconds 600; the command never ended, and the turn sat idle for 34 minutes while the node's
// BackgroundWork heartbeat kept the control plane's StallAfter from firing. Past the command's own notification
// timeout the node stops reporting background work, so StallAfter applies again.
func TestAgyBackgroundWorkEndsAtTheCommandsNotificationTimeout(t *testing.T) {
	t.Parallel()

	clock := &stepClock{now: time.Date(2026, 12, 16, 5, 58, 0, 0, time.UTC)}
	rt := &ACPRuntime{Now: clock.Now}
	tr := &turn{rt: rt, signsIn: true, session: "s-1"}

	tr.update(t.Context(), nil, json.RawMessage(`{"update":{"sessionUpdate":"tool_call","toolCallId":"c_live",`+
		`"name":"run_command","kind":"execute","status":"in_progress","rawInput":{"CommandLine":`+
		`"glab ci status --live","WaitMsBeforeAsync":10000,"NotificationTimeoutSeconds":600}}}`))
	assert.True(t, tr.BackgroundWork())

	clock.Add(599 * time.Second)
	assert.True(t, tr.BackgroundWork(), "within its own bound the command still counts as work")

	clock.Add(time.Second)
	assert.False(t, tr.BackgroundWork(), "past its own bound the command no longer hides a stall")

	// The bound survives a daemon restart.
	after, ok := rt.Adopted(tr.State()).(*turn)
	require.True(t, ok)
	assert.False(t, after.BackgroundWork())
}

// Scenario (issue #2782, part 2): a backgrounded command that names no notification timeout, or a longer one than
// agyBackgroundWorkCap, counts as work for at most agyBackgroundWorkCap (Orca's
// UNVERIFIABLE_BACKGROUND_IDLE_HOLD_MS); the bound starts when the command runs, not while it waits for approval.
func TestAgyBackgroundWorkIsCapped(t *testing.T) {
	t.Parallel()

	clock := &stepClock{now: time.Date(2026, 12, 16, 5, 58, 0, 0, time.UTC)}
	rt := &ACPRuntime{Now: clock.Now}
	tr := &turn{rt: rt, signsIn: true, session: "s-1"}

	tr.update(t.Context(), nil, json.RawMessage(`{"update":{"sessionUpdate":"tool_call","toolCallId":"c_verify",`+
		`"name":"run_command","kind":"execute","status":"pending","rawInput":{"CommandLine":"make verify",`+
		`"NotificationTimeoutSeconds":86400}}}`))
	clock.Add(2 * time.Hour)
	tr.update(t.Context(), nil, json.RawMessage(`{"update":{"sessionUpdate":"tool_call_update",`+
		`"toolCallId":"c_verify","status":"in_progress"}}`))
	tr.update(t.Context(), nil, json.RawMessage(`{"update":{"sessionUpdate":"tool_call","toolCallId":"c_plain",`+
		`"name":"run_command","kind":"execute","status":"in_progress","rawInput":{"CommandLine":"go test ./..."}}}`))
	assert.True(t, tr.BackgroundWork())

	clock.Add(agyBackgroundWorkCap - time.Second)
	assert.True(t, tr.BackgroundWork())

	clock.Add(time.Second)
	assert.False(t, tr.BackgroundWork())
}
