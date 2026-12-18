package inboxstore_test

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/inboxstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// Scenario (issue #2833): a "Review limit reached" Inbox item names its pull request in the title
// (owner/repo#N for GitHub, group/proj!N for GitLab, or the URL's tail within MaxTitle when unparseable)
// and is due today in the owner's time zone so it appears in the owner's Today view.
func TestReviewStallTodoTitleAndDueDate(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	run, err := w.svc.CreateRun(ctx, orchestration.NewRun{Objective: "review limit", CreatedBy: "owner"})
	require.NoError(t, err)

	q := store.New(w.db)
	now := t0.UnixMilli()

	cases := []struct {
		name      string
		head      string
		pr        string
		wantTitle string
		wantTail  string
	}{
		{
			name:      "github pull request",
			head:      "aaaa1111",
			pr:        "https://github.com/kl3inIT/hypomnema/pull/2828",
			wantTitle: "Review limit reached: kl3inIT/hypomnema#2828",
		},
		{
			name:      "gitlab merge request",
			head:      "bbbb2222",
			pr:        "https://gitlab.example.com/group/proj/-/merge_requests/12",
			wantTitle: "Review limit reached: group/proj!12",
		},
		{
			name:      "gitlab nested subgroup merge request",
			head:      "cccc3333",
			pr:        "https://gitlab.com/org/team/proj/-/merge_requests/99",
			wantTitle: "Review limit reached: org/team/proj!99",
		},
		{
			name:      "unparseable url keeps tail",
			head:      "dddd4444",
			pr:        "https://forge.example.com/org/repo/requests/77",
			wantTitle: "Review limit reached: org/repo/requests/77",
		},
		{
			name:     "overlong unparseable url stays within MaxTitle and keeps tail",
			head:     "eeee5555",
			pr:       "https://forge.example.com/" + strings.Repeat("segment/", 50) + "tail-pr-42",
			wantTail: "/tail-pr-42",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id, err := w.inbox.AddReviewStallTx(ctx, q, now, run.ID, w.chat, tc.head, tc.pr, "notes", "report")
			require.NoError(t, err)
			require.NotEmpty(t, id)

			td, err := w.inbox.Get(ctx, id)
			require.NoError(t, err)

			assert.LessOrEqual(t, utf8.RuneCountInString(td.Title), inboxstore.MaxTitle)
			if tc.wantTitle != "" {
				assert.Equal(t, tc.wantTitle, td.Title)
			}
			if tc.wantTail != "" {
				assert.True(t, strings.HasPrefix(td.Title, "Review limit reached: "), "title: %q", td.Title)
				assert.True(t, strings.HasSuffix(td.Title, tc.wantTail), "title: %q", td.Title)
			}

			assert.Equal(t, inboxstore.DueDate, td.Due.Kind)
			assert.Equal(t, "2026-11-18", td.Due.Date)
			assert.Equal(t, "UTC", td.Due.Zone)
		})
	}
}
