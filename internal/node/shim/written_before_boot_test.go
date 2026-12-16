package shim

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario (issue #2577): only a legacy directory's regular shim.pid written long before the boot proves the stop,
// and only on Linux; a directory with shim.identity, a missing shim.pid or one that is a symlink proves nothing.
func TestWrittenBeforeBoot(t *testing.T) {
	t.Parallel()

	long := time.Unix(365*24*3600, 0)
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, dir string)
		proof bool
	}{
		{name: "old shim.pid", setup: func(t *testing.T, dir string) { writeOld(t, filepath.Join(dir, PIDFile), long) },
			proof: runtime.GOOS == "linux"},
		{name: "new shim.pid", setup: func(t *testing.T, dir string) {
			require.NoError(t, os.WriteFile(filepath.Join(dir, PIDFile), []byte("1"), 0o600))
		}},
		{name: "no shim.pid", setup: func(*testing.T, string) {}},
		{name: "with shim.identity", setup: func(t *testing.T, dir string) {
			writeOld(t, filepath.Join(dir, PIDFile), long)
			require.NoError(t, os.WriteFile(filepath.Join(dir, identityFile), nil, 0o600))
		}},
		{name: "shim.pid a symlink", setup: func(t *testing.T, dir string) {
			if runtime.GOOS == "windows" {
				t.Skip("symlinks need a privilege on Windows")
			}
			target := filepath.Join(t.TempDir(), "pid")
			writeOld(t, target, long)
			require.NoError(t, os.Symlink(target, filepath.Join(dir, PIDFile)))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			tc.setup(t, dir)
			assert.Equal(t, tc.proof, WrittenBeforeBoot(dir))
		})
	}
}

func writeOld(t *testing.T, path string, at time.Time) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte("1"), 0o600))
	require.NoError(t, os.Chtimes(path, at, at))
}
