package controlplane

import (
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/meetings"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/meetingstore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
)

// Scenario (issue #3006): the model picked for the suggestions wrote one in a meeting being recorded, then its only
// account stops serving. An account that is off, removed or signed out is the owner's to fix, so the thread names
// where; one that rests or cannot be renewed this once, and a vendor that is down, may pass, so it only says to try
// again. The meeting goes on and ends either way.
func TestASuggestionSaysWhereToFixAModelWithoutAnAccount(t *testing.T) {
	t.Parallel()

	const (
		opus = "claude-subscription/claude-opus-5-5"
		fix  = "No account that can be used is left for " + opus + ". Connect or enable one on Settings → Gateway, or " +
			"pick another model under Suggestions model in Meetings → Settings, then try again."
	)

	expire := func(t *testing.T, w *refusedWorld) {
		t.Helper()

		_, err := w.secrets.RotateTokenSet(t.Context(), "claude-a", vault.Refreshed{
			Payload:              vault.Payload{vault.KeyAccessToken: "first", vault.KeyRefreshToken: "renewal"},
			AccessTokenExpiresAt: time.Now().Add(-time.Hour),
		})
		require.NoError(t, err)
	}

	for _, c := range []struct {
		name          string
		refreshStatus int
		refreshBody   string
		stop          func(t *testing.T, w *refusedWorld)
		down          bool
		want          string
	}{
		{name: "disabled", want: fix, stop: func(t *testing.T, w *refusedWorld) {
			t.Helper()
			require.NoError(t, w.orch.DisableAccount(t.Context(), w.account.ID))
		}},
		{name: "removed", want: fix, stop: func(t *testing.T, w *refusedWorld) {
			t.Helper()
			require.NoError(t, w.orch.RemoveAccountLogin(t.Context(), w.account.ID))
		}},
		{
			name: "signed out by its vendor", want: fix, stop: expire,
			refreshStatus: http.StatusBadRequest, refreshBody: deadGrant,
		},
		{
			name: "not renewed this once", stop: expire,
			refreshStatus: http.StatusServiceUnavailable, refreshBody: `{"error":"server_error"}`,
			want: `AI error: no provider of model "` + opus + `" could be reached. Try again.`,
		},
		{
			name: "resting", want: "Rate limited. Wait a moment and try again.",
			stop: func(t *testing.T, w *refusedWorld) {
				t.Helper()
				require.NoError(t, w.orch.CoolAccount(t.Context(), "claude", w.account.ID, time.Now().Add(time.Hour),
					"usage_limit", "The weekly limit is used up."))
			},
		},
		{
			name: "its vendor is down", down: true, stop: func(*testing.T, *refusedWorld) {},
			want: "Rate limited. Wait a moment and try again.", // Its refusal rests the account.
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			w := newRefusedWorld(t, false, func(_ *refusedWorld, _ string, n int) (int, string) {
				if c.down && n > 1 {
					return http.StatusBadGateway, `{"type":"error","error":{"type":"api_error","message":"down"}}`
				}

				return http.StatusOK, fridayAnswer
			}, c.refreshStatus, c.refreshBody)
			store := w.orch.Meetings()
			svc, err := meetings.New(meetings.Config{
				Dir: t.TempDir(), Store: store, Models: w.server, Usage: w.gateway, Logger: slog.New(slog.DiscardHandler),
			})
			require.NoError(t, err)
			require.NoError(t, store.SetSettings(ctx, meetingstore.SettingsUpdate{AnswerModel: new(opus)}))

			m, err := svc.StartLive(ctx, meetings.LiveStart{Kind: meetingstore.InPerson})
			require.NoError(t, err)

			press := func() meetingstore.Answer {
				_, started, err := svc.Ask(ctx, m.ID, meetings.Ask{Action: meetingstore.WhatShouldISay})
				require.NoError(t, err)
				require.True(t, started)

				var last meetingstore.Answer

				require.Eventually(t, func() bool {
					all, err := svc.Answers(ctx, m.ID)
					last = all[len(all)-1]

					return err == nil && last.State != meetingstore.AnswerWriting
				}, 20*time.Second, 10*time.Millisecond)

				return last
			}

			first := press()
			require.Equal(t, meetingstore.AnswerDone, first.State, first.Failure)
			assert.Equal(t, "Friday.", first.Text)

			c.stop(t, w)

			failed := press()
			assert.Equal(t, meetingstore.AnswerFailed, failed.State)
			assert.Equal(t, opus, failed.Model)

			assert.Equal(t, c.want, failed.Failure)

			_, err = store.AppendLine(ctx, m.ID, "mic", meetingstore.HeardLine{
				End: time.Second, Speaker: "1", Text: "Still here.",
			})
			require.NoError(t, err)
			_, err = svc.End(ctx, m.ID)
			require.NoError(t, err)
		})
	}
}

// fridayAnswer is a whole streamed answer of Anthropic's.
const fridayAnswer = `data: {"type":"message_start","message":{"id":"msg_1","usage":{"input_tokens":1}}}` + "\n\n" +
	`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
	`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Friday."}}` + "\n\n" +
	`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}` + "\n\n" +
	`data: {"type":"message_stop"}` + "\n\n"
