//go:build windows

package bridge

import (
	"errors"
	"io"
	"os"
	"syscall"
)

const errSharingViolation = syscall.Errno(32)

func isTransientFileErr(err error) bool {
	return errors.Is(err, errSharingViolation) || errors.Is(err, syscall.ERROR_ACCESS_DENIED)
}

// readFileOnce opens path with FILE_SHARE_DELETE so a concurrent atomic rename-over does not
// fail with a sharing violation on Windows (issue #2736).
func readFileOnce(path string) ([]byte, error) {
	if path == "" {
		return nil, &os.PathError{Op: "open", Path: path, Err: syscall.ENOENT}
	}

	namep, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}

	const shareAll = syscall.FILE_SHARE_READ | syscall.FILE_SHARE_WRITE | syscall.FILE_SHARE_DELETE

	h, err := syscall.CreateFile(
		namep,
		syscall.GENERIC_READ,
		shareAll,
		nil,
		syscall.OPEN_EXISTING,
		syscall.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}

	f := os.NewFile(uintptr(h), path)
	defer func() { _ = f.Close() }()

	return io.ReadAll(f)
}
