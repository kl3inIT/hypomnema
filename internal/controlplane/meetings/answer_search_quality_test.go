package meetings_test

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/meetings"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/meetingstore"
)

// kept is a made-up note, by its path, or a past meeting, by its title, its lines parted by "|", with the question it
// answers: in its own language, and for a Vietnamese one in English too.
type kept struct {
	Note      string `json:"note"`
	Meeting   string `json:"meeting"`
	Text      string `json:"text"`
	Asked     string `json:"asked"`
	InEnglish string `json:"in_english"`
}

// How many of the made-up questions find the passage that answers them among the first five (issue #3006): the
// numbers are what a search by words gives, written down, and a change that makes them lower is seen here. English
// words find a Vietnamese passage only by the names and numbers they share.
func TestHowOftenTheRightPassageIsFound(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile("testdata/answer_sources.json")
	require.NoError(t, err)

	var sources struct{ English, Vietnamese []kept }
	require.NoError(t, json.Unmarshal(raw, &sources))
	require.Len(t, sources.English, 12)
	require.Len(t, sources.Vietnamese, 12)

	w := newWorld(t)

	for _, k := range slices.Concat(sources.English, sources.Vietnamese) {
		if k.Note != "" {
			w.note(t, k.Note, k.Text)
		} else {
			w.held(t, k.Meeting, strings.Split(k.Text, "|")...)
		}
	}

	found := func(k kept, asked string) bool {
		t.Helper()

		passages, err := meetings.Passages(t.Context(), w.svc, asked, meetingstore.LeftOut{})
		require.NoError(t, err)

		first := strings.Join(strings.Fields(strings.Split(k.Text, "|")[0]), " ")

		return slices.ContainsFunc(passages, func(p string) bool { return strings.Contains(p, first) })
	}

	var english, vietnamese, across int

	for _, k := range sources.English {
		if found(k, k.Asked) {
			english++
		} else {
			t.Logf("English, not found: %s", k.Asked)
		}
	}

	for _, k := range sources.Vietnamese {
		if found(k, k.Asked) {
			vietnamese++
		} else {
			t.Logf("Vietnamese, not found: %s", k.Asked)
		}

		if found(k, k.InEnglish) {
			across++
		} else {
			t.Logf("English to Vietnamese, not found: %s", k.InEnglish)
		}
	}

	t.Logf("of 12 each: English %d, Vietnamese %d, English to Vietnamese %d", english, vietnamese, across)
	assert.GreaterOrEqual(t, english, 12)
	assert.GreaterOrEqual(t, vietnamese, 12)
	assert.GreaterOrEqual(t, across, 1)
}
