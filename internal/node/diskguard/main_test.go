package diskguard

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestMain(tests *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == ScopedSubcommand {
		if err := ScopedExec(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}

	// Isolate the package from the host/CI runner's real user cache and Go env so no test can trim
	// ~/.cache/go-build while go test compiles other packages in parallel.
	home, err := os.MkdirTemp("", "diskguard-test-home-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for _, kv := range [][2]string{
		{"HOME", home},
		{"USERPROFILE", home},
		{"XDG_CACHE_HOME", filepath.Join(home, ".cache")},
		{"XDG_CONFIG_HOME", filepath.Join(home, ".config")},
		{"LocalAppData", filepath.Join(home, "AppData", "Local")},
		{"AppData", filepath.Join(home, "AppData", "Roaming")},
		{"GOCACHE", ""},
		{"GOMODCACHE", filepath.Join(home, "modules")},
		{"GOENV", "off"},
		{"GOLANGCI_LINT_CACHE", ""},
	} {
		if err := os.Setenv(kv[0], kv[1]); err != nil {
			_ = os.RemoveAll(home)
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}

	code := tests.Run()
	_ = os.RemoveAll(home)
	os.Exit(code)
}

// isolateCacheEnv points user home, user cache, and Go/golangci-lint cache env vars into home so a
// test calling Caches.Trim cannot touch the host's or another test's cache directories.
func isolateCacheEnv(t *testing.T, home string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("LocalAppData", filepath.Join(home, "AppData", "Local"))
	t.Setenv("AppData", filepath.Join(home, "AppData", "Roaming"))
	t.Setenv("GOCACHE", "")
	t.Setenv("GOMODCACHE", filepath.Join(home, "modules"))
	t.Setenv("GOENV", "off")
	t.Setenv("GOLANGCI_LINT_CACHE", "")
	disableGoTelemetry(t)
}

// disableGoTelemetry writes the telemetry mode file the go command reads from os.UserConfigDir()/go/telemetry,
// so the go command and its detached upload child write nothing under the test's TempDir that cleanup races with.
// No environment variable selects the mode: cmd/vendor/golang.org/x/telemetry/internal/telemetry/dir.go
// (Dir.Mode reads <dir>/mode; "off" suppresses all writes).
func disableGoTelemetry(t *testing.T) {
	t.Helper()
	cfg, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(cfg, "go", "telemetry")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "mode"), []byte("off"), 0o644); err != nil {
		t.Fatal(err)
	}
}
