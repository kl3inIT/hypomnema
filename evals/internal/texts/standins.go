package texts

import "github.com/kl3inIT/hypomnema/evals/evalkit"

// The runtimes' own tools are not Hypomnema's text: Claude Code, Codex, agy, omp and pi each bring their own shell
// and file tools, with their own descriptions. The evals give every model the same plain stand-ins, so a score
// moves only with Hypomnema's texts.

func object(props map[string]any, required ...string) map[string]any {
	return map[string]any{"type": "object", "properties": props, "required": required}
}

func str(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}

// WorkerShellTools are a worker CLI's shell and file tools.
func WorkerShellTools() []evalkit.Tool {
	return []evalkit.Tool{
		{
			Name:        "bash",
			Description: "Run a shell command in the worktree and return its output.",
			Parameters:  object(map[string]any{"command": str("The command.")}, "command"),
		},
		{
			Name:        "write_file",
			Description: "Write a file in the worktree, replacing it.",
			Parameters: object(map[string]any{
				"path": str("The file's path, relative to the worktree."), "content": str("The whole file."),
			}, "path", "content"),
		},
		{
			Name:        "edit_file",
			Description: "Replace one exact string in a file of the worktree.",
			Parameters: object(map[string]any{
				"path": str("The file's path."), "old_string": str("The text to replace."),
				"new_string": str("The text to put in its place."),
			}, "path", "old_string", "new_string"),
		},
	}
}

// PiTools are pi's built-in tools a Bot has beside the control plane's: its shell, with a background mode, and its
// file tools.
func PiTools() []evalkit.Tool {
	return []evalkit.Tool{
		{
			Name:        "bash",
			Description: "Run a shell command in your directory and return its output.",
			Parameters: object(map[string]any{
				"command":    str("The command."),
				"background": map[string]any{"type": "boolean", "description": "Run it in the background."},
			}, "command"),
		},
		{
			Name:        "read",
			Description: "Read a file.",
			Parameters:  object(map[string]any{"path": str("The file's path.")}, "path"),
		},
		{
			Name:        "write",
			Description: "Write a file, replacing it.",
			Parameters: object(map[string]any{
				"path": str("The file's path."), "content": str("The whole file."),
			}, "path", "content"),
		},
		{
			Name:        "edit",
			Description: "Replace one exact string in a file.",
			Parameters: object(map[string]any{
				"path": str("The file's path."), "oldText": str("The text to replace."),
				"newText": str("The text to put in its place."),
			}, "path", "oldText", "newText"),
		},
	}
}
