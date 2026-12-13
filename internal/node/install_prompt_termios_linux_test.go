//go:build linux

package node

import "golang.org/x/sys/unix"

func terminalEchoOff(fd int) (bool, error) {
	t, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		return false, err
	}

	return t.Lflag&unix.ECHO == 0, nil
}
