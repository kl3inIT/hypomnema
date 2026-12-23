// Package agentclitest makes the fake agent CLIs of the node's tests: a shell script where the system runs one, and
// on Windows, which runs no script as a command, a small program built once with its answers appended to its file.
package agentclitest

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

// marker is fakecli.Marker: the settings follow it at the end of the program's file.
const marker = "\n#fakecli "

// CLI is a fake CLI's file. version is what --version prints; "" makes --version fail with stderr on its standard
// error. refuses makes ACP's initialize fail, with stderr on its standard error. `work` runs it until it is stopped.
func CLI(t testing.TB, version, stderr string, refuses bool) []byte {
	t.Helper()

	if runtime.GOOS != "windows" {
		return script(version, stderr, refuses)
	}

	program, err := build()
	if err != nil {
		t.Fatalf("building the fake CLI: %v", err)
	}

	settings, err := json.Marshal(map[string]any{"version": version, "stderr": stderr, "refuses": refuses})
	if err != nil {
		t.Fatal(err)
	}

	return append(append(append([]byte{}, program...), marker...), settings...)
}

func script(version, stderr string, refuses bool) []byte {
	versionPart := fmt.Sprintf("echo %q", version)
	if version == "" {
		versionPart = `echo "` + stderr + `" >&2; exit 3`
	}

	acpPart := `read line; echo '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}'; sleep 5`
	if refuses {
		acpPart = `read line; echo "` + stderr + `" >&2; ` +
			`echo '{"jsonrpc":"2.0","id":1,"error":{"code":-32603,"message":"no"}}'; sleep 5`
	}

	return []byte("#!/bin/sh\ncase \"$1\" in\n" +
		"--version) " + versionPart + " ;;\n" +
		"acp) " + acpPart + " ;;\n" +
		"work) sleep 60 ;;\n" +
		"esac\n")
}

// build compiles fakecli once for the test binary and returns its file.
var build = sync.OnceValues(func() ([]byte, error) {
	_, self, _, ok := runtime.Caller(0)
	if !ok {
		return nil, fmt.Errorf("no source path")
	}

	dir, err := os.MkdirTemp("", "fakecli-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir) //nolint:errcheck // a test's scratch folder

	out := filepath.Join(dir, "fakecli.exe")
	//nolint:gosec // the test's own fake
	cmd := exec.CommandContext(context.Background(), "go", "build", "-o", out, ".")
	cmd.Dir = filepath.Join(filepath.Dir(self), "fakecli")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")

	if raw, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("%w: %s", err, raw)
	}

	return os.ReadFile(out) //nolint:gosec // just built
})
