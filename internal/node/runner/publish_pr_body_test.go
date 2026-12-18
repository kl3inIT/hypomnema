package runner

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/bridge"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

type bodyCaptureReporter struct {
	reporter
	bodies []nodeproto.PublishedPRBody
}

func (r *bodyCaptureReporter) PublishedPRBody(_ context.Context, body nodeproto.PublishedPRBody) error {
	r.bodies = append(r.bodies, body)
	return nil
}

type prBodyTestTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (t prBodyTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Scheme = t.target.Scheme
	clone.URL.Host = t.target.Host
	clone.Host = t.target.Host

	return t.base.RoundTrip(clone)
}

func TestRelayPublishPRBody(t *testing.T) {
	t.Parallel()

	const (
		branch    = "hyp/tsk_1"
		updatedAt = "2026-12-18T07:15:00Z"
	)

	newWorker := func(t *testing.T, srv *httptest.Server) (*Supervisor, *Worker, *bodyCaptureReporter, string) {
		t.Helper()

		worktreeDir := t.TempDir()
		runDir := t.TempDir()
		bdir := bridge.Dir(runDir)
		require.NoError(t, bridge.EnablePublishPRBody(bdir))

		u, err := url.Parse(srv.URL)
		require.NoError(t, err)

		sup := newTestSupervisor(t, &Supervisor{
			HTTP: &http.Client{Transport: prBodyTestTransport{target: u, base: srv.Client().Transport}},
		})
		rep := &bodyCaptureReporter{}
		w := &Worker{
			id:  "dsp_1",
			dir: runDir,
			r:   rep,
			offer: nodeproto.Offer{
				DispatchID: "dsp_1",
				TaskID:     "tsk_1",
				RepoHost:   githost.GitHubHost,
				RepoKind:   string(githost.GitHub),
				Repo:       "kl3inIT/hypomnema",
				RepoToken:  "tok_1",
				Worktree:   worktreeDir,
			},
		}

		return sup, w, rep, bdir
	}

	t.Run("writes via REST, verifies read-back, and records sha256 and updated_at", func(t *testing.T) {
		t.Parallel()

		var stored string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/repos/kl3inIT/hypomnema/pulls":
				_, _ = io.WriteString(w, `[{"number":42}]`)
			case r.Method == http.MethodPatch && r.URL.Path == "/repos/kl3inIT/hypomnema/pulls/42":
				var in struct {
					Body string `json:"body"`
				}
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&in))
				stored = in.Body
				_, _ = io.WriteString(w, `{"number":42,"updated_at":"`+updatedAt+`"}`)
			case r.Method == http.MethodGet && r.URL.Path == "/repos/kl3inIT/hypomnema/pulls/42":
				assert.NoError(t, json.NewEncoder(w).Encode(map[string]string{
					"body":       stored,
					"updated_at": updatedAt,
				}))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		sup, w, rep, bdir := newWorker(t, srv)
		bodyFile := filepath.Join(w.offer.Worktree, "pr-body.md")
		require.NoError(t, os.WriteFile(bodyFile, []byte("## Verification\nAll green.\n"), 0o600))

		id, err := bridge.RequestPublishPRBody(bdir, bridge.PRBodyRequest{Path: "pr-body.md"})
		require.NoError(t, err)

		sup.relayPublishPRBody(t.Context(), w)

		res, done, err := bridge.PublishedPRBody(bdir, id)
		require.NoError(t, err)
		require.True(t, done)
		assert.False(t, res.Failed)
		wantHash := githost.BodySHA256("## Verification\nAll green.\n")
		assert.Contains(t, res.Message, wantHash)
		assert.Contains(t, res.Message, updatedAt)

		require.Len(t, rep.bodies, 1)
		assert.Equal(t, nodeproto.PublishedPRBody{
			PullRequest: "https://github.com/kl3inIT/hypomnema/pull/42",
			SHA256:      wantHash,
			UpdatedAt:   updatedAt,
		}, rep.bodies[0])
	})

	t.Run("read-back mismatch fails and records nothing", func(t *testing.T) {
		t.Parallel()

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/repos/kl3inIT/hypomnema/pulls":
				_, _ = io.WriteString(w, `[{"number":42}]`)
			case r.Method == http.MethodPatch && r.URL.Path == "/repos/kl3inIT/hypomnema/pulls/42":
				_, _ = io.WriteString(w, `{"number":42}`)
			case r.Method == http.MethodGet && r.URL.Path == "/repos/kl3inIT/hypomnema/pulls/42":
				_, _ = io.WriteString(w, `{"body":"stale body","updated_at":"2026-12-17T00:00:00Z"}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		sup, w, rep, bdir := newWorker(t, srv)
		id, err := bridge.RequestPublishPRBody(bdir, bridge.PRBodyRequest{Body: "fresh body"})
		require.NoError(t, err)

		sup.relayPublishPRBody(t.Context(), w)

		res, done, err := bridge.PublishedPRBody(bdir, id)
		require.NoError(t, err)
		require.True(t, done)
		assert.True(t, res.Failed)
		assert.Contains(t, res.Message, "read-back mismatch")
		assert.Empty(t, rep.bodies)
	})

	t.Run("path outside worktree is rejected", func(t *testing.T) {
		t.Parallel()

		srv := httptest.NewServer(http.NotFoundHandler())
		defer srv.Close()

		outside := filepath.Join(t.TempDir(), "secret.txt")
		require.NoError(t, os.WriteFile(outside, []byte("nope"), 0o600))

		sup, w, rep, bdir := newWorker(t, srv)
		id, err := bridge.RequestPublishPRBody(bdir, bridge.PRBodyRequest{Path: outside})
		require.NoError(t, err)

		sup.relayPublishPRBody(t.Context(), w)

		res, done, err := bridge.PublishedPRBody(bdir, id)
		require.NoError(t, err)
		require.True(t, done)
		assert.True(t, res.Failed)
		assert.Contains(t, res.Message, "inside the worktree")
		assert.Empty(t, rep.bodies)
	})
}
