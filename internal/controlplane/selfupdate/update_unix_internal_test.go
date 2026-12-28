//go:build unix

package selfupdate

import (
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

// A process another goroutine forks holds a copy of the lock's descriptor until its exec: releasing the lock frees
// it all the same.
func TestTheUpdateLockIsFreeOnceReleasedThoughACopyOfItsDescriptorIsStillOpen(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "lock")

	unlock, err := lock(path)
	require.NoError(t, err)

	copied, err := syscall.Dup(descriptorOf(t, path))
	require.NoError(t, err)
	t.Cleanup(func() { _ = syscall.Close(copied) })

	unlock()

	again, err := lock(path)
	require.NoError(t, err)
	again()
}

// descriptorOf is the descriptor this process holds open on path.
func descriptorOf(t *testing.T, path string) int {
	t.Helper()

	var want, got syscall.Stat_t
	require.NoError(t, syscall.Stat(path, &want))

	for fd := range 4096 {
		if syscall.Fstat(fd, &got) == nil && got.Dev == want.Dev && got.Ino == want.Ino {
			return fd
		}
	}

	require.FailNow(t, "no descriptor is open on "+path)

	return -1
}
