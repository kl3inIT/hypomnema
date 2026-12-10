//go:build linux || darwin

package shim

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// readyBytes is how many bytes the pipe f holds, ready to be read (the FIONREAD ioctl).
func readyBytes(f *os.File) (int, error) {
	conn, err := f.SyscallConn()
	if err != nil {
		return 0, fmt.Errorf("getting output pipe conn: %w", err)
	}
	var (
		n        int
		ioctlErr error
	)
	if err := conn.Control(func(fd uintptr) { n, ioctlErr = unix.IoctlGetInt(int(fd), fionread) }); err != nil {
		return 0, fmt.Errorf("controlling output pipe fd: %w", err)
	}
	if ioctlErr != nil {
		return 0, fmt.Errorf("reading output pipe size: %w", ioctlErr)
	}
	return n, nil
}
