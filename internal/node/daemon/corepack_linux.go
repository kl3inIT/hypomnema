package daemon

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// corepackLaunchers are the commands corepack installs (nodejs/corepack config.json, sources/commands/Enable.ts).
var corepackLaunchers = []string{"corepack", "npm", "npx", "pnpm", "pnpx", "yarn", "yarnpkg"}

// corepackUse is what a process shows of the package manager corepack runs in it. Corepack loads that into its own
// Node process and changes only the JavaScript process.argv (corepackUtils.ts:452-473), so /proc names corepack's
// launcher and never the install; which version runs cannot be told, and every install of the home counts as used
// (issue #2961).
type corepackUse struct {
	// npmOnly says that the process shows npm's title, "npm install", in place of its command line, whether corepack
	// or something else started that npm.
	npmOnly bool
	// homes are the paths of the process's corepack home; none when its environment cannot be read.
	homes []string
}

// corepackUseOf reads the process at proc, whose command line is cmdline. ok is false when it runs no corepack that
// could use this user's caches: a process of another user, such as a container's, whose environment cannot be read
// has its own.
func corepackUseOf(proc string, cmdline []byte) (use corepackUse, ok bool) {
	args := strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00")
	switch {
	case args[0] == "npm" || strings.HasPrefix(args[0], "npm "):
		use.npmOnly = true
	case !slices.ContainsFunc(args, func(arg string) bool { return isCorepackLauncher(proc, arg) }):
		return corepackUse{}, false
	}
	environ, err := os.ReadFile(filepath.Join(proc, "environ")) //nolint:gosec // a process's own record
	if err != nil {
		info, statErr := os.Stat(proc)
		if statErr != nil {
			return corepackUse{}, false
		}
		stat, isStat := info.Sys().(*syscall.Stat_t)
		return use, isStat && int(stat.Uid) == os.Getuid()
	}
	if home := corepackHome(environ); home != "" {
		use.homes = append(use.homes, home)
		if resolved, err := filepath.EvalSymlinks(home); err == nil && resolved != home {
			use.homes = append(use.homes, resolved)
		}
	}
	return use, true
}

// isCorepackLauncher says whether arg of the process at proc is one of corepack's commands: a file of its dist
// directory, or a link to one, as `corepack enable` makes them.
func isCorepackLauncher(proc, arg string) bool {
	name := filepath.Base(arg)
	name = strings.TrimSuffix(name, filepath.Ext(name))
	if !slices.Contains(corepackLaunchers, name) {
		return false
	}
	path := arg
	if !filepath.IsAbs(path) {
		cwd, err := os.Readlink(filepath.Join(proc, "cwd"))
		if err != nil {
			return false
		}
		path = filepath.Join(cwd, path)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		// A launcher replaced since the process started may still be corepack's; a bare word is only an argument.
		return errors.Is(err, fs.ErrNotExist) && strings.ContainsRune(arg, filepath.Separator)
	}
	dist := filepath.Dir(resolved)
	return filepath.Base(dist) == "dist" && filepath.Base(filepath.Dir(dist)) == "corepack"
}

// corepackHome is the corepack home of a process with this environment (folderUtils.ts, getCorepackHomeFolder).
func corepackHome(environ []byte) string {
	values := map[string]string{}
	for entry := range bytes.SplitSeq(environ, []byte{0}) {
		if key, value, found := strings.Cut(string(entry), "="); found {
			values[key] = value
		}
	}
	switch {
	case values["COREPACK_HOME"] != "":
		return filepath.Clean(values["COREPACK_HOME"])
	case values["XDG_CACHE_HOME"] != "":
		return filepath.Join(values["XDG_CACHE_HOME"], "node", "corepack")
	case values["HOME"] != "":
		return filepath.Join(values["HOME"], ".cache", "node", "corepack")
	}
	return ""
}

// uses says whether dir is, holds or lies in an install this process may be running.
func (use corepackUse) uses(dir string) bool {
	if len(use.homes) == 0 {
		return strings.Contains(dir+"/", "/corepack/")
	}
	return slices.ContainsFunc(use.homes, func(home string) bool {
		installs := filepath.Join(home, "v1")
		if use.npmOnly {
			installs = filepath.Join(installs, "npm")
		}
		return inside(installs, dir) || inside(dir, installs)
	})
}
