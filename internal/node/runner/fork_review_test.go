package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/githubapp"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/node/worktree"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

type captureEnvRuntime struct {
	base    Runtime
	hostEnv []string
}

func (c *captureEnvRuntime) Prepare(ctx context.Context, d statedb.Dispatch) (Launch, error) {
	l, err := c.base.Prepare(ctx, d)
	if err != nil {
		return Launch{}, err
	}

	orig := l.Write
	l.Write = func(dir string, hostEnv []string) (shim.Spec, error) {
		c.hostEnv = append([]string(nil), hostEnv...)

		return orig(dir, hostEnv)
	}

	return l, nil
}

func (c *captureEnvRuntime) Adopted(state []byte) Turn { return c.base.Adopted(state) }

// Scenario (issues #2477, #2485): a fork reviewer's process does not keep a stale launch-time GH_TOKEN in its env
// (which would prevent the gh wrapper from refreshing it); instead it gets the gh wrapper on PATH with the agent API
// URL and key so each gh call fetches a fresh read-only token, and no token ever reaches a log or the prompt.
func TestAForkReviewRefreshesReadOnlyGHTokenNeverLogged(t *testing.T) {
	t.Parallel()

	origin := t.TempDir()
	repo := filepath.Join(origin, "kl3inIT", "second-bite")
	require.NoError(t, os.MkdirAll(repo, 0o700))
	gitRun(t, repo, "init", "-q", "-b", "main")
	gitRun(t, repo, "commit", "-q", "--allow-empty", "-m", "first")

	const secretPrefix = "ghs_readonly_fork_review_fixture_" //nolint:gosec // G101: test fixture, not a credential

	runOne := func(t *testing.T, forkReview, readOnly bool) ([]string, *httptest.Server) {
		t.Helper()

		var (
			logs  bytes.Buffer
			calls atomic.Int32
		)
		g := newRig(t, "success")
		g.sup.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		g.sup.Worktrees = worktree.Maker{Root: t.TempDir(), URL: filepath.ToSlash(origin) + "/%s"}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != agenttool.PathGitHubToken {
				http.NotFound(w, r)

				return
			}

			n := calls.Add(1)
			if err := json.NewEncoder(w).Encode(agenttool.GitHubToken{
				Token: fmt.Sprintf("%s%d", secretPrefix, n), ExpiresAt: time.Now().Add(time.Hour),
			}); err != nil {
				t.Error(err)
			}
		}))
		t.Cleanup(server.Close)

		d := g.dispatch()
		d.Offer.Profile = "reviewer"
		d.Offer.GitHubApp = true
		d.Offer.ForkReview = forkReview
		d.Offer.ReadOnly = readOnly
		d.Offer.Repo, d.Offer.RepoHost, d.Offer.RepoKind, d.Offer.Base = "kl3inIT/second-bite", "github.com", "github", "main"
		g.sup.URL, d.Offer.AgentKey = server.URL, "the-dispatch-key"

		rt := &captureEnvRuntime{base: g.rt}
		report := newReporter()
		require.NoError(t, g.sup.Start(t.Context(), rt, d, report))
		t.Cleanup(func() { _ = shim.KillRecorded(g.sup.dir("dsp_1")) })
		require.Eventually(t, func() bool { return report.startedCount() == 1 }, 20*time.Second, 20*time.Millisecond)
		g.sup.Stop("dsp_1")
		report.wait(t)

		assert.NotContains(t, logs.String(), secretPrefix, "GH_TOKEN must never reach a log")
		assert.NotContains(t, Prompt(d), secretPrefix, "GH_TOKEN must never reach the prompt/spec")

		return rt.hostEnv, server
	}

	checkRefreshes := func(t *testing.T, env []string, server *httptest.Server, label string) {
		t.Helper()

		var apiURL, apiKey, pathVal string
		for _, kv := range env {
			assert.False(t, strings.HasPrefix(kv, "GH_TOKEN="),
				"%s must not pin a static GH_TOKEN in process env", label)
			if v, ok := strings.CutPrefix(kv, agenttool.EnvURL+"="); ok {
				apiURL = v
			}
			if v, ok := strings.CutPrefix(kv, agenttool.EnvKey+"="); ok {
				apiKey = v
			}
			if v, ok := strings.CutPrefix(kv, "PATH="); ok {
				pathVal = v
			}
		}

		assert.Equal(t, server.URL, apiURL, "%s must receive agent API URL for gh wrapper", label)
		assert.Equal(t, "the-dispatch-key", apiKey, "%s must receive agent API key for gh wrapper", label)
		assert.Contains(t, pathVal, "github-bin", "%s must prepend github-bin wrapper dir to PATH", label)

		client := githubapp.Client{URL: apiURL, Key: apiKey, HTTP: server.Client()}
		tok1, err := client.Token(t.Context())
		require.NoError(t, err)
		tok2, err := client.Token(t.Context())
		require.NoError(t, err)
		assert.NotEqual(t, tok1, tok2, "%s must fetch a fresh token on each wrapper call", label)
	}

	publicForkEnv, publicSrv := runOne(t, true, true)
	checkRefreshes(t, publicForkEnv, publicSrv, "a public fork review")

	privateForkEnv, privateSrv := runOne(t, true, false)
	checkRefreshes(t, privateForkEnv, privateSrv, "a private fork review")

	ownReviewEnv, ownSrv := runOne(t, false, false)
	checkRefreshes(t, ownReviewEnv, ownSrv, "a worker's own PR review")
}
