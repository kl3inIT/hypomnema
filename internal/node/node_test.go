package node

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
)

// Scenario: installing a node. The token comes from a file and lands only in
// the private configuration; a wrong URL or a file without a token is refused.
func TestInitWritesAPrivateConfiguration(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	tokenFile := filepath.Join(dir, "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("hyn_abc123\n"), 0o600))

	require.NoError(t, Init(home, InitOptions{URL: "https://hypomnema.example/", TokenFile: tokenFile}))

	cfg, err := LoadConfig(home)
	require.NoError(t, err)
	assert.Equal(t, Config{
		URL: "https://hypomnema.example", Token: "hyn_abc123", WorktreeRoot: filepath.Join(home, "worktrees"),
		Disk: diskguard.DefaultPolicy(),
	}, cfg)

	if runtime.GOOS != "windows" {
		info, err := os.Stat(configPath(home))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

		info, err = os.Stat(home)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	}

	require.ErrorContains(t, Init(home, InitOptions{URL: "hypomnema.example", TokenFile: tokenFile}),
		"must be http(s)://host")

	notToken := filepath.Join(dir, "not-token")
	require.NoError(t, os.WriteFile(notToken, []byte("password"), 0o600))
	require.ErrorContains(t, Init(home, InitOptions{URL: "https://hypomnema.example", TokenFile: notToken}),
		"does not hold a node token")

	require.ErrorContains(t, Init(home, InitOptions{
		URL: "https://hypomnema.example", TokenFile: tokenFile, WorktreeRoot: "relative/dir",
	}), "must be absolute")

	_, err = LoadConfig(filepath.Join(dir, "elsewhere"))
	require.ErrorContains(t, err, "hypomnema-node init")
}

// Scenario: the desktop app pairs its computer (issue #2363). It hands the token over in the environment, so no file
// holds it but the node's own configuration, and configures the node for itself.
func TestInitForTheDesktopAppTakesTheTokenFromTheEnvironment(t *testing.T) {
	t.Parallel()

	home := filepath.Join(t.TempDir(), "Application Support", "Hypomnema", "Node")
	token := "hyp_node_v1_" + "abc"
	require.NoError(t, Init(home, InitOptions{URL: "http://127.0.0.1:4180", Token: token + "\n", App: true}))

	cfg, err := LoadConfig(home)
	require.NoError(t, err)
	assert.Equal(t, Config{
		URL: "http://127.0.0.1:4180", Token: token, WorktreeRoot: filepath.Join(home, "worktrees"),
		Disk: diskguard.DefaultPolicy(), App: true,
	}, cfg)

	entries, err := os.ReadDir(home)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "the configuration only")
}
