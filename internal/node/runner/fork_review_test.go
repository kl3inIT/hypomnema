package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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

// Scenario (issue #2477, row 3): a fork reviewer's process receives the read-only App token as GH_TOKEN, the token
// never reaches a log or the prompt, and a worker's own PR review does not receive GH_TOKEN in its process env.
func TestAForkReviewGetsReadOnlyGHTokenNeverLogged(t *testing.T) {
	t.Parallel()

	origin := t.TempDir()
	repo := filepath.Join(origin, "kl3inIT", "second-bite")
	require.NoError(t, os.MkdirAll(repo, 0o700))
	gitRun(t, repo, "init", "-q", "-b", "main")
	gitRun(t, repo, "commit", "-q", "--allow-empty", "-m", "first")

	const secretToken = "ghs_readonly_fork_review_fixture" //nolint:gosec // G101: test fixture, not a credential

	runOne := func(t *testing.T, forkReview, readOnly bool) ([]string, string) {
		t.Helper()

		var logs bytes.Buffer
		g := newRig(t, "success")
		g.sup.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		g.sup.Worktrees = worktree.Maker{Root: t.TempDir(), URL: filepath.ToSlash(origin) + "/%s"}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != agenttool.PathGitHubToken {
				http.NotFound(w, r)

				return
			}

			_ = json.NewEncoder(w).Encode(agenttool.GitHubToken{
				Token: secretToken, ExpiresAt: time.Now().Add(time.Hour),
			})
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

		assert.NotContains(t, logs.String(), secretToken, "GH_TOKEN must never reach a log")
		assert.NotContains(t, Prompt(d), secretToken, "GH_TOKEN must never reach the prompt/spec")

		return rt.hostEnv, logs.String()
	}

	publicForkEnv, _ := runOne(t, true, true)
	assert.Contains(t, publicForkEnv, "GH_TOKEN="+secretToken, "a public fork review must receive GH_TOKEN")

	privateForkEnv, _ := runOne(t, true, false)
	assert.Contains(t, privateForkEnv, "GH_TOKEN="+secretToken, "a private fork review must also receive GH_TOKEN")

	ownReviewEnv, _ := runOne(t, false, false)
	for _, kv := range ownReviewEnv {
		assert.False(t, strings.HasPrefix(kv, "GH_TOKEN="),
			"a worker's own PR review must not receive GH_TOKEN directly in its env")
	}
}
