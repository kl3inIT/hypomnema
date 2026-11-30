package coordinator

import (
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// Failing-first test for issue #1520 (scratch, not for main): one Bot's pi starts slowly, as the launcher
// (deploy/coordinator/hypomnema-pi) waits for `hypomnema pi-models` before it execs pi, and every other chat's
// Working, which GET /chats/{id} and the chat list call through toChat, waits on Supervisor.mu meanwhile.
func TestReproSlowPiStartBlocksWorkingOfOtherChats(t *testing.T) {
	delay := 3 * time.Second
	if v := os.Getenv("REPRO_DELAY_MS"); v != "" {
		ms, err := strconv.Atoi(v)
		require.NoError(t, err)
		delay = time.Duration(ms) * time.Millisecond
	}

	svc, _ := newStore(t)
	ctx := t.Context()

	slow, err := svc.CreateChat(ctx, "", "")
	require.NoError(t, err)

	other, err := svc.CreateChat(ctx, "", "")
	require.NoError(t, err)

	// The launcher's argv is Command, then the chat's id, then the flags: only the slow chat's pi waits.
	script := `if [ "$1" = "` + slow.ID + `" ]; then sleep ` + strconv.FormatFloat(delay.Seconds(), 'f', 3, 64) +
		`; fi; exec "$0" fake-pi "$@"`
	sup := New(svc, Config{Command: []string{"sh", "-c", script, os.Args[0]}})

	runCtx, cancel := contextWithCancel(t)
	done := make(chan error, 1)

	go func() { done <- sup.Run(runCtx) }()

	t.Cleanup(func() { cancel(); <-done })

	_, err = svc.AddChatMessage(ctx, slow.ID, orchestration.ChatOwner, "hello")
	require.NoError(t, err)

	// Wait until the start began: a short sleep past the first pass.
	time.Sleep(300 * time.Millisecond)

	var waits []time.Duration

	for range 5 {
		begin := time.Now()
		_ = sup.Working(other.ID)
		waits = append(waits, time.Since(begin))

		time.Sleep(20 * time.Millisecond)
	}

	waitFor(t, svc, slow.ID, orchestration.ChatCoordinator, "echo: hello")

	// After the start, the same call is free.
	begin := time.Now()
	_ = sup.Working(other.ID)
	after := time.Since(begin)

	sorted := slices.Clone(waits)
	slices.Sort(sorted)
	t.Logf("start delay %v; Working(other chat) during the start: first %v, median %v, max %v; after: %v",
		delay, waits[0], sorted[len(sorted)/2], sorted[len(sorted)-1], after)

	require.Less(t, sorted[len(sorted)-1], 100*time.Millisecond, "the other chat's Working waited for the slow start")
}

// A start slower than commandTimeout (30 s): set_auto_retry times out, proc.stop waits up to stopTimeout, all under
// Supervisor.mu. Run with REPRO_LONG=1.
func TestReproPiStartPastTheCommandTimeout(t *testing.T) {
	if os.Getenv("REPRO_LONG") == "" {
		t.Skip("REPRO_LONG=1")
	}

	svc, _ := newStore(t)
	ctx := t.Context()

	slow, err := svc.CreateChat(ctx, "", "")
	require.NoError(t, err)

	other, err := svc.CreateChat(ctx, "", "")
	require.NoError(t, err)

	script := `if [ "$1" = "` + slow.ID + `" ]; then sleep 45; fi; exec "$0" fake-pi "$@"`
	sup := New(svc, Config{Command: []string{"sh", "-c", script, os.Args[0]}})

	runCtx, cancel := contextWithCancel(t)
	done := make(chan error, 1)

	go func() { done <- sup.Run(runCtx) }()

	_, err = svc.AddChatMessage(ctx, slow.ID, orchestration.ChatOwner, "hello")
	require.NoError(t, err)

	time.Sleep(300 * time.Millisecond)

	begin := time.Now()
	_ = sup.Working(other.ID)
	t.Logf("pi start of 45 s: Working(other chat) waited %v", time.Since(begin))

	// The next pass tries again at once: how long until the lock is free again, sampled.
	time.Sleep(50 * time.Millisecond)

	begin = time.Now()
	_ = sup.Working(other.ID)
	t.Logf("second call: waited %v", time.Since(begin))

	cancel()
	<-done
}

// The serial pass (#1520): pass delivers to each chat in turn, so a message to another chat, written while one
// chat's pi starts slowly, is answered only after that start. A fix passes when the other chat answers well
// before the slow start ends.
func TestReproSlowPiStartDelaysOtherChatsReply(t *testing.T) {
	delay := 3 * time.Second

	svc, _ := newStore(t)
	ctx := t.Context()

	slow, err := svc.CreateChat(ctx, "", "")
	require.NoError(t, err)

	other, err := svc.CreateChat(ctx, "", "")
	require.NoError(t, err)

	script := `if [ "$1" = "` + slow.ID + `" ]; then sleep ` + strconv.FormatFloat(delay.Seconds(), 'f', 3, 64) +
		`; fi; exec "$0" fake-pi "$@"`
	sup := New(svc, Config{Command: []string{"sh", "-c", script, os.Args[0]}})

	runCtx, cancel := contextWithCancel(t)
	done := make(chan error, 1)

	go func() { done <- sup.Run(runCtx) }()

	t.Cleanup(func() { cancel(); <-done })

	_, err = svc.AddChatMessage(ctx, slow.ID, orchestration.ChatOwner, "hello")
	require.NoError(t, err)

	time.Sleep(300 * time.Millisecond)

	begin := time.Now()

	_, err = svc.AddChatMessage(ctx, other.ID, orchestration.ChatOwner, "hi")
	require.NoError(t, err)

	waitFor(t, svc, other.ID, orchestration.ChatCoordinator, "echo: hi")

	took := time.Since(begin)
	t.Logf("start delay %v; the other chat answered after %v", delay, took)

	require.Less(t, took, delay/2, "the other chat's reply waited for the slow start")
}
