//go:build unix

package runner

import (
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/bridge"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Scenario (issue #2848): the path a worker names is a FIFO no one writes to, or a link out of the worktree. The node
// refuses both, and never waits on the FIFO: its tail loop relays every worker's requests.
func TestRelayPublishPRBodyRefusesWhatIsNotAFileOfTheWorktree(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		make func(t *testing.T, path string)
		want string
	}{
		{"a FIFO", func(t *testing.T, path string) {
			t.Helper()
			require.NoError(t, syscall.Mkfifo(path, 0o600))
			// A reader blocked on the FIFO is let go, so a failing run leaves none behind.
			t.Cleanup(func() {
				if f, err := os.OpenFile(path, os.O_RDWR, 0); err == nil { //nolint:gosec // the test's own FIFO
					_ = f.Close()
				}
			})
		}, "not a regular file"},
		{"a link to a FIFO", func(t *testing.T, path string) {
			t.Helper()
			require.NoError(t, syscall.Mkfifo(path+".fifo", 0o600))
			require.NoError(t, os.Symlink(filepath.Base(path)+".fifo", path))
			t.Cleanup(func() {
				if f, err := os.OpenFile(path+".fifo", os.O_RDWR, 0); err == nil { //nolint:gosec // the test's own FIFO
					_ = f.Close()
				}
			})
		}, "not a regular file"},
		{"a directory", func(t *testing.T, path string) {
			t.Helper()
			require.NoError(t, os.Mkdir(path, 0o700))
		}, "not a regular file"},
		{"a link out of the worktree", func(t *testing.T, path string) {
			t.Helper()
			secret := filepath.Join(t.TempDir(), "secret.txt")
			require.NoError(t, os.WriteFile(secret, []byte("nope"), 0o600))
			require.NoError(t, os.Symlink(secret, path))
		}, "inside the worktree"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			runDir := t.TempDir()
			bdir := bridge.Dir(runDir)
			require.NoError(t, bridge.EnablePublishPRBody(bdir))

			rep := &bodyCaptureReporter{}
			w := &Worker{id: "dsp_1", dir: runDir, r: rep, logger: slog.New(slog.DiscardHandler), offer: nodeproto.Offer{
				DispatchID: "dsp_1", TaskID: "tsk_1", RepoHost: githost.GitHubHost, RepoKind: string(githost.GitHub),
				Repo: "kl3inIT/hypomnema", RepoToken: "tok_1", Worktree: t.TempDir(),
			}}
			sup := newTestSupervisor(t, &Supervisor{HTTP: &http.Client{}})

			tc.make(t, filepath.Join(w.offer.Worktree, "pr-body.md"))
			id, err := bridge.RequestPublishPRBody(bdir, bridge.PRBodyRequest{Path: "pr-body.md"})
			require.NoError(t, err)

			relayed := make(chan struct{})

			go func() {
				defer close(relayed)
				sup.relayPublishPRBody(t.Context(), w)
			}()

			select {
			case <-relayed:
			case <-time.After(5 * time.Second):
				require.Fail(t, "the node waits on the path")
			}

			res, done, err := bridge.PublishedPRBody(bdir, id)
			require.NoError(t, err)
			require.True(t, done)
			assert.True(t, res.Failed)
			assert.Contains(t, res.Message, tc.want)
			assert.Empty(t, rep.bodies)
		})
	}
}
