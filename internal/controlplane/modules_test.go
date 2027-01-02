package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/module"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

const (
	repository = "github.com/kl3inIT/hypomnema/"
	modulesDir = "internal/controlplane/modules/"
	modulesGo  = "internal/controlplane/modules.go"
)

// Boundary (issue #3062): only the list names a module, and no module imports another, tests included.
func TestOnlyTheListImportsAModule(t *testing.T) {
	t.Parallel()

	root, err := filepath.Abs("../..")
	require.NoError(t, err)

	files, listed := 0, 0

	require.NoError(t, filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if d.IsDir() {
			if path != root && (d.Name() == "node_modules" || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}

			return nil
		}

		if filepath.Ext(path) != ".go" {
			return nil
		}

		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}

		rel = filepath.ToSlash(rel)

		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}

		files++

		for _, spec := range file.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}

			theirs, ok := strings.CutPrefix(imported, repository+modulesDir)
			if !ok {
				continue
			}

			if rel == modulesGo {
				listed++

				continue
			}

			name, _, _ := strings.Cut(theirs, "/")
			assert.True(t, strings.HasPrefix(rel, modulesDir+name+"/"),
				"%s imports %s: only %s names a module, and no module imports another", rel, imported, modulesGo)
		}

		return nil
	}))

	assert.Greater(t, files, 1000, "the whole repository was read")
	assert.Len(t, Modules(), listed, "one import a module in %s", modulesGo)
}

// Boundary (issue #3062): with an empty list the control plane builds and links no module, so a feature goes with its
// folder and its line.
func TestTheControlPlaneBuildsWithNoModule(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	empty := filepath.Join(dir, "modules.go")
	require.NoError(t, os.WriteFile(empty, []byte(`package controlplane

import "`+repository+`internal/controlplane/module"

func Modules() []module.Module { return nil }
`), 0o600))

	list, err := filepath.Abs("modules.go")
	require.NoError(t, err)
	overlay, err := json.Marshal(map[string]any{"Replace": map[string]string{list: empty}})
	require.NoError(t, err)
	overlayFile := filepath.Join(dir, "overlay.json")
	require.NoError(t, os.WriteFile(overlayFile, overlay, 0o600))

	run := func(args ...string) string {
		var stderr bytes.Buffer

		cmd := exec.CommandContext(t.Context(), "go", args...) //nolint:gosec // The test's own arguments.
		cmd.Dir, cmd.Stderr = "../..", &stderr
		out, err := cmd.Output()
		require.NoError(t, err, stderr.String())

		return string(out)
	}

	run("build", "-overlay", overlayFile, "./internal/controlplane", "./cmd/hypomnema")

	deps := strings.Fields(run("list", "-deps", "-overlay", overlayFile, "./cmd/hypomnema"))
	assert.Contains(t, deps, repository+"internal/controlplane")
	assert.NotContains(t, strings.Join(deps, "\n"), repository+modulesDir)
}

// served starts the control plane with these modules, cancels it once it listens and returns its log and its end.
func served(t *testing.T, mods []module.Module) (string, error) {
	t.Helper()

	path := sqlitetest.Migrated(t, orchestration.Migrate)
	cfg, err := LoadConfig(func(name string) string {
		return map[string]string{"HYPOMNEMA_DATABASE_PATH": path, "HYPOMNEMA_BROWSER": "0"}[name]
	})
	require.NoError(t, err)

	cfg.HTTPAddr, cfg.FFmpegOff = "127.0.0.1:0", true
	cfg.Getenv = func(string) string { return "0" } // The modules install nothing.

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	log := &untilStarted{started: cancel}
	err = serve(ctx, cfg, log, mods)

	return log.String(), err
}

// untilStarted is the control plane's log, which calls started at its "server started" line.
type untilStarted struct {
	lockedLog

	started func()
}

func (l *untilStarted) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("platform.server.started")) {
		l.started()
	}

	return l.lockedLog.Write(p)
}

// Scenario (issue #3062): the control plane starts, serves and stops cleanly with every module, without each of them,
// and with none.
func TestItStartsWithoutEachModule(t *testing.T) {
	t.Parallel()

	lists := map[string][]module.Module{"all": Modules(), "none": nil}
	for i, m := range Modules() {
		lists["without "+m.ID] = slices.Delete(slices.Clone(Modules()), i, i+1)
	}

	for name, mods := range lists {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			log, err := served(t, mods)
			require.NoError(t, err)
			assert.Contains(t, log, "platform.server.started")
			assert.NotContains(t, log, "builtin_skills_failed")
		})
	}
}

func madeUpModule(id string, open func(context.Context, module.Host) (module.Parts, error)) module.Module {
	return module.Module{
		ID: id, Family: agenttool.ToolFamily{Name: id, Pattern: id + "_*", Tools: []string{id + "_tool"}, InOffer: true},
		Skill: fstest.MapFS{"SKILL.md": {Data: []byte("---\nname: " + id + "\ndescription: d.\n---\nbody")}},
		Open:  open,
	}
}

// Scenario (issue #3062): a second module with an ID stops the start before anything is opened, and so does a module
// that does not open, both by name.
func TestARepeatedIDOrAModuleThatDoesNotOpenStopsTheStart(t *testing.T) {
	t.Parallel()

	opened := false
	open := func(context.Context, module.Host) (module.Parts, error) {
		opened = true

		return module.Parts{}, errors.New("no store")
	}

	log, err := served(t, []module.Module{
		madeUpModule("first", open), madeUpModule("twin", open), madeUpModule("twin", open),
	})
	require.ErrorContains(t, err, `two modules are named "twin"`)
	assert.False(t, opened)
	assert.Empty(t, log)

	_, err = served(t, []module.Module{madeUpModule("broken", open)})
	require.ErrorContains(t, err, "opening the module broken: no store")
}

// Scenario (issue #3062): the core starts a module's loop, cancels it and waits for its end; and "muse" answers
// nothing where this control plane has no Muse pool, as any other name does.
func TestTheCoreEndsAModulesLoop(t *testing.T) {
	t.Parallel()

	var ended atomic.Bool

	log, err := served(t, []module.Module{madeUpModule("looper",
		func(_ context.Context, h module.Host) (module.Parts, error) {
			assert.Nil(t, h.Service("muse"))
			assert.Nil(t, h.Service("another"))
			assert.Nil(t, h.Vault, "no vault key is set")
			assert.Nil(t, h.Browser, "the shared browser is off")
			assert.NotNil(t, h.Treg)
			assert.NotNil(t, h.DB)

			return module.Parts{
				API: clientapi.Feature{Mount: func(clientapi.Mount) {}}, Tools: []agentapi.ModuleTool{{Name: "looper_tool"}},
				Run: func(ctx context.Context) {
					<-ctx.Done()
					time.Sleep(2 * time.Second) // Longer than the rest of the stop takes.
					ended.Store(true)
				},
			}, nil
		})})
	require.NoError(t, err)
	assert.True(t, ended.Load(), "serve returned before the loop ended: %s", log)
}
