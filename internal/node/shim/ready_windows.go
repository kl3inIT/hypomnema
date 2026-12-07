package shim

import "os"

// readyBytes is 0 on Windows, where a pipe takes no deadline so copyReady is never reached (issue #1727).
func readyBytes(*os.File) (int, error) { return 0, nil }
