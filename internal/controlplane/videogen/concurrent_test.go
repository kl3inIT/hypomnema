package videogen_test

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/videogen"
)

// Scenario (review of PR #2487): a Bot calls generate_video twice at once with the same request, while Ark takes a
// while to take the first. Ark is asked once, and both calls answer the same job, one of them as a repeat.
func TestTwoSameRequestsAtOnceAskArkOnce(t *testing.T) {
	w := newWorld(t, oneKey(), videogen.Settings{})
	w.ark.createDelay = 200 * time.Millisecond

	var (
		wg   sync.WaitGroup
		jobs [2]videogen.Job
		errs [2]error
	)

	for i := range jobs {
		wg.Go(func() {
			jobs[i], errs[i] = w.svc.Generate(t.Context(), videogen.Request{
				Prompt: "a cat surfing", Duration: 5, By: "bot_1", ChatID: "chat-1",
			})
		})
	}

	wg.Wait()

	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	assert.Equal(t, jobs[0].ID, jobs[1].ID)
	assert.NotEqual(t, jobs[0].Repeat, jobs[1].Repeat, "one asked, the other got its job")

	w.ark.mu.Lock()
	defer w.ark.mu.Unlock()

	assert.Len(t, w.ark.creates, 1, "Ark is asked once")
}
