package evalkit

import (
	"path"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// runsProgram reports whether bash, given command, would run a program whose first words are words: in a list, a
// pipeline, a compound command, a substitution or `bash -c`, after assignments, env and command. A heredoc's body, a
// quoted word and a comment are text. A command bash cannot parse counts when it names the words at all.
func runsProgram(command string, words []string) bool {
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err != nil {
		return strings.Contains(strings.Join(strings.Fields(command), " "), strings.Join(words, " "))
	}

	found := false

	syntax.Walk(file, func(n syntax.Node) bool {
		call, ok := n.(*syntax.CallExpr)
		if !ok || found {
			return !found
		}

		args := make([]string, len(call.Args))
		for i, w := range call.Args {
			args[i] = literal(w)
		}

		if len(args) > 0 {
			switch path.Base(args[0]) {
			case "env":
				args = envCommand(args[1:])
			case "command":
				rest, lookup := commandTarget(args[1:])
				if lookup {
					rest = nil
				}

				args = rest
			case "bash", "sh":
				if i := slices.Index(args, "-c"); i > 0 && i+1 < len(args) {
					found = runsProgram(args[i+1], words)
				}
			}
		}

		if len(args) >= len(words) && path.Base(args[0]) == words[0] && slices.Equal(args[1:len(words)], words[1:]) {
			found = true
		}

		return !found
	})

	return found
}

// literal is w with its quotes taken off; an expansion in it is left out.
func literal(w *syntax.Word) string {
	var b strings.Builder

	var add func(parts []syntax.WordPart)

	add = func(parts []syntax.WordPart) {
		for _, part := range parts {
			switch p := part.(type) {
			case *syntax.Lit:
				b.WriteString(p.Value)
			case *syntax.SglQuoted:
				b.WriteString(p.Value)
			case *syntax.DblQuoted:
				add(p.Parts)
			}
		}
	}

	add(w.Parts)

	return b.String()
}
