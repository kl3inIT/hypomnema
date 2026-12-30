package listening_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modules/listening"
)

// Issue #1615: a fuzzy near-duplicate (same == false) may be another post, so it never fills empty Title, Author,
// Container or PublishedAt (with DateConfidence) on the kept item (last30days dedupe.py:170-235,
// trend-opportunity-radar _common.py:410-415). Two copies of the same post (same native id or normalized address)
// still fill those empty fields.
func TestNearDuplicateDoesNotFillEmptyFields(t *testing.T) {
	t.Parallel()

	published := time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC)
	sharedText := "VETC trừ tiền hai lần ở trạm thu phí Long Thành hôm qua lúc chiều tối không hoàn lại"

	t.Run("near-duplicate leaves empty fields empty", func(t *testing.T) {
		t.Parallel()

		kept := listening.Item{
			Source:     listening.SourceWeb,
			NativeID:   "post-1",
			URL:        "https://a.example/post-1",
			Text:       sharedText,
			Subqueries: []string{"q1"},
			Engagement: map[string]float64{"likes": 2},
		}
		later := listening.Item{
			Source:         listening.SourceWeb,
			NativeID:       "post-2",
			URL:            "https://b.example/post-2",
			Title:          "Tiêuđề",
			Text:           sharedText,
			Author:         "minh",
			Container:      "diendan",
			PublishedAt:    &published,
			DateConfidence: "high",
			Subqueries:     []string{"q2"},
			Engagement:     map[string]float64{"likes": 9},
		}

		out := listening.Dedupe([]listening.Item{kept, later})
		require.Len(t, out, 1, "later is folded as a near-duplicate of kept")
		assert.Empty(t, out[0].Title)
		assert.Empty(t, out[0].Author)
		assert.Empty(t, out[0].Container)
		assert.Nil(t, out[0].PublishedAt)
		assert.Empty(t, out[0].DateConfidence)
		assert.Equal(t, []string{"q1", "q2"}, out[0].Subqueries)
		assert.Equal(t, map[string]float64{"likes": 9}, out[0].Engagement)
	})

	for name, tc := range map[string]struct {
		laterSource   string
		laterNativeID string
		laterURL      string
	}{
		"same source and native id": {
			laterSource:   listening.SourceWeb,
			laterNativeID: "post-1",
			laterURL:      "https://other.example/ignored",
		},
		"same normalized address": {
			laterSource:   listening.SourceReddit,
			laterNativeID: "abc123",
			laterURL:      "https://a.example/post-1/?utm_source=x#top",
		},
	} {
		t.Run("same post fills empty fields: "+name, func(t *testing.T) {
			t.Parallel()

			kept := listening.Item{
				Source:   listening.SourceWeb,
				NativeID: "post-1",
				URL:      "https://a.example/post-1",
				Text:     sharedText,
			}
			later := listening.Item{
				Source:         tc.laterSource,
				NativeID:       tc.laterNativeID,
				URL:            tc.laterURL,
				Title:          "VETC trừ tiền hai lần",
				Text:           sharedText,
				Author:         "minh",
				Container:      "r/VietNam",
				PublishedAt:    &published,
				DateConfidence: "high",
			}

			out := listening.Dedupe([]listening.Item{kept, later})
			require.Len(t, out, 1)
			assert.Equal(t, later.Title, out[0].Title)
			assert.Equal(t, later.Author, out[0].Author)
			assert.Equal(t, later.Container, out[0].Container)
			require.NotNil(t, out[0].PublishedAt)
			assert.True(t, published.Equal(*out[0].PublishedAt))
			assert.Equal(t, "high", out[0].DateConfidence)
		})
	}
}
