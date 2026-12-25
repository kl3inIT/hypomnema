package nodeapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

const gitLabTestToken = "glpat-made-up-for-a-test" //nolint:gosec // a test's made-up token

// logLines is a log a test waits for a line of.
type logLines struct {
	mu   sync.Mutex
	want string
	seen chan struct{}
	once sync.Once
	all  bytes.Buffer
}

func (l *logLines) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if bytes.Contains(b, []byte(l.want)) {
		l.once.Do(func() { close(l.seen) })
	}

	return l.all.Write(b)
}

func (l *logLines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.all.String()
}

// outsidePlane is a plane with a queued review of a merge request no worker made, on a GitLab repository registered with
// an SSH address.
func outsidePlane(t *testing.T) (*plane, *logLines) {
	t.Helper()

	logs := &logLines{want: "nodeapi.review_token_held", seen: make(chan struct{})}
	p := newLoggedPlane(t, slog.New(slog.NewTextHandler(logs, nil)))
	p.readOnly = true
	ctx := t.Context()

	_, _, err := p.svc.Profiles().ApplyProfile(ctx, "",
		"name: reviewer\ndescription: d\nruntime: claude\nmodel: {provider: gateway, name: claude-opus-5-5}\n")
	require.NoError(t, err)
	_, err = p.svc.AddGitHost(ctx, "gitlab.company.example", githost.GitLab)
	require.NoError(t, err)

	on := true
	_, err = p.svc.AddRepo(ctx, "platform", "https://gitlab.company.example/mobility/platform", "", "",
		"ssh://git@167.254.68.172:222/mobility/platform.git",
		"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIB8TL1wZn5vEveB+nHTVCX490uF9kH8g6jcBT6BgFep8", nil, nil, &on)
	require.NoError(t, err)

	mr := githost.OpenRequest{
		Number: 5, Status: githost.RequestOpen, Head: strings.Repeat("a", 40), Target: orchestration.DefaultBase,
		Source: "feature", Author: "colleague", Created: time.Now().Add(time.Minute), Title: "Load faster",
	}
	host := orchestration.OutsideHost{
		List: func(context.Context, githost.Repo, int) (githost.RequestPage, error) {
			return githost.RequestPage{Requests: []githost.OpenRequest{mr}, Date: time.Now()}, nil
		},
		Read: func(context.Context, githost.Request) (githost.OpenRequest, error) { return mr, nil },
		Diff: func(context.Context, githost.Request) (string, bool, error) {
			return "diff --git a/x b/x\n", false, nil
		},
	}

	require.NoError(t, p.svc.ReviewOutsideRequests(ctx, host))
	p.exec(`UPDATE outside_requests SET due_at = 1`) // its quiet time is over
	require.NoError(t, p.svc.ReviewOutsideRequests(ctx, host))

	return p, logs
}

func (p *plane) schedule() {
	p.t.Helper()

	sch, err := p.svc.Schedule(p.t.Context())
	require.NoError(p.t, err)
	require.Len(p.t, sch.Created, 1)
}

// Scenario (issue #2930, acceptance 4): the review of a GitLab merge request no worker made is read-only and still gets
// the Connection's token, by the owner's decision, once that token is recorded to be masked; never the SSH address.
func TestAnOutsideReviewIsOfferedWithTheConnectionsToken(t *testing.T) {
	t.Parallel()

	p, logs := outsidePlane(t)

	kept := make(chan HostCredential, 4)
	p.api.WithHostTokens(func(context.Context, string, string) (HostCredential, bool) {
		return HostCredential{Token: gitLabTestToken, Secret: "conn-gitlab", VersionID: "ver_1"}, true
	}).WithOfferedTokens(func(_ context.Context, _ string, cred HostCredential) error {
		kept <- cred

		return nil
	})

	conn := p.connect()
	p.schedule()

	var offer nodeproto.Offer
	require.NoError(t, json.Unmarshal(p.next(conn, nodeproto.TypeOffer).Payload, &offer))
	assert.True(t, offer.ReadOnly)
	assert.Equal(t, gitLabTestToken, offer.RepoToken)
	assert.Empty(t, offer.RepoSSHURL, "a read-only review clones over HTTPS")

	cred := <-kept
	assert.Equal(t, [2]string{"conn-gitlab", "ver_1"}, [2]string{cred.Secret, cred.VersionID})
	assert.NotContains(t, logs.String(), gitLabTestToken)
}

// Scenario (issue #2930, acceptance 4 and 5): without a Connection, or when the version of the token cannot be recorded
// to be masked, the review is not offered at all.
func TestAnOutsideReviewWithoutAMaskedTokenIsNotOffered(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		connected bool
		keep      func(context.Context, string, HostCredential) error
	}{
		"no Connection": {false, func(context.Context, string, HostCredential) error { return nil }},
		"not recorded": {true, func(context.Context, string, HostCredential) error {
			return errors.New("the database is read-only")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			p, logs := outsidePlane(t)
			p.api.WithHostTokens(func(context.Context, string, string) (HostCredential, bool) {
				if !tc.connected {
					return HostCredential{}, false
				}

				return HostCredential{Token: gitLabTestToken}, true
			}).WithOfferedTokens(tc.keep)

			conn := p.connect()
			p.schedule()

			select {
			case <-logs.seen:
			case <-time.After(30 * time.Second):
				t.Fatal("the held review is not logged")
			}

			// The next offer the node gets is another Task's: the review's was held, not sent before it.
			p.exec(`UPDATE nodes SET max_dispatches = 5`)
			other := p.task()

			var offer nodeproto.Offer
			require.NoError(t, json.Unmarshal(p.next(conn, nodeproto.TypeOffer).Payload, &offer))
			assert.Equal(t, other.ID, offer.TaskID)
			assert.NotContains(t, logs.String(), gitLabTestToken)
		})
	}
}
