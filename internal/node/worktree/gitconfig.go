package worktree

import (
	"os"
	"runtime"
)

// gitOptions are the -c options of every git the node runs on a repository. On Windows, git refuses a path longer
// than 260 characters unless core.longpaths is set (Git for Windows' FAQ, "Git cannot create a file or directory
// with a long path"); a mirror's clone folder and a Task's worktree under the node's home pass it.
func gitOptions(hooks bool) []string {
	var out []string
	if !hooks {
		out = append(out, "-c", "core.hooksPath="+os.DevNull)
	}

	if runtime.GOOS == "windows" {
		out = append(out, "-c", "core.longpaths=true")
	}

	return out
}
