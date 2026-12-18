package inboxstore_test

import (
	"strings"
	"testing"
	"time"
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
		{
			name:      "empty url keeps base title",
			head:      "ffff6666",
			pr:        "",
			wantTitle: "Review limit reached",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			ctx := t.Context()

			run, err := w.svc.CreateRun(ctx, orchestration.NewRun{Objective: "review limit", CreatedBy: "owner"})
			require.NoError(t, err)

			id, err := w.inbox.AddReviewStallTx(ctx, store.New(w.db), now, run.ID, w.chat, tc.head, tc.pr, "notes", "report")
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

// Scenario (issue #2833): "today" is computed in the owner's configured IANA time zone (not UTC),
// so a stall at 18:30 UTC on 18 Dec is due 19 Dec in Asia/Ho_Chi_Minh (+07:00), and time.Local falls back to UTC.
func TestReviewStallTodoDueTodayInOwnerZone(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	hanoi, err := time.LoadLocation(zone)
	require.NoError(t, err)
	w.inbox.WithOwnerZone(hanoi)

	run, err := w.svc.CreateRun(ctx, orchestration.NewRun{Objective: "review limit zone", CreatedBy: "owner"})
	require.NoError(t, err)

	q := store.New(w.db)
	// 18:30 UTC on 2026-12-18 is 01:30 on 2026-12-19 in Asia/Ho_Chi_Minh.
	lateUTC := time.Date(2026, 12, 18, 18, 30, 0, 0, time.UTC)

	id, err := w.inbox.AddReviewStallTx(ctx, q, lateUTC.UnixMilli(), run.ID, w.chat, "head-hanoi",
		"https://github.com/kl3inIT/hypomnema/pull/2828", "notes", "report")
	require.NoError(t, err)

	td, err := w.inbox.Get(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, "Review limit reached: kl3inIT/hypomnema#2828", td.Title)
	assert.Equal(t, inboxstore.DueDate, td.Due.Kind)
	assert.Equal(t, "2026-12-19", td.Due.Date)
	assert.Equal(t, zone, td.Due.Zone)

	row, err := q.GetTodo(ctx, id)
	require.NoError(t, err)
	wantStart := time.Date(2026, 12, 19, 0, 0, 0, 0, hanoi).UnixMilli()
	wantOverdue := time.Date(2026, 12, 20, 0, 0, 0, 0, hanoi).UnixMilli()
	assert.Equal(t, wantStart, row.DueAt.Int64)
	assert.Equal(t, wantOverdue, row.OverdueAt.Int64)

	// time.Local is never stored as due_zone; it falls back to UTC.
	w.inbox.WithOwnerZone(time.Local)
	idUTC, err := w.inbox.AddReviewStallTx(ctx, q, lateUTC.UnixMilli(), run.ID, w.chat, "head-local",
		"https://github.com/kl3inIT/hypomnema/pull/2829", "notes", "report")
	require.NoError(t, err)

	tdUTC, err := w.inbox.Get(ctx, idUTC)
	require.NoError(t, err)
	assert.Equal(t, inboxstore.DueDate, tdUTC.Due.Kind)
	assert.Equal(t, "2026-12-18", tdUTC.Due.Date)
	assert.Equal(t, "UTC", tdUTC.Due.Zone)
}
