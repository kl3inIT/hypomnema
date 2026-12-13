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

// legacyCase is a run directory as node versions before shim.identity (landed
// 2026-11-19, fd8f56042012) left it: shim.pid and a confirmed exit.json, no
// shim.identity, no launched/adopted marker (issue #2577). Its worker cannot
// be alive in its scope when the scope is empty, but without an identity
// shim.Proof stops at "the shim's recorded identity cannot be read" and the
// cleanup kept such directories forever.
type legacyCase struct {
	sup    *Supervisor
	dir    string
	scope  string
	scopes *fakeScopes
	id     string
}

func newLegacyCase(t *testing.T, populated bool) *legacyCase {
	t.Helper()

	id := platform.NewID("dsp")
	scope := fakeScope(t, id, populated)
	scopes := &fakeScopes{dir: scope, heldVerified: true}
	home, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	sup := newTestSupervisor(t, &Supervisor{Home: home, scopes: scopes})
	dir := sup.dir(id)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "tmp"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, shim.PIDFile), []byte(strconv.Itoa(424242)), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, shim.ExitFile), []byte(`{"code":1}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, shim.JournalFile), []byte("{}\n"), 0o600))

	return &legacyCase{sup: sup, dir: dir, scope: scope, scopes: scopes, id: id}
}

// Scenario (issue #2577): a legacy run directory (shim.pid, confirmed
// exit.json, no shim.identity) whose named scope is empty is proven stopped,
// so its temp and run directories can go instead of being kept at every sweep.
func TestALegacyRunDirectoryWithAnEmptyScopeIsProvenStopped(t *testing.T) {
	t.Parallel()

	c := newLegacyCase(t, false)

	assert.True(t, c.sup.Stopped(c.id, false))
	require.NoError(t, c.sup.CleanTemp(t.Context(), c.id))
	assert.NoDirExists(t, filepath.Join(c.dir, "tmp"))

	require.NoError(t, c.sup.CleanRunDir(t.Context(), c.id))
	assert.NoFileExists(t, filepath.Join(c.dir, shim.JournalFile), "the journal is freed")
	require.NoError(t, c.sup.CheckStopped(c.id, false), "still proven stopped after the free")
}

// Scenario (issue #2577): the same legacy directory keeps everything while a
// process is still in its scope, or its exit was never confirmed, or it has
// no exit at all: an empty scope plus a confirmed exit is the whole proof.
func TestALegacyRunDirectoryWithoutTheWholeProofIsKept(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, c *legacyCase)
		why   string
	}{
		{name: "scope still holds a process", why: "scope", setup: func(t *testing.T, c *legacyCase) {}},
		{name: "unconfirmed exit", why: "exit", setup: func(t *testing.T, c *legacyCase) {
			require.NoError(t, os.WriteFile(filepath.Join(c.dir, shim.ExitFile),
				[]byte(`{"code":1,"unconfirmed":true}`), 0o600))
		}},
		{name: "no exit record", why: "exit", setup: func(t *testing.T, c *legacyCase) {
			require.NoError(t, os.Remove(filepath.Join(c.dir, shim.ExitFile)))
		}},
		{name: "scopes off", why: strictReason, setup: func(t *testing.T, c *legacyCase) {
			c.scopes.off = true
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			c := newLegacyCase(t, tc.why == "scope")
			tc.setup(t, c)

			assert.False(t, c.sup.Stopped(c.id, false))
			err := c.sup.CleanTemp(t.Context(), c.id)
			require.ErrorIs(t, err, diskguard.ErrStopUnproven)
			assert.Contains(t, err.Error(), tc.why)
			assert.DirExists(t, filepath.Join(c.dir, "tmp"))
		})
	}
}

// Scenario (issue #2577): a run directory that has an identity it cannot read
// (present but corrupt) is not legacy: the scope-and-exit proof never applies
// to it, whatever its exit says.
func TestACorruptIdentityNeverProvesALegacyStop(t *testing.T) {
	t.Parallel()

	c := newLegacyCase(t, false)
	require.NoError(t, os.WriteFile(filepath.Join(c.dir, "shim.identity"), []byte("not json"), 0o600))

	assert.False(t, c.sup.Stopped(c.id, false))
	err := c.sup.CleanTemp(t.Context(), c.id)
	require.ErrorIs(t, err, diskguard.ErrStopUnproven)
	assert.DirExists(t, filepath.Join(c.dir, "tmp"))
}

// Scenario (issue #2577, review of PR #2696): every worker from before
// shim.identity (2026-11-19) ran before Dispatch scopes existed (2026-11-28,
// b33ddf892), outside any scope, and the old shim wrote exit.json once its
// direct child ended, while children of that worker could live on in the
// worktree. A scope that was never made reads as gone, so a gone named scope
// proves nothing: the directory is kept.
func TestALegacyRunDirectoryWithAGoneScopeIsKept(t *testing.T) {
	t.Parallel()

	c := newLegacyCase(t, false)
	require.NoError(t, os.RemoveAll(c.scope))

	assert.False(t, c.sup.Stopped(c.id, false))
	err := c.sup.CheckStopped(c.id, false)
	require.ErrorIs(t, err, diskguard.ErrStopUnproven)
	require.ErrorIs(t, c.sup.CleanTemp(t.Context(), c.id), diskguard.ErrStopUnproven)
	assert.DirExists(t, filepath.Join(c.dir, "tmp"))
}
