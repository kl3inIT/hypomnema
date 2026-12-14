//go:build unix

package egress_test

import (
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

// unlisteningPort binds a loopback TCP socket without calling listen, so the
// kernel reserves the port for the test's lifetime while refusing connections
// to it.
func unlisteningPort(t *testing.T) uint16 {
	t.Helper()

	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, syscall.IPPROTO_TCP)
	require.NoError(t, err)
	syscall.CloseOnExec(fd)
	t.Cleanup(func() { _ = syscall.Close(fd) })

	require.NoError(t, syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}))

	sa, err := syscall.Getsockname(fd)
	require.NoError(t, err)

	sa4, ok := sa.(*syscall.SockaddrInet4)
	require.True(t, ok)
	require.Positive(t, sa4.Port)

	return uint16(sa4.Port) //nolint:gosec // A bound IPv4 socket's port.
}
