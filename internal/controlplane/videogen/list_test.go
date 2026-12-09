package videogen_test

import (
	"cmp"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/videogen"
)

// Scenario: issue #2474, row 7: the Studio pages the generated videos two at a time while more are asked for. Every
// request is listed, whoever asked, the owner or a Bot, in whatever state; the order is the Studio's, the newest
// first and then by id, so two asked in the same millisecond keep their order; a page goes on after the last job of
// the one before, so a request made between two pages is neither read again nor pushes one onto the next page.
func TestTheGeneratedVideosArePagedNewestFirst(t *testing.T) {
	w := newWorld(t, oneKey(), videogen.Settings{})

	ask := func(by string) videogen.Job {
		j, err := w.svc.Generate(t.Context(), videogen.Request{Prompt: "a cat surfing", By: by})
		require.NoError(t, err)

		return j
	}

	var jobs []videogen.Job

	for _, by := range []string{"owner", "bot-atlas", "bot-nova"} {
		jobs = append(jobs, ask(by))
		w.clock.add(time.Second)
	}

	// Two in one millisecond, one of them failed: the id orders them.
	jobs = append(jobs, ask("bot-atlas"), ask("owner"))
	failed := jobs[3]
	w.ark.set(failed.TaskID, map[string]any{"status": "failed", "error": map[string]any{"message": "refused"}})
	w.svc.Poll(t.Context())

	slices.SortFunc(jobs, func(a, b videogen.Job) int {
		return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), cmp.Compare(a.ID, b.ID))
	})

	var want []string
	for _, j := range jobs {
		want = append(want, j.ID)
	}

	first, err := w.svc.List(t.Context(), nil, 2)
	require.NoError(t, err)
	require.Equal(t, want[:2], idsOf(first))

	// A request made between the pages.
	w.clock.add(time.Second)
	newer := ask("bot-nova")

	after := &videogen.Cursor{CreatedAt: first[1].CreatedAt, ID: first[1].ID}
	second, err := w.svc.List(t.Context(), after, 2)
	require.NoError(t, err)
	assert.Equal(t, want[2:4], idsOf(second))

	after = &videogen.Cursor{CreatedAt: second[1].CreatedAt, ID: second[1].ID}
	third, err := w.svc.List(t.Context(), after, 2)
	require.NoError(t, err)
	assert.Equal(t, want[4:], idsOf(third), "the last page holds what is left")

	again, err := w.svc.List(t.Context(), nil, 10)
	require.NoError(t, err)
	assert.Equal(t, append([]string{newer.ID}, want...), idsOf(again), "a fresh first page has the new one on top")

	byID := map[string]videogen.Job{}
	for _, j := range again {
		byID[j.ID] = j
	}

	assert.Equal(t, videogen.Failed, byID[failed.ID].State, "a failed job is listed with its state")
	assert.Equal(t, "refused", byID[failed.ID].Error)
	assert.Equal(t, []string{"bot-atlas", "bot-atlas", "bot-nova", "bot-nova", "owner", "owner"}, sortedBy(again),
		"every request is listed, whoever asked")
}

func idsOf(jobs []videogen.Job) []string {
	out := make([]string, 0, len(jobs))
	for _, j := range jobs {
		out = append(out, j.ID)
	}

	return out
}

func sortedBy(jobs []videogen.Job) []string {
	out := make([]string, 0, len(jobs))
	for _, j := range jobs {
		out = append(out, j.By)
	}

	slices.Sort(out)

	return out
}
