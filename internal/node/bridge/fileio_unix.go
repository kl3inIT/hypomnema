//go:build !windows

package bridge

import "os"

func readFileOnce(path string) ([]byte, error) {
	return os.ReadFile(path) //nolint:gosec // bridge's own file, validated by caller
}

func isTransientFileErr(error) bool { return false }
