//go:build linux

package runner

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// Scenario (issue #2577, review of PR #2696): a run directory as node versions
// before shim.identity (2026-11-19, fd8f56042012) left it: shim.pid and a
// confirmed exit.json, no identity. Those workers ran before Dispatch scopes
// existed (2026-11-28, b33ddf892), outside any scope, and the old shim wrote
// exit.json once its direct child ended, while that child's children could
// live on in the worktree. Neither the Dispatch's named scope, empty or never
// made, nor the exit record proves them gone, so the directory is kept.
func TestALegacyRunDirectoryIsKeptWhateverItsNamedScopeSays(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		scope func(t *testing.T, scope string)
	}{
		{name: "named scope empty", scope: func(*testing.T, string) {}},
		{name: "named scope never made", scope: func(t *testing.T, scope string) {
			require.NoError(t, os.RemoveAll(scope))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			id := platform.NewID("dsp")
			scope := fakeScope(t, id, false)
			tc.scope(t, scope)
			home, err := filepath.EvalSymlinks(t.TempDir())
			require.NoError(t, err)
			sup := newTestSupervisor(t, &Supervisor{Home: home, scopes: &fakeScopes{dir: scope, heldVerified: true}})
			dir := sup.dir(id)
			require.NoError(t, os.MkdirAll(filepath.Join(dir, "tmp"), 0o750))
			require.NoError(t, os.WriteFile(filepath.Join(dir, shim.PIDFile), []byte(strconv.Itoa(424242)), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(dir, shim.ExitFile), []byte(`{"code":1}`), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(dir, shim.JournalFile), []byte("{}\n"), 0o600))

			assert.False(t, sup.Stopped(id, false))
			require.ErrorIs(t, sup.CheckStopped(id, false), diskguard.ErrStopUnproven)
			require.ErrorIs(t, sup.CleanTemp(t.Context(), id), diskguard.ErrStopUnproven)
			require.ErrorIs(t, sup.CleanRunDir(t.Context(), id), diskguard.ErrStopUnproven)
			assert.DirExists(t, filepath.Join(dir, "tmp"))
			assert.FileExists(t, filepath.Join(dir, shim.JournalFile))
		})
	}
}
