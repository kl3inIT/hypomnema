package clientcli

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/meetings"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/meetingstore"
)

// sayingModel writes a suggestion's text, then ends it with err.
type sayingModel struct {
	text string
	err  error
}

func (sayingModel) CompleteWithOptionalSchema(context.Context, string, []byte) ([]byte, error) {
	return nil, &modelgateway.CompletionError{Message: "no model"}
}

func (sayingModel) MaxOutput(context.Context, string) (int64, bool) { return 0, false }

func (m sayingModel) CompleteStream(_ context.Context, _ string, _ []byte, onText func(string)) (string, error) {
	if m.text != "" {
		onText(m.text)
	}

	return m.text, m.err
}

type sayingUsage struct{}

func (sayingUsage) MeetingsKey(context.Context) (string, error)                   { return "gwk_x", nil }
func (sayingUsage) RecordAudioCall(context.Context, modelgateway.AudioCall) error { return nil }

// Scenario: the owner asks what to say from the terminal. A whole suggestion is printed and the command succeeds; one
// that failed or was cut short is printed with why, and the command fails, so a script does not take it for one to say.
func TestTheOwnerAsksWhatToSayFromTheTerminal(t *testing.T) {
	t.Parallel()

	broken := &modelgateway.CompletionError{Message: "the model's answer ended early"}

	const why = "AI error: the model's answer ended early. Try again.\n"

	for _, tc := range []struct {
		name    string
		model   sayingModel
		printed string
		fails   string
	}{
		{"whole", sayingModel{text: "We ship Friday."}, "We ship Friday.\n", ""},
		{"failed", sayingModel{err: broken}, "Failed: " + why, "failed"},
		{"cut short", sayingModel{text: "We ship", err: broken}, "We ship\nCut short: " + why, "cut short"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var srv *clientapi.Server

			w := newWorldWith(t, nil, func(s *clientapi.Server) { srv = s })
			work, err := meetings.New(meetings.Config{
				Dir: filepath.Join(t.TempDir(), "meetings"), Store: w.svc.Meetings(), Models: tc.model, Usage: sayingUsage{},
			})
			require.NoError(t, err)
			srv.WithMeetings(work)

			m, err := work.StartLive(t.Context(), meetings.LiveStart{Kind: meetingstore.Online})
			require.NoError(t, err)

			_, secret, err := w.svc.AddToken(t.Context(), "web", bearertoken.Owner)
			require.NoError(t, err)
			w.loginWith(t, secret)

			out, err := w.cmd(t, "meetings", "say", m.ID)
			if tc.fails == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.fails)
			}

			assert.Equal(t, tc.printed, out)
		})
	}
}
