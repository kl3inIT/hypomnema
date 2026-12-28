package bridge

import "time"

// transientRetryDelays bounds retries on transient Windows file sharing/access violations, from a concurrent atomic
// rename-over or a handle without FILE_SHARE_DELETE, such as an antivirus scan (~91 ms total; issue #2736).
var transientRetryDelays = []time.Duration{
	1 * time.Millisecond,
	2 * time.Millisecond,
	4 * time.Millisecond,
	8 * time.Millisecond,
	16 * time.Millisecond,
	20 * time.Millisecond,
	20 * time.Millisecond,
	20 * time.Millisecond,
}

func retryTransient(fn func() error, isTransient func(error) bool) error {
	err := fn()
	for _, delay := range transientRetryDelays {
		if err == nil || !isTransient(err) {
			return err
		}

		time.Sleep(delay)
		err = fn()
	}

	return err
}

func readFile(path string) ([]byte, error) {
	var raw []byte

	err := retryTransient(func() error {
		var rerr error
		raw, rerr = readFileOnce(path)

		return rerr
	}, isTransientFileErr)

	return raw, err
}

func renameFile(oldpath, newpath string) error {
	return retryTransient(func() error {
		return renameFileOnce(oldpath, newpath)
	}, isTransientFileErr)
}
