package coordinator

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// compactingFrames reads the state frames of a chat and returns, in order, the compacting each one carries.
func compactingFrames(t *testing.T, frames <-chan Frame, want int) []bool {
	t.Helper()

	var got []bool

	timeout := time.After(10 * time.Second)

	for len(got) < want {
		select {
		case f := <-frames:
			if f.Event != FrameState {
				continue
			}

			data, err := json.Marshal(f.Data)
			require.NoError(t, err)

			var m struct {
				Compacting bool `json:"compacting"`
			}

			require.NoError(t, json.Unmarshal(data, &m))
			got = append(got, m.Compacting)
		case <-timeout:
			require.FailNow(t, "too few state frames", "%v", got)
		}
	}

	return got
}

// Scenario (issue #2779): pi compacts the conversation before a reply. Its compaction_start tells the chat's
// watchers that it compacts, and every way the compaction ends (done, aborted, failed) tells them it does not.
func TestPiCompactionStartAndEndAreInTheStateFrame(t *testing.T) {
	t.Parallel()

	for name, end := range map[string]string{
		"done":    `{"type":"compaction_end","reason":"threshold","aborted":false,"willRetry":false,"result":{}}`,
		"aborted": `{"type":"compaction_end","reason":"threshold","aborted":true,"willRetry":false}`,
		"failed":  `{"type":"compaction_end","reason":"overflow","aborted":false,"willRetry":false,"errorMessage":"too large"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, _, sup, p, _, chatID := newIdleCompactHarness(t)
			frames, stop := sup.Watch(chatID)

			defer stop()

			ctx := t.Context()
			p.handle(ctx, []byte(`{"type":"agent_start"}`))
			p.handle(ctx, []byte(`{"type":"compaction_start","reason":"threshold"}`))
			p.handle(ctx, []byte(end))

			assert.Equal(t, []bool{false, true, false}, compactingFrames(t, frames, 3))
		})
	}
}

// Scenario (issue #2779): a page opened while pi compacts is told so; a turn that settles clears it.
func TestCompactingIsKnownToAPageOpenedMidCompaction(t *testing.T) {
	t.Parallel()

	_, _, sup, p, _, chatID := newIdleCompactHarness(t)
	ctx := t.Context()

	assert.False(t, sup.Compacting(chatID))

	p.handle(ctx, []byte(`{"type":"agent_start"}`))
	p.handle(ctx, []byte(`{"type":"compaction_start","reason":"threshold"}`))
	assert.True(t, sup.Compacting(chatID))

	p.handle(ctx, []byte(`{"type":"agent_settled","aborted":false}`))
	assert.False(t, sup.Compacting(chatID), "a settled turn compacts no more")
}

// Scenario (issue #2779): the owner's Compact sets the state, and clears it when pi answers.
func TestTheOwnersCompactionIsCompacting(t *testing.T) {
	t.Parallel()

	svc, sup := newSupervisor(t)
	ctx := t.Context()

	chat, err := svc.CreateChat(ctx, "", "")
	require.NoError(t, err)

	_, err = svc.AddChatMessage(ctx, chat.ID, orchestration.ChatOwner, "hello")
	require.NoError(t, err)
	waitFor(t, svc, chat.ID, orchestration.ChatCoordinator, "echo: hello")
	idle(t, sup, chat.ID)

	frames, stop := sup.Watch(chat.ID)
	defer stop()

	require.NoError(t, sup.Compact(ctx, chat.ID))

	got := compactingFrames(t, frames, 3)
	assert.Contains(t, got, true)
	assert.False(t, got[len(got)-1], "the compaction ended")
	idle(t, sup, chat.ID)
	assert.False(t, sup.Compacting(chat.ID))
}

// Scenario (issue #2779): the idle compaction before a prompt sets the state too, though the harness's pi sends no
// compaction_start of its own.
func TestIdleCompactionIsCompacting(t *testing.T) {
	t.Parallel()

	svc, clock, sup, p, _, chatID := newIdleCompactHarness(t)
	ctx := t.Context()

	tokens := int64(120_000)
	settleTurn(t, svc, p, &tokens)

	frames, stop := sup.Watch(chatID)
	defer stop()

	clock.set(clock.Now().Add(time.Hour))
	_, err := svc.AddChatMessage(ctx, chatID, orchestration.ChatOwner, "continue")
	require.NoError(t, err)
	require.NoError(t, sup.deliver(ctx, chatID))

	got := compactingFrames(t, frames, 3)
	assert.Contains(t, got, true, "the idle compaction was shown")
}
