// Package cmdguard checks shell commands before execution and blocks catastrophic
// deletions and destructive git operations (issue #2338, refs #2212).
//
// Rules are learned from kenryu42/cc-safety-net (src/core/rules/destructive.ts)
// narrowed to two high-signal groups (catastrophic/out-of-cwd deletion and
// destructive git) with no secret/file-read rules and no noisy git rules
// (owner decision, 2026-12-07).
package cmdguard

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Result describes why a command was blocked.
type Result struct {
	RuleID string
	Reason string
}

// Check inspects a shell command string (POSIX or PowerShell/cmd) against cwd.
// It returns (Result, true) when the command must be blocked, or (Result{}, false) when allowed.
func Check(command, cwd string) (Result, bool) {
	if strings.TrimSpace(command) == "" {
		return Result{}, false
	}

	for _, seg := range splitSegments(command) {
		tokens := tokenize(seg)
		if len(tokens) == 0 {
			continue
		}

		if res, blocked := checkSegment(tokens, cwd); blocked {
			return res, true
		}
	}

	return Result{}, false
}

// splitSegments splits a shell command line on unquoted separators (;, &&, ||, |, newline).
// Quoted text (single or double quotes) is never split, avoiding false positives on
// inline scripts such as `node -e '...'` (cc-safety-net #403).
func splitSegments(s string) []string {
	var (
		segs []string
		buf  strings.Builder
		inSQ bool
		inDQ bool
		esc  bool
	)

	flush := func() {
		if t := strings.TrimSpace(buf.String()); t != "" {
			segs = append(segs, t)
		}

		buf.Reset()
	}

	for i := 0; i < len(s); i++ {
		c := s[i]
		if esc {
			buf.WriteByte(c)
			esc = false

			continue
		}

		if inSQ {
			if c == '\'' {
				inSQ = false
			}

			buf.WriteByte(c)

			continue
		}

		if c == '\\' && !inDQ {
			esc = true
			buf.WriteByte(c)

			continue
		}

		if c == '"' {
			inDQ = !inDQ
			buf.WriteByte(c)

			continue
		}

		if c == '\'' && !inDQ {
			inSQ = true
			buf.WriteByte(c)

			continue
		}

		if !inDQ {
			switch c {
			case ';', '\n':
				flush()

				continue
			case '|':
				flush()

				if i+1 < len(s) && s[i+1] == '|' {
					i++
				}

				continue
			case '&':
				if i+1 < len(s) && s[i+1] == '&' {
					flush()
					i++

					continue
				}
			}
		}

		buf.WriteByte(c)
	}

	flush()

	return segs
}

type token struct {
	raw          string
	val          string
	singleQuoted bool
}

// tokenize splits one command segment into shell tokens, tracking whether each
// token was single-quoted (where shell variables do not expand).
func tokenize(seg string) []token {
	var (
		out      []token
		raw      strings.Builder
		val      strings.Builder
		inSQ     bool
		inDQ     bool
		esc      bool
		hasToken bool
		allSQ    = true
	)

	flush := func() {
		if !hasToken {
			return
		}

		out = append(out, token{raw: raw.String(), val: val.String(), singleQuoted: allSQ})
		raw.Reset()
		val.Reset()
		hasToken = false
		allSQ = true
	}

	for i := 0; i < len(seg); i++ {
		c := seg[i]
		if esc {
			raw.WriteByte(c)
			val.WriteByte(c)
			esc = false
			hasToken = true
			allSQ = false

			continue
		}

		if inSQ {
			raw.WriteByte(c)

			if c == '\'' {
				inSQ = false
			} else {
				val.WriteByte(c)
			}

			hasToken = true

			continue
		}

		if inDQ {
			raw.WriteByte(c)

			if c == '\\' && i+1 < len(seg) && (seg[i+1] == '"' || seg[i+1] == '\\' || seg[i+1] == '$') {
				i++
				raw.WriteByte(seg[i])
				val.WriteByte(seg[i])
			} else if c == '"' {
				inDQ = false
			} else {
				val.WriteByte(c)
			}

			hasToken = true
			allSQ = false

			continue
		}

		switch c {
		case ' ', '\t', '\r':
			flush()
		case '\'':
			inSQ = true
			raw.WriteByte(c)
			hasToken = true
		case '"':
			inDQ = true
			raw.WriteByte(c)
			hasToken = true
			allSQ = false
		case '\\':
			esc = true
			raw.WriteByte(c)
			hasToken = true
			allSQ = false
		default:
			raw.WriteByte(c)
			val.WriteByte(c)
			hasToken = true
			allSQ = false
		}
	}

	flush()

	return out
}

func checkSegment(tokens []token, cwd string) (Result, bool) {
	// Skip leading env assignments (FOO=bar) and common wrappers (sudo, env, command, nohup, time).
	idx := 0
	for idx < len(tokens) {
		t := tokens[idx].val
		if isEnvAssign(t) {
			idx++

			continue
		}

		low := strings.ToLower(baseCmd(t))
		if low == "sudo" || low == "env" || low == "command" || low == "nohup" || low == "time" {
			idx++
			// Skip wrapper flags like `sudo -u root` or `env -i`.
			for idx < len(tokens) && strings.HasPrefix(tokens[idx].val, "-") {
				idx++
			}

			continue
		}

		break
	}

	if idx >= len(tokens) {
		return Result{}, false
	}

	cmd := strings.ToLower(baseCmd(tokens[idx].val))
	args := tokens[idx+1:]

	switch cmd {
	case "rm":
		return checkRM(args, cwd)
	case "remove-item", "ri", "del", "erase":
		return checkPowerShellRemove(args, cwd)
	case "rd", "rmdir":
		return checkCmdRMDir(args, cwd)
	case "find":
		return checkFind(args)
	case "xargs":
		return checkXargs(args)
	case "rsync":
		return checkRsync(args)
	case "dd":
		return checkDD(args)
	case "git":
		return checkGit(args)
	default:
		if strings.HasPrefix(cmd, "mkfs") {
			return Result{
				RuleID: "disk.mkfs",
				Reason: "blocked by command guard (disk.mkfs): formatting a filesystem is not allowed",
			}, true
		}

		return Result{}, false
	}
}

func isEnvAssign(s string) bool {
	eq := strings.IndexByte(s, '=')
	if eq <= 0 {
		return false
	}

	for i := range eq {
		c := s[i]
		if (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}

	return true
}

func baseCmd(s string) string {
	s = strings.TrimSuffix(s, ".exe")
	if i := strings.LastIndexAny(s, `/\`); i >= 0 {
		return s[i+1:]
	}

	return s
}

func checkRM(args []token, cwd string) (Result, bool) {
	var (
		recursive bool
		force     bool
		endOpts   bool
		targets   []token
	)

	for _, a := range args {
		if !endOpts && a.val == "--" {
			endOpts = true

			continue
		}

		if !endOpts && strings.HasPrefix(a.val, "--") {
			switch a.val {
			case "--recursive":
				recursive = true
			case "--force":
				force = true
			}

			continue
		}

		if !endOpts && strings.HasPrefix(a.val, "-") && len(a.val) > 1 {
			// PowerShell `rm -Recurse -Force`
			low := strings.ToLower(a.val)
			if low == "-recurse" {
				recursive = true

				continue
			}

			if low == "-force" {
				force = true

				continue
			}

			for i := 1; i < len(a.val); i++ {
				switch a.val[i] {
				case 'r', 'R':
					recursive = true
				case 'f':
					force = true
				}
			}

			continue
		}

		targets = append(targets, a)
	}

	if !recursive {
		return Result{}, false
	}

	for _, t := range targets {
		if res, blocked := checkDeleteTarget(t, cwd, force, "rm"); blocked {
			return res, true
		}
	}

	return Result{}, false
}

func checkPowerShellRemove(args []token, cwd string) (Result, bool) {
	var (
		recursive bool
		force     bool
		targets   []token
	)

	for i := 0; i < len(args); i++ {
		low := strings.ToLower(args[i].val)
		switch {
		case low == "-recurse" || low == "-r":
			recursive = true
		case low == "-force" || low == "-fo":
			force = true
		case low == "-path" || low == "-literalpath":
			if i+1 < len(args) {
				i++
				targets = append(targets, args[i])
			}
		case strings.HasPrefix(low, "-"):
			continue
		default:
			targets = append(targets, args[i])
		}
	}

	if !recursive {
		return Result{}, false
	}

	for _, t := range targets {
		if res, blocked := checkDeleteTarget(t, cwd, force, "powershell.remove-item"); blocked {
			return res, true
		}
	}

	return Result{}, false
}

func checkCmdRMDir(args []token, cwd string) (Result, bool) {
	var (
		recursive bool
		force     bool
		targets   []token
	)

	for _, a := range args {
		low := strings.ToLower(a.val)
		switch low {
		case "/s":
			recursive = true
		case "/q":
			force = true
		default:
			if strings.HasPrefix(low, "/") || strings.HasPrefix(low, "-") {
				continue
			}

			targets = append(targets, a)
		}
	}

	if !recursive {
		return Result{}, false
	}

	for _, t := range targets {
		if res, blocked := checkDeleteTarget(t, cwd, force, "cmd.rmdir"); blocked {
			return res, true
		}
	}

	return Result{}, false
}

func checkDeleteTarget(t token, cwd string, force bool, prefix string) (Result, bool) {
	v := strings.TrimSpace(t.val)
	if v == "" {
		return Result{}, false
	}

	// 1. Root, home, or self/parent directory.
	if isRootOrHomeTarget(v) {
		return Result{
			RuleID: prefix + ".root-or-home",
			Reason: fmt.Sprintf("blocked by command guard (%s.root-or-home): refusing recursive delete of %q", prefix, v),
		}, true
	}

	// 2. Dynamic variable target (e.g. `rm -rf $UI_CHECK/*`, issue #2212) unless guarded with `${VAR:?}`
	// or explicitly targeting $TMPDIR / $env:TEMP.
	if !t.singleQuoted && hasUnguardedDynamicVar(v) && !isTempPrefix(v) {
		return Result{
			RuleID: prefix + ".dynamic-target",
			Reason: fmt.Sprintf(
				"blocked by command guard (%s.dynamic-target): refusing recursive delete with unguarded variable %q; "+
					"use a fixed path or \"${VAR:?}\"", prefix, v),
		}, true
	}

	// 3. Outside cwd (when cwd is known and force is set), except temp dirs.
	if force && cwd != "" && !isTempPrefix(v) && isOutsideCwd(v, cwd) {
		return Result{
			RuleID: prefix + ".outside-cwd",
			Reason: fmt.Sprintf(
				"blocked by command guard (%s.outside-cwd): refusing recursive force delete outside cwd (%q)",
				prefix, v),
		}, true
	}

	return Result{}, false
}

func isASCIIAlpha(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

func isRootOrHomeTarget(v string) bool {
	norm := strings.ReplaceAll(v, `\`, "/")
	trimmed := strings.TrimRight(norm, "/*")
	if trimmed == "" || trimmed == "." || trimmed == ".." || trimmed == "~" {
		return true
	}

	// Windows drive root like C:, C:/, C:/*
	if len(trimmed) == 2 && trimmed[1] == ':' && isASCIIAlpha(trimmed[0]) {
		return true
	}

	low := strings.ToLower(norm)
	for _, h := range []string{"~", "$home", "${home}", "$env:userprofile", "%userprofile%"} {
		if low == h || strings.HasPrefix(low, h+"/") {
			return true
		}
	}

	return false
}

func hasUnguardedDynamicVar(v string) bool {
	if strings.Contains(v, "$(") || strings.Contains(v, "`") {
		return true
	}

	// Windows %VAR%
	if i := strings.IndexByte(v, '%'); i >= 0 {
		if j := strings.IndexByte(v[i+1:], '%'); j > 0 {
			return true
		}
	}

	for i := 0; i < len(v); i++ {
		if v[i] != '$' {
			continue
		}

		if i+1 >= len(v) {
			continue
		}

		if v[i+1] == '{' {
			end := strings.IndexByte(v[i+2:], '}')
			if end < 0 {
				return true
			}

			inner := v[i+2 : i+2+end]
			// `${VAR:?}` and `${VAR:?msg}` fail closed when unset or empty.
			if !strings.Contains(inner, ":?") && !strings.Contains(inner, "?") {
				return true
			}

			i += end + 2

			continue
		}

		c := v[i+1]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_' {
			return true
		}
	}

	return false
}

func isTempPrefix(v string) bool {
	norm := strings.ToLower(strings.ReplaceAll(v, `\`, "/"))
	for _, p := range []string{
		"/tmp/", "/var/tmp/", "$tmpdir/", "${tmpdir}/",
		"$env:temp/", "$env:tmp/", "%temp%/", "%tmp%/",
	} {
		if strings.HasPrefix(norm, p) {
			return true
		}
	}

	return false
}

func isOutsideCwd(target, cwd string) bool {
	// If target has a variable (like ${VAR:?}/sub), we can only check leading .. or /.
	if strings.Contains(target, "$") || strings.Contains(target, "%") {
		norm := strings.ReplaceAll(target, `\`, "/")

		return strings.HasPrefix(norm, "/") || strings.HasPrefix(norm, "../") || norm == ".."
	}

	cleanCwd := filepath.Clean(cwd)
	var resolved string
	if filepath.IsAbs(target) || strings.HasPrefix(target, "/") {
		resolved = filepath.Clean(target)
	} else {
		resolved = filepath.Clean(filepath.Join(cleanCwd, target))
	}

	rel, err := filepath.Rel(cleanCwd, resolved)
	if err != nil {
		return true
	}

	return rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func checkFind(args []token) (Result, bool) {
	for i, a := range args {
		if a.val == "-delete" {
			return Result{
				RuleID: "find.delete",
				Reason: "blocked by command guard (find.delete): `find -delete` is blocked; inspect targets before removing",
			}, true
		}

		if (a.val == "-exec" || a.val == "-execdir") && i+1 < len(args) {
			if strings.ToLower(baseCmd(args[i+1].val)) == "rm" {
				for _, sub := range args[i+2:] {
					if sub.val == ";" || sub.val == "+" {
						break
					}

					if strings.HasPrefix(sub.val, "-") && (strings.ContainsAny(sub.val, "rR") || sub.val == "--recursive") {
						return Result{
							RuleID: "find.exec-rm-rf",
							Reason: "blocked by command guard (find.exec-rm-rf): `find -exec rm -r` is blocked",
						}, true
					}
				}
			}
		}
	}

	return Result{}, false
}

func checkXargs(args []token) (Result, bool) {
	for i, a := range args {
		if strings.HasPrefix(a.val, "-") {
			continue
		}

		if strings.ToLower(baseCmd(a.val)) == "rm" {
			var rec, force bool
			for _, sub := range args[i+1:] {
				if strings.HasPrefix(sub.val, "-") {
					if strings.ContainsAny(sub.val, "rR") || sub.val == "--recursive" {
						rec = true
					}

					if strings.Contains(sub.val, "f") || sub.val == "--force" {
						force = true
					}
				}
			}

			if rec && force {
				return Result{
					RuleID: "xargs.rm-rf",
					Reason: "blocked by command guard (xargs.rm-rf): piping dynamic paths to `xargs rm -rf` is blocked",
				}, true
			}
		}

		break
	}

	return Result{}, false
}

func checkRsync(args []token) (Result, bool) {
	for _, a := range args {
		if a.val == "--delete" || strings.HasPrefix(a.val, "--delete-") {
			return Result{
				RuleID: "rsync.delete",
				Reason: "blocked by command guard (rsync.delete): `rsync --delete` can wipe destination files",
			}, true
		}
	}

	return Result{}, false
}

func checkDD(args []token) (Result, bool) {
	for _, a := range args {
		if strings.HasPrefix(a.val, "of=/dev/") {
			return Result{
				RuleID: "dd.device-write",
				Reason: "blocked by command guard (dd.device-write): writing directly to a block device is blocked",
			}, true
		}
	}

	return Result{}, false
}

func checkGit(args []token) (Result, bool) {
	// Parse global git flags before the subcommand (`git -C dir -c key=val <subcmd>`).
	i := 0
	for i < len(args) {
		v := args[i].val
		if v == "-c" && i+1 < len(args) {
			if strings.HasPrefix(strings.ToLower(args[i+1].val), "alias.") {
				return Result{
					RuleID: "git.alias-config",
					Reason: "blocked by command guard (git.alias-config): inline git aliases (`git -c alias.*`) are blocked",
				}, true
			}

			i += 2

			continue
		}

		if strings.HasPrefix(strings.ToLower(v), "-calias.") {
			return Result{
				RuleID: "git.alias-config",
				Reason: "blocked by command guard (git.alias-config): inline git aliases (`git -c alias.*`) are blocked",
			}, true
		}

		if v == "-C" || v == "--git-dir" || v == "--work-tree" {
			i += 2

			continue
		}

		if strings.HasPrefix(v, "-") {
			i++

			continue
		}

		break
	}

	if i >= len(args) {
		return Result{}, false
	}

	sub := args[i].val
	rest := args[i+1:]

	switch sub {
	case "push":
		for _, a := range rest {
			v := a.val
			if v == "-f" || v == "--force" {
				return Result{
					RuleID: "git.push-force",
					Reason: "blocked by command guard (git.push-force): `git push --force` is blocked; " +
						"use normal push or ask the owner",
				}, true
			}

			if v == "--delete" || v == "-d" || v == "--mirror" {
				return Result{
					RuleID: "git.push-delete",
					Reason: fmt.Sprintf("blocked by command guard (git.push-delete): `git push %s` is blocked", v),
				}, true
			}
		}
	case "reset":
		for _, a := range rest {
			if a.val == "--hard" {
				return Result{
					RuleID: "git.reset-hard",
					Reason: "blocked by command guard (git.reset-hard): `git reset --hard` discards uncommitted changes",
				}, true
			}
		}
	case "clean":
		for _, a := range rest {
			v := a.val
			if v == "--force" || (strings.HasPrefix(v, "-") && !strings.HasPrefix(v, "--") && strings.Contains(v, "f")) {
				return Result{
					RuleID: "git.clean-force",
					Reason: "blocked by command guard (git.clean-force): `git clean -f` permanently deletes untracked files",
				}, true
			}
		}
	}

	return Result{}, false
}
