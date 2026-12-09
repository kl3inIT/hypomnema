package diskguard

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

var isolatedTestRoot string

// TestMain handles scoped cleanup subprocesses and isolates os.UserCacheDir() and Go/lint cache environment variables
// into a temporary directory for the entire diskguard test binary so tests calling Caches.Trim under disk pressure
// (including t.Parallel() tests) never touch the host's real ~/.cache/go-build (issue #2482).
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == ScopedSubcommand {
		if err := ScopedExec(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}

	tmp, err := os.MkdirTemp("", "diskguard-test-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "creating diskguard test temp dir: %v\n", err)
		os.Exit(1)
	}

	if resolved, evalErr := filepath.EvalSymlinks(tmp); evalErr == nil {
		tmp = resolved
	}

	isolatedTestRoot = tmp
	cacheDir := filepath.Join(tmp, "cache")

	for _, kv := range [][2]string{
		{"HOME", tmp},
		{"XDG_CACHE_HOME", cacheDir},
		{"LOCALAPPDATA", cacheDir},
		{"GOCACHE", filepath.Join(cacheDir, "go-build")},
		{"GOLANGCI_LINT_CACHE", filepath.Join(cacheDir, "golangci-lint")},
	} {
		if setErr := os.Setenv(kv[0], kv[1]); setErr != nil {
			fmt.Fprintf(os.Stderr, "setting %s: %v\n", kv[0], setErr)
			_ = os.RemoveAll(tmp)
			os.Exit(1)
		}
	}

	code := m.Run()
	_ = os.RemoveAll(tmp)
	os.Exit(code)
}

func TestUserCacheDirIsIsolatedFromHost(t *testing.T) {
	t.Parallel()

	dir, err := os.UserCacheDir()
	require.NoError(t, err)

	rel, err := filepath.Rel(isolatedTestRoot, dir)
	require.NoError(t, err)
	require.False(t, rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)),
		"os.UserCacheDir() %q must stay inside isolated test root %q", dir, isolatedTestRoot)
}
