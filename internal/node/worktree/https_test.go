package worktree

import (
	"net/http"
	"net/http/cgi" //nolint:gosec // the fake host runs git-http-backend; Httpoxy ended with Go 1.6.3
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// shortTempDir leaves the test's name out of the path: git on Windows dies of a $GIT_DIR over 220 characters, whatever
// core.longpaths says, and a mirror's clone folder takes 81 of them.
func shortTempDir(t *testing.T) string {
	t.Helper()

	dir, err := os.MkdirTemp("", "hy-") //nolint:usetesting // The test name in t.TempDir can exceed git's limit.
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	dir, err = filepath.EvalSymlinks(dir)
	require.NoError(t, err)

	return dir
}

// Scenario (issue #2930): a worker's Task cloned a repository over SSH on this node. A read-only review, which is
// refused the SSH key, then fetches the same mirror over HTTPS, with a token (a GitLab merge request's automatic review)
// or without one (a fork's), and never asks for ssh again.
func TestAReadOnlyReviewFetchesAnSSHMirrorOverHTTPS(t *testing.T) {
	t.Parallel()

	backend, err := exec.CommandContext(t.Context(), "git", "--exec-path").Output()
	if err != nil {
		t.Skip("git is not installed")
	}

	for _, token := range []string{"", "glpat-made-up"} {
		t.Run("token "+token, func(t *testing.T) {
			t.Parallel()

			dir := shortTempDir(t)
			origin(t, filepath.Join(dir, "origin"))
			upstream := filepath.ToSlash(filepath.Join(dir, "origin", "kl3inIT", "second-bite"))

			git := &cgi.Handler{
				Path: filepath.Join(strings.TrimSpace(string(backend)), "git-http-backend"),
				Env:  []string{"GIT_PROJECT_ROOT=" + filepath.ToSlash(filepath.Join(dir, "origin")), "GIT_HTTP_EXPORT_ALL=1"},
			}

			asked := make(chan string, 64)
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked <- r.Header.Get("Authorization")

				r.URL.Path = strings.Replace(r.URL.Path, "second-bite.git", "second-bite/.git", 1)
				git.ServeHTTP(w, r)
			}))
			t.Cleanup(srv.Close)

			https, err := SourceOf(strings.TrimPrefix(srv.URL, "https://"), "gitlab", "kl3inIT/second-bite", token)
			require.NoError(t, err)

			https.Env = append(https.Env, "GIT_SSL_NO_VERIFY=1")

			ssh, err := https.OverSSH("ssh://git@gitlab.company.example/kl3inIT/second-bite.git",
				[]string{"GIT_SSH_COMMAND=git-upload-pack '" + upstream + "' #", "GIT_SSH_VARIANT=simple"})
			require.NoError(t, err)

			m := Maker{Root: filepath.Join(dir, "node")}
			require.NoError(t, m.Ensure(t.Context(), ssh, "main", "tsk_1", filepath.Join(dir, "wt", "tsk_1")))
			assert.Empty(t, asked, "the first Task cloned over SSH")

			run(t, upstream, "commit", "-q", "--allow-empty", "-m", "second")

			review := filepath.Join(dir, "wt", "tsk_2")
			require.NoError(t, m.Ensure(t.Context(), https, "main", "tsk_2", review))
			assert.Equal(t, run(t, upstream, "rev-parse", "main"), run(t, review, "rev-parse", "HEAD"))
			assert.Equal(t, https.URL, run(t, review, "remote", "get-url", "origin"))
			require.NotEmpty(t, asked)
			assert.Equal(t, token != "", <-asked != "", "the token goes in the header, or none does")
		})
	}
}
