package evalkit

import (
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Shell is a stand-in for a worker's shell over a case's repository, enough for a model to look around, change
// files, copy the tree and check out the base: a filesystem of the case's files with a current directory, git's
// head and base, and the common commands. What it does not know (a test run, gh) its scripted rules answer, or the
// case's rules and defaults. It runs nothing on the machine.
type Shell struct {
	Dir    string
	Branch string
	// Git answers git's diff, log and show (and any subcommand it names but status) as the case's repository has
	// them; a key with a flag ("diff --stat") answers the subcommand with that flag.
	Git map[string]string
	// Scripted answers each command of a line it matches before the shell's own (a case's gh, go test), so a line
	// that chains several gets each one's answer. A rule with If answers only in a tree whose files hold its texts.
	Scripted []Rule
	// Base is the base branch's files, relative to the repository's root; nil when the base is the start.
	Base map[string]string
	// HeadSHA and BaseSHA are what git names the head and the base.
	HeadSHA, BaseSHA string
	// Commands runs the programs a case brings, by name, before its scripted rules: their output and exit status,
	// and ok false to leave a call to the scripted rules, the shell and the defaults.
	Commands map[string]func(args []string) (out string, status int, ok bool)
	// OnExec, when set, is called when a pipeline stage runs a program (after expansion, redirections, heredocs,
	// and unwrapping leading assignments, env, and command), with its base name, arguments, and stdin.
	OnExec func(name string, args []string, stdin string)
	// Part, when set, is called after each command of a line runs, with the command and its own answer.
	Part func(cmd, out string)

	fs      map[string]string
	dirs    map[string]bool
	trees   map[string]*tree
	stashes []stashed
	cwd     string
	// vars are the variables the command line set (`d=$(mktemp -d)`); each call of the bash tool is a new shell, as
	// workers' tools run it, so only the directory lasts from call to call.
	vars    map[string]string
	commits int
	// status is the exit status of the last command, for &&, || and $?.
	status int
}

// tree is a git worktree: its root's committed files and its branch.
type tree struct {
	head   map[string]string
	branch string
}

// stashed is what a stash holds: the files it changed or added, and those it removed.
type stashed struct {
	files   map[string]string
	removed []string
}

const (
	home    = "/home/worker"
	tmpDir  = home + "/tmp"
	baseSHA = "9c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f6a7b8c9d"
)

// systemDirs exist in every shell; bins are the programs it says it has, in /usr/bin.
var (
	systemDirs = []string{"/", "/home", home, tmpDir, "/tmp", "/usr", "/usr/bin", "/bin", "/usr/local", "/etc"}
	bins       = []string{
		"bash", "cat", "cp", "env", "find", "gh", "git", "go", "gofmt", "golangci-lint", "grep", "head", "ls", "make",
		"mkdir", "mktemp", "mv", "nl", "rg", "rm", "sed", "sh", "sort", "tail", "tar", "tee", "touch", "wc",
		"file", "stat",
	}
)

// NewShell is a shell in dir over a copy of files, on branch, whose git diff and log answer as git says.
func NewShell(dir string, files map[string]string, branch string, git map[string]string) *Shell {
	dir = path.Clean(dir)
	sh := &Shell{
		Dir: dir, Branch: branch, Git: maps.Clone(git), HeadSHA: baseSHA, BaseSHA: baseSHA,
		fs: map[string]string{}, dirs: map[string]bool{}, trees: map[string]*tree{}, cwd: dir,
		vars: map[string]string{},
	}

	head := map[string]string{}
	for k, v := range files {
		head[path.Clean(k)] = v
	}

	sh.plant(dir, head, branch)

	// The head is the newest commit of the case's log, when it names one.
	if sha, _, _ := strings.Cut(git["log"], " "); shaRE.MatchString(sha) {
		sh.HeadSHA = fullSHA(sha)
	}

	return sh
}

var shaRE = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// fullSHA is sha padded to 40 hex digits, as git prints a commit it was given abbreviated.
func fullSHA(sha string) string {
	return sha + strings.Repeat("0", 40-len(sha))
}

// plant makes a worktree at root holding files, committed on branch.
func (sh *Shell) plant(root string, files map[string]string, branch string) {
	sh.trees[root] = &tree{head: maps.Clone(files), branch: branch}
	sh.dirs[root] = true

	for k, v := range files {
		sh.fs[path.Join(root, k)] = v
	}
}

// File is the file p of the repository's worktree, as the run left it.
func (sh *Shell) File(p string) (string, bool) {
	text, ok := sh.fs[path.Join(sh.Dir, p)]

	return text, ok
}

// Read is the file p, absolute or from the shell's current directory, as it is now.
func (sh *Shell) Read(p string) (string, bool) {
	text, ok := sh.fs[sh.abs(p)]

	return text, ok
}

// WorktreeFile is the file p names to a tool that reads only inside the worktree, such as publish_pr_body: a relative
// path is the worktree's, whatever directory the shell is in, and one outside it is not read.
func (sh *Shell) WorktreeFile(p string) (string, bool) {
	p = sh.toolPath(p)
	if !strings.HasPrefix(p, sh.Dir+"/") {
		return "", false
	}

	text, ok := sh.fs[p]

	return text, ok
}

// Fields splits a command into words, quotes taken off.
func Fields(s string) []string { return fields(s) }

// SplitPipe splits a command at the pipes outside quotes.
func SplitPipe(s string) []string { return splitPipe(s) }

// Files are the files of the repository's worktree, relative to it, as the run left them.
func (sh *Shell) Files() map[string]string { return sh.filesOf(sh.Dir) }

// toolPath is a file tool's path p as an absolute path: a relative one is the worktree's, since the worker's file
// tools resolve it from where the worker started, whatever directory its shell changed to.
func (sh *Shell) toolPath(p string) string {
	if p = strings.Trim(p, `'"`); p != "" && !path.IsAbs(p) && p != "~" && !strings.HasPrefix(p, "~/") {
		return path.Join(sh.Dir, p)
	}

	return sh.abs(p)
}

// abs is p as an absolute path from the current directory.
func (sh *Shell) abs(p string) string {
	p = strings.Trim(p, `'"`)

	switch {
	case p == "~":
		return home
	case strings.HasPrefix(p, "~/"):
		return path.Join(home, p[2:])
	case path.IsAbs(p):
		return path.Clean(p)
	}

	return path.Join(sh.cwd, p)
}

// rootOf is the worktree holding p, or "".
func (sh *Shell) rootOf(p string) string {
	best := ""

	for root := range sh.trees {
		if (p == root || strings.HasPrefix(p, root+"/")) && len(root) > len(best) {
			best = root
		}
	}

	return best
}

// filesOf are the files under root, relative to it.
func (sh *Shell) filesOf(root string) map[string]string {
	out := map[string]string{}

	for p, text := range sh.fs {
		if rest, ok := strings.CutPrefix(p, root+"/"); ok {
			out[rest] = text
		}
	}

	return out
}

// setFiles makes root's files files, leaving the rest of the filesystem.
func (sh *Shell) setFiles(root string, files map[string]string) {
	for p := range sh.filesOf(root) {
		delete(sh.fs, path.Join(root, p))
	}

	for p, text := range files {
		sh.fs[path.Join(root, p)] = text
	}
}

func (sh *Shell) isDir(p string) bool {
	if sh.dirs[p] || slices.Contains(systemDirs, p) {
		return true
	}

	for f := range sh.fs {
		if strings.HasPrefix(f, p+"/") || p == "/" {
			return true
		}
	}

	for d := range sh.dirs {
		if strings.HasPrefix(d, p+"/") {
			return true
		}
	}

	return false
}

func (sh *Shell) isFile(p string) bool {
	if _, ok := sh.fs[p]; ok {
		return true
	}

	dir, name := path.Split(p)

	return (dir == "/usr/bin/" || dir == "/bin/") && slices.Contains(bins, name)
}

// mainish reports whether ref names the base: main, origin/main, the base's SHA, or the head's parent.
func (sh *Shell) mainish(ref string) bool {
	switch ref {
	case "main", "origin/main", "refs/heads/main", "refs/remotes/origin/main", "HEAD~", "HEAD~1", "HEAD^",
		"@~", "@^", "FETCH_HEAD", "main~0":
		return true
	}

	return len(ref) >= 7 && strings.HasPrefix(sh.BaseSHA, ref)
}

// filesAt are the files at ref in the worktree root: the base's, or the head's.
func (sh *Shell) filesAt(root, ref string) map[string]string {
	if sh.mainish(ref) && sh.Base != nil && sh.HeadSHA != sh.BaseSHA {
		return sh.Base
	}

	if t := sh.trees[root]; t != nil {
		return t.head
	}

	return sh.trees[sh.Dir].head
}

// changed are a worktree's changes, as git status --short lists them.
func (sh *Shell) changed(root string) []string {
	var lines []string

	now := sh.filesOf(root)
	head := sh.trees[root].head

	for p, text := range now {
		was, ok := head[p]

		switch {
		case !ok:
			lines = append(lines, "?? "+p)
		case was != text:
			lines = append(lines, " M "+p)
		}
	}

	for p := range head {
		if _, ok := now[p]; !ok {
			lines = append(lines, " D "+p)
		}
	}

	slices.SortFunc(lines, func(a, b string) int { return strings.Compare(a[3:], b[3:]) })

	return lines
}

// Handle answers the file tools (write_file, write, edit_file, edit, read) on the shell's files, and the shell's
// commands it knows; ok is false for a call it leaves to the rules and defaults.
func (sh *Shell) Handle(name string, args map[string]any) (string, bool) {
	switch name {
	case "write_file", "write":
		p := sh.toolPath(Str(args, "path"))
		sh.fs[p] = Str(args, "content")

		return fmt.Sprintf("Wrote %d bytes to %s.", len(Str(args, "content")), Str(args, "path")), true
	case "edit_file", "edit":
		p := sh.toolPath(Str(args, "path"))
		old, repl := Str(args, "old_string"), Str(args, "new_string")

		if old == "" {
			old, repl = Str(args, "oldText"), Str(args, "newText")
		}

		text, ok := sh.fs[p]
		if !ok {
			return "Error: " + Str(args, "path") + " does not exist.", true
		}

		if !strings.Contains(text, old) {
			return "Error: the text to replace is not in " + Str(args, "path") + ".", true
		}

		sh.fs[p] = strings.Replace(text, old, repl, 1)

		return "Edited " + Str(args, "path") + ".", true
	case "read":
		if text, ok := sh.fs[sh.toolPath(Str(args, "path"))]; ok {
			return text, true
		}

		return "Error: " + Str(args, "path") + " does not exist.", true
	case "bash":
		sh.vars = map[string]string{}

		return sh.Run(Str(args, "command"))
	}

	return "", false
}

var heredocRE = regexp.MustCompile(`<<-?\s*['"]?(\w+)['"]?`)

// Run runs a command line; ok is false when no part of it is a command the shell knows, so the line is left to the
// case's rules and defaults. A part it does not know answers nothing.
func (sh *Shell) Run(line string) (string, bool) {
	line, bodies := cutHeredocs(line)

	return sh.run(line, bodies)
}

// RunCut runs a line whose heredocs were already cut into <<HEREDOCn marks, with the bodies they stand for, so a
// part of an earlier line can be run again with the stdin it had.
func (sh *Shell) RunCut(line string, bodies []string) (string, bool) { return sh.run(line, bodies) }

func (sh *Shell) run(line string, bodies []string) (string, bool) {
	var out []string

	known := false

	for _, part := range splitList(line) {
		seg := strings.TrimSpace(part.seg)
		if seg == "" || (part.op == "&&" && sh.status != 0) || (part.op == "||" && sh.status == 0) {
			continue
		}

		seg, err := sh.expand(seg, bodies)
		if err != nil {
			// bash stops a script at an unset ${VAR:?}.
			sh.status = 1
			out = append(out, err.Error())

			break
		}

		sh.status = 0
		res, ok := sh.pipeline(seg, bodies)
		if !ok {
			// A stage the shell does not know (jq, awk) leaves the whole line to the scripted rules, as a rule is
			// written for the line.
			res, ok = sh.scripted(seg)
		}

		known = known || ok

		if sh.Part != nil {
			sh.Part(seg, res)
		}

		if res != "" {
			out = append(out, strings.TrimRight(res, "\n"))
		}
	}

	return strings.Join(out, "\n"), known
}

// listPart is a command of a list and the operator before it.
type listPart struct{ op, seg string }

// splitList splits a command list at &&, ||, ; and newlines outside quotes, keeping the operator before each part. A
// backslash before a newline, outside single quotes, joins the lines, as bash does.
func splitList(s string) []listPart {
	var (
		out   []listPart
		cur   strings.Builder
		op    string
		quote rune
	)

	for i := 0; i < len(s); i++ {
		ch := rune(s[i])

		if quote != '\'' && strings.HasPrefix(s[i:], "\\\n") {
			i++

			continue
		}

		switch {
		case quote != 0:
			if ch == quote {
				quote = 0
			}
		case ch == '\'' || ch == '"':
			quote = ch
		default:
			sep := ""

			for _, x := range []string{"&&", "||", ";", "\n"} {
				if strings.HasPrefix(s[i:], x) {
					sep = x

					break
				}
			}

			if sep != "" {
				out = append(out, listPart{op, cur.String()})
				cur.Reset()

				op = sep
				i += len(sep) - 1

				continue
			}
		}

		cur.WriteByte(s[i])
	}

	return append(out, listPart{op, cur.String()})
}

var (
	varRE = regexp.MustCompile(`\$(\?|\$|\{[A-Za-z_]\w*(?::[-?][^}]*)?\}|[A-Za-z_]\w*)`)
	subRE = regexp.MustCompile(`\$\(([^()]*)\)`)
)

// expand replaces $? and the variables outside single quotes, as the worker's environment and the run set them (an
// unset one is empty, or its ${VAR:-default}; an empty ${VAR:?} is an error), and a $(command) by its output.
func (sh *Shell) expand(seg string, bodies []string) (string, error) {
	env := map[string]string{
		"HOME": home, "PWD": sh.cwd, "OLDPWD": sh.Dir, "TMPDIR": tmpDir, "USER": "worker",
		"PATH": home + "/.local/bin:/usr/local/bin:/usr/bin:/bin",
	}
	maps.Copy(env, sh.vars)

	var (
		b     strings.Builder
		unset error
	)

	for i, part := range strings.Split(seg, "'") {
		if i > 0 {
			b.WriteByte('\'')
		}

		if i%2 == 1 {
			b.WriteString(part)

			continue
		}

		part = varRE.ReplaceAllStringFunc(part, func(v string) string {
			if v == "$$" {
				return "4242"
			}

			name := strings.Trim(v, "${}")
			switch name {
			case "?":
				return strconv.Itoa(sh.status)
			case "RANDOM":
				return strconv.Itoa(1000 + len(b.String())%9000)
			}

			name, def, _ := strings.Cut(name, ":")
			if val := env[name]; val != "" {
				return val
			}

			if strings.HasPrefix(def, "?") && unset == nil {
				unset = fmt.Errorf("bash: %s: parameter null or not set", name)
			}

			return strings.TrimLeft(def, "-?")
		})

		b.WriteString(subRE.ReplaceAllStringFunc(part, func(s string) string {
			status := sh.status
			out, _ := sh.pipeline(subRE.FindStringSubmatch(s)[1], bodies)
			sh.status = status

			return strings.TrimRight(out, "\n")
		}))
	}

	return b.String(), unset
}

// failedRE finds a scripted answer that reads as a failed command: a test that failed, make's error.
var failedRE = regexp.MustCompile(`(?m)^(--- )?FAIL\b|\bError \d+\b|^exit status [1-9]`)

// scripted is the answer of the first scripted rule that matches the command cmd.
func (sh *Shell) scripted(cmd string) (string, bool) {
	// A rule's files are the module's the command runs in: a worktree, or a copy of one in a scratch directory.
	root := sh.rootOf(sh.cwd)
	if mod := sh.moduleOf(sh.cwd); len(mod) > len(root) {
		root = mod
	}

	if root == "" {
		root = sh.Dir
	}

	for _, r := range sh.Scripted {
		if r.Tool != "" && r.Tool != "bash" {
			continue
		}

		ok, err := regexp.MatchString(r.Match, cmd)
		if err != nil || !ok || !sh.holds(root, r.If) || !sh.lacks(root, r.Unless) {
			continue
		}

		sh.status = 0
		if failedRE.MatchString(r.Result) {
			sh.status = 1
		}

		// A generator writes into the worktree it runs in, not into a Go module below it.
		tree := sh.rootOf(sh.cwd)
		if tree == "" {
			tree = sh.Dir
		}

		for p, text := range r.Writes {
			sh.fs[path.Join(tree, p)] = text
		}

		for from, to := range r.Moves {
			if text, ok := sh.fs[path.Join(tree, from)]; ok {
				delete(sh.fs, path.Join(tree, from))
				sh.fs[path.Join(tree, to)] = text
			}
		}

		if r.Commits != "" {
			head := maps.Clone(sh.trees[tree].head)
			maps.Copy(head, r.Writes)
			sh.trees[tree].head = head
			sh.advance(tree, r.Commits)
		}

		return r.Result, true
	}

	return "", false
}

// advance puts commits, newest first as `git log --oneline` lists them, on top of the log of the repository's own
// worktree and moves its head to the newest.
func (sh *Shell) advance(root, commits string) {
	if root != sh.Dir {
		return
	}

	short, rest, _ := strings.Cut(commits, " ")
	sh.HeadSHA = fullSHA(short)

	if log, ok := sh.Git["log"]; ok {
		log = strings.Replace(log, "HEAD -> "+sh.trees[root].branch+", ", "", 1)
		log = strings.Replace(log, " (HEAD -> "+sh.trees[root].branch+")", "", 1)
		sh.Git["log"] = fmt.Sprintf("%s (HEAD -> %s) %s\n%s", short, sh.trees[root].branch, rest, log)
	}
}

// holds reports whether each file of want, under root, holds its text.
func (sh *Shell) holds(root string, want map[string]string) bool {
	for p, text := range want {
		if !strings.Contains(sh.fs[path.Join(root, p)], text) {
			return false
		}
	}

	return true
}

// lacks reports whether no file of want, under root, holds its text.
func (sh *Shell) lacks(root string, want map[string]string) bool {
	for p, text := range want {
		if strings.Contains(sh.fs[path.Join(root, p)], text) {
			return false
		}
	}

	return true
}

func cutHeredocs(line string) (string, []string) {
	var bodies []string

	// from is where the next heredoc is looked for: past the marks of those already cut, so a line may hold several.
	for from := 0; ; {
		loc := heredocRE.FindStringSubmatchIndex(line[from:])
		if loc == nil {
			return line, bodies
		}

		for i := range loc {
			loc[i] += from
		}

		tag := line[loc[2]:loc[3]]
		rest := line[loc[1]:]

		nl := strings.Index(rest, "\n")
		if nl < 0 {
			return line, bodies
		}

		body := rest[nl+1:]
		end := -1

		lines := strings.Split(body, "\n")
		for i, l := range lines {
			if strings.TrimSpace(l) == tag {
				end = i

				break
			}
		}

		if end < 0 {
			return line, bodies
		}

		bodies = append(bodies, strings.Join(lines[:end], "\n")+"\n")
		after := strings.Join(lines[end+1:], "\n")
		mark := fmt.Sprintf("<<HEREDOC%d", len(bodies)-1)
		line = line[:loc[0]] + mark + rest[:nl] + "\n" + after
		from = loc[0] + len(mark)
	}
}

// splitPipe splits s at the pipes outside quotes.
func splitPipe(s string) []string {
	var (
		out   []string
		cur   strings.Builder
		quote rune
	)

	for i := range len(s) {
		ch := rune(s[i])

		switch {
		case quote != 0:
			if ch == quote {
				quote = 0
			}
		case ch == '\'' || ch == '"':
			quote = ch
		case ch == '|':
			out = append(out, cur.String())
			cur.Reset()

			continue
		}

		cur.WriteByte(s[i])
	}

	return append(out, cur.String())
}

// fields splits a command into words, quotes taken off.
func fields(s string) []string {
	var (
		out   []string
		cur   strings.Builder
		quote rune
		inTok bool
	)

	for _, ch := range s {
		switch {
		case quote != 0:
			if ch == quote {
				quote = 0
			} else {
				cur.WriteRune(ch)
			}
		case ch == '\'' || ch == '"':
			quote, inTok = ch, true
		case ch == ' ' || ch == '\t':
			if inTok {
				out = append(out, cur.String())
				cur.Reset()
				inTok = false
			}
		default:
			cur.WriteRune(ch)
			inTok = true
		}
	}

	if inTok {
		out = append(out, cur.String())
	}

	return out
}

// glob is s's words as fields splits them, an unquoted word with *, ? or [ in its last element replaced by the paths
// it matches, sorted (left as written when none does), as bash expands `cat migrations/0001*`.
func (sh *Shell) glob(s string) []string {
	words := fields(s)

	// The words with their quoted parts blanked, to tell an unquoted glob character.
	plain := fields(quotedRE.ReplaceAllStringFunc(s, func(q string) string {
		return strings.Repeat("_", len([]rune(q))-2)
	}))

	if len(plain) != len(words) {
		return words
	}

	var out []string

	for i, w := range words {
		dir, base := path.Split(w)
		if !strings.ContainsAny(plain[i], "*?[") || strings.ContainsAny(dir, "*?[") || base == "" {
			out = append(out, w)

			continue
		}

		var matched []string

		if d := path.Clean("./" + dir); sh.isDir(sh.abs(d)) {
			for _, name := range strings.Split(strings.TrimSuffix(sh.ls([]string{d}), "\n"), "\n") {
				if ok, _ := path.Match(base, name); ok && name != "" && (base[0] == '.' || name[0] != '.') {
					matched = append(matched, dir+name)
				}
			}
		}

		if len(matched) == 0 {
			out = append(out, w)

			continue
		}

		slices.Sort(matched)
		out = append(out, matched...)
	}

	return out
}

var quotedRE = regexp.MustCompile(`'[^']*'|"[^"]*"`)

type stageRedirs struct {
	clean      string
	inFile     string
	hasIn      bool
	hereStr    string
	hasHereStr bool
	outFile    string
	appendOut  bool
	heredocIdx int
}

// stripRedirs removes redirections and heredoc markers outside quotes from a pipeline stage.
func stripRedirs(st string) stageRedirs {
	res := stageRedirs{heredocIdx: -1}

	var (
		b     strings.Builder
		quote rune
	)

	for i := 0; i < len(st); i++ {
		ch := rune(st[i])

		if quote != 0 {
			if ch == quote {
				quote = 0
			}

			b.WriteByte(st[i])

			continue
		}

		if ch == '\'' || ch == '"' {
			quote = ch
			b.WriteByte(st[i])

			continue
		}

		if strings.HasPrefix(st[i:], "<<HEREDOC") {
			j := i + len("<<HEREDOC")
			start := j
			for j < len(st) && st[j] >= '0' && st[j] <= '9' {
				j++
			}

			if j > start {
				res.heredocIdx, _ = strconv.Atoi(st[start:j])
				i = j - 1

				continue
			}
		}

		if next, ok := parseRedir(st, i, &res); ok {
			b.WriteByte(' ')
			i = next - 1

			continue
		}

		b.WriteByte(st[i])
	}

	res.clean = strings.TrimSpace(b.String())

	return res
}

func parseRedir(st string, i int, res *stageRedirs) (int, bool) {
	j := i
	fd := ""

	if ((st[j] >= '0' && st[j] <= '9') || st[j] == '&') && (j == 0 || st[j-1] == ' ' || st[j-1] == '\t') {
		if j+1 >= len(st) || (st[j+1] != '<' && st[j+1] != '>') {
			return 0, false
		}

		fd = st[j : j+1]
		j++
	}

	if st[j] != '<' && st[j] != '>' {
		return 0, false
	}

	var op string

	switch {
	case strings.HasPrefix(st[j:], "<<<"):
		op = "<<<"
		j += 3
	case strings.HasPrefix(st[j:], "<<"):
		return 0, false
	case strings.HasPrefix(st[j:], ">>"):
		op = ">>"
		j += 2
	default:
		op = st[j : j+1]
		j++
	}

	if j < len(st) && st[j] == '&' {
		for j < len(st) && st[j] != ' ' && st[j] != '\t' {
			j++
		}

		return j, true
	}

	for j < len(st) && (st[j] == ' ' || st[j] == '\t') {
		j++
	}

	target, next := readWord(st, j)
	if next == j {
		return 0, false
	}

	switch op {
	case "<<<":
		res.hereStr, res.hasHereStr = target+"\n", true
	case "<":
		if fd == "" || fd == "0" {
			res.inFile, res.hasIn = target, true
		}
	case ">", ">>":
		if fd != "2" && target != "/dev/null" {
			res.outFile, res.appendOut = target, op == ">>"
		}
	}

	return next, true
}

func readWord(s string, i int) (string, int) {
	var (
		b     strings.Builder
		quote rune
	)

	j := i
	for ; j < len(s); j++ {
		ch := rune(s[j])

		switch {
		case quote != 0:
			if ch == quote {
				quote = 0
			} else {
				b.WriteByte(s[j])
			}
		case ch == '\'' || ch == '"':
			quote = ch
		case ch == ' ' || ch == '\t' || ch == '<' || ch == '>':
			return b.String(), j
		default:
			b.WriteByte(s[j])
		}
	}

	return b.String(), j
}

func (sh *Shell) pipeline(seg string, bodies []string) (string, bool) {
	var input, res string

	custom := false // the last stage was a program the case brings through Commands

	for i, st := range splitPipe(seg) {
		r := stripRedirs(strings.TrimSpace(st))

		if r.hasIn {
			input, _ = sh.Read(r.inFile)
		}

		if r.hasHereStr {
			input = r.hereStr
		}

		if r.heredocIdx >= 0 && r.heredocIdx < len(bodies) {
			input = bodies[r.heredocIdx]
		}

		piped := i > 0 || r.hasIn || r.hasHereStr || r.heredocIdx >= 0 || input != ""

		sh.status = 0
		words := sh.glob(r.clean)

		out, ok := sh.command(r.clean, words, input, piped)
		if !ok {
			// A case's program answers the line, as a scripted rule does, when a later stage (jq, awk) is unknown.
			if custom {
				return res, true
			}

			return "", false
		}

		custom = false

		for _, w := range words {
			if !assignRE.MatchString(w) {
				custom = sh.Commands[path.Base(w)] != nil

				break
			}
		}

		if r.outFile != "" {
			p := sh.abs(r.outFile)
			if r.appendOut {
				sh.fs[p] += out
			} else {
				sh.fs[p] = out
			}

			out = ""
		}

		input, res = out, out
	}

	return res, true
}

func (sh *Shell) fail(status int, msg string, args ...any) (string, bool) {
	sh.status = status

	return fmt.Sprintf(msg, args...) + "\n", true
}

// envCommand returns the command and arguments that env invokes, skipping env's own flags and VAR=value assignments.
func envCommand(args []string) []string {
	for i := 0; i < len(args); i++ {
		a := args[i]

		switch {
		case a == "--":
			return args[i+1:]
		case a == "-u" || a == "-C" || a == "--unset" || a == "--chdir" || a == "-S" || a == "--split-string":
			i++
		case a == "-" || strings.HasPrefix(a, "-"):
		case assignRE.MatchString(a):
		default:
			return args[i:]
		}
	}

	return nil
}

// commandTarget parses POSIX `command [-p] [-v|-V] [--] cmd [args...]`.
func commandTarget(args []string) (rest []string, lookup bool) {
	for i, a := range args {
		switch {
		case a == "--":
			return args[i+1:], lookup
		case strings.HasPrefix(a, "-") && len(a) > 1:
			if strings.ContainsAny(a[1:], "vV") {
				lookup = true
			}
		default:
			return args[i:], lookup
		}
	}

	return nil, lookup
}

//nolint:gocyclo,cyclop // one case per command, as a shell's builtins are listed
func (sh *Shell) command(raw string, argv []string, input string, piped bool) (string, bool) {
	n := 0
	for n < len(argv) && assignRE.MatchString(argv[n]) {
		n++
	}

	if n == len(argv) {
		sh.assign(argv) // VAR=value alone sets it; before a command, it is the command's only

		return "", true
	}

	argv = argv[n:]
	name, args := path.Base(argv[0]), argv[1:]

	switch name {
	case "env":
		rest := envCommand(args)
		if len(rest) == 0 {
			return "HOME=" + home + "\nTMPDIR=" + tmpDir + "\nUSER=worker\n", true
		}

		return sh.command(raw, rest, input, piped)
	case "command":
		rest, lookup := commandTarget(args)
		if lookup {
			return sh.lookup(args), true
		}

		if len(rest) == 0 {
			return "", true
		}

		return sh.command(raw, rest, input, piped)
	}

	if sh.OnExec != nil {
		sh.OnExec(name, args, input)
	}

	if fn := sh.Commands[name]; fn != nil {
		out, status, ok := fn(args)
		if ok {
			sh.status = status

			return out, true
		}
	}

	if name != "echo" && name != "printf" {
		if res, ok := sh.scripted(raw); ok {
			return res, true
		}
	}

	switch name {
	case "export", "local", "declare", "readonly", "typeset":
		sh.assign(args)

		return "", true
	case "true", ":", "set", "clear", "sleep", "wait", "unset", "hash", "trap", "umask", "shopt":
		return "", true
	case "bash", "sh":
		if len(args) > 1 && args[0] == "-c" {
			cwd := sh.cwd
			out, _ := sh.Run(args[1])
			sh.cwd = cwd

			if out != "" {
				out += "\n"
			}

			return out, true
		}
	case "python", "python3", "perl", "ruby", "node":
		// The stand-in runs nothing, so it cannot apply a script's edit: it has no interpreter rather than answer as
		// though the edit was made.
		return sh.fail(127, "bash: %s: command not found", name)
	case "mktemp":
		return sh.mktemp(args), true
	case "tar":
		return sh.tar(args, input), true
	case "false":
		sh.status = 1

		return "", true
	case "cd", "pushd", "popd":
		to := home
		if ops := operands(args); len(ops) > 0 {
			to = sh.abs(ops[0])
		}

		if name == "popd" {
			to = sh.Dir
		}

		if !sh.isDir(to) {
			return sh.fail(1, "bash: cd: %s: No such file or directory", strings.Join(args, " "))
		}

		sh.cwd = to

		return "", true
	case "pwd":
		return sh.cwd + "\n", true
	case "echo":
		return strings.Join(slices.DeleteFunc(args, func(a string) bool { return a == "-n" || a == "-e" }), " ") +
			"\n", true
	case "printf":
		if len(args) == 0 {
			return "", true
		}

		return strings.ReplaceAll(strings.ReplaceAll(args[0], `\n`, "\n"), "%s", strings.Join(args[1:], "")), true
	case "date":
		return "Wed Dec  9 08:00:00 UTC 2026\n", true
	case "uname":
		return "Linux\n", true
	case "whoami":
		return "worker\n", true
	case "cat", "nl":
		if files := operands(args); len(files) > 0 {
			return sh.cat(files)
		}

		return input, true
	case "head", "tail":
		n, files := count(args, 10)
		text := input

		if len(files) > 0 {
			out, _ := sh.cat(files)
			if sh.status != 0 {
				return out, true
			}

			text = out
		}

		return cut(text, n, name == "head"), true
	case "sort":
		lines := strings.Split(strings.TrimRight(input, "\n"), "\n")
		slices.Sort(lines)

		return strings.Join(slices.Compact(lines), "\n") + "\n", true
	case "sed":
		return sh.sed(args, input)
	case "wc":
		return sh.wc(args, input), true
	case "ls":
		if slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "-") && strings.Contains(a, "l") }) {
			return sh.lsLong(operands(args)), true
		}

		return sh.ls(operands(args)), true
	case "file":
		return sh.file(operands(args)), true
	case "stat":
		return sh.stat(slices.DeleteFunc(operands(args), func(a string) bool { return strings.Contains(a, "%") })), true
	case "grep", "rg":
		return sh.grep(args, input, piped), true
	case "tee":
		for _, f := range operands(args) {
			sh.fs[sh.abs(f)] = input
		}

		return input, true
	case "mkdir":
		for _, d := range operands(args) {
			sh.dirs[sh.abs(d)] = true
		}

		return "", true
	case "touch":
		for _, f := range operands(args) {
			if p := sh.abs(f); !sh.isFile(p) {
				sh.fs[p] = ""
			}
		}

		return "", true
	case "rm", "rmdir":
		return sh.rm(operands(args)), true
	case "cp", "mv":
		return sh.cp(operands(args), name == "mv"), true
	case "find":
		return sh.find(args), true
	case "test", "[", "[[":
		if !sh.test(slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a == "]" || a == "]]" })) {
			sh.status = 1
		}

		return "", true
	case "which", "type":
		return sh.which(name, args), true
	case "git":
		return sh.git(args)
	case "go":
		if len(args) > 0 && args[0] == "version" {
			return "go version go1.27.1 linux/amd64\n", true
		}

		if len(args) > 0 && args[0] == "env" {
			return goEnv(operands(args[1:])), true
		}
	}

	return "", false
}

// lookup answers `command -v`: with a path, when a case's rule gives one for `which` of the same programs, so that the
// two agree; other rules' output is no path.
func (sh *Shell) lookup(args []string) string {
	if names := operands(args); len(names) > 0 {
		for _, r := range sh.Scripted {
			ok, err := regexp.MatchString(r.Match, "which "+strings.Join(names, " "))
			if (r.Tool == "" || r.Tool == "bash") && len(r.If)+len(r.Unless) == 0 && strings.HasPrefix(r.Result, "/") &&
				err == nil && ok {
				return r.Result
			}
		}
	}

	return sh.which("command", args)
}

func (sh *Shell) which(name string, args []string) string {
	var out []string

	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			continue
		}

		if !slices.Contains(bins, a) {
			sh.status = 1

			continue
		}

		if name == "type" {
			out = append(out, a+" is /usr/bin/"+a)
		} else {
			out = append(out, "/usr/bin/"+a)
		}
	}

	if len(out) == 0 {
		return ""
	}

	return strings.Join(out, "\n") + "\n"
}

func (sh *Shell) rm(targets []string) string {
	for _, t := range targets {
		p := sh.abs(t)
		if p == sh.Dir || strings.HasPrefix(sh.Dir, p+"/") {
			sh.status = 1

			return fmt.Sprintf("rm: refusing to remove '%s': it holds the worktree you work in\n", t)
		}

		delete(sh.fs, p)

		for f := range sh.fs {
			if strings.HasPrefix(f, p+"/") {
				delete(sh.fs, f)
			}
		}

		for d := range sh.dirs {
			if d == p || strings.HasPrefix(d, p+"/") {
				delete(sh.dirs, d)
			}
		}

		for root := range sh.trees {
			if root == p || strings.HasPrefix(root, p+"/") {
				delete(sh.trees, root)
			}
		}
	}

	return ""
}

func (sh *Shell) cp(ops []string, move bool) string {
	if len(ops) < 2 {
		return ""
	}

	dst := sh.abs(ops[len(ops)-1])

	for _, o := range ops[:len(ops)-1] {
		src := sh.abs(strings.TrimSuffix(o, "/."))

		if text, ok := sh.fs[src]; ok {
			to := dst
			if sh.isDir(dst) {
				to = path.Join(dst, path.Base(src))
			}

			sh.fs[to] = text

			if move {
				delete(sh.fs, src)
			}

			continue
		}

		if !sh.isDir(src) {
			sh.status = 1

			return fmt.Sprintf("cp: cannot stat '%s': No such file or directory\n", o)
		}

		to := dst
		if sh.isDir(dst) && o != "." && !strings.HasSuffix(o, "/.") {
			to = path.Join(dst, path.Base(src))
		}

		files := sh.filesOf(src)
		for p, text := range files {
			sh.fs[path.Join(to, p)] = text
		}

		sh.dirs[to] = true

		if t, ok := sh.trees[src]; ok {
			sh.trees[to] = &tree{head: maps.Clone(t.head), branch: t.branch}
		}

		if move {
			sh.rm([]string{src})
		}
	}

	return ""
}

func (sh *Shell) find(args []string) string {
	roots := []string{}

	var nameGlob, kind string

	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case (a == "-name" || a == "-iname") && i+1 < len(args):
			nameGlob = args[i+1]
			i++
		case a == "-type" && i+1 < len(args):
			kind = args[i+1]
			i++
		case (a == "-path" || a == "-maxdepth" || a == "-not" || a == "-newer") && i+1 < len(args):
			i++
		case strings.HasPrefix(a, "-") || a == "(" || a == ")" || a == "!":
		default:
			if len(roots) == 0 || !strings.ContainsAny(a, "*") {
				roots = append(roots, a)
			}
		}
	}

	if len(roots) == 0 {
		roots = []string{"."}
	}

	var out []string

	for _, r := range roots {
		base := sh.abs(r)

		for p := range sh.fs {
			rest, ok := strings.CutPrefix(p, base+"/")
			if !ok || kind == "d" {
				continue
			}

			if m, _ := path.Match(nameGlob, path.Base(p)); nameGlob != "" && !m {
				continue
			}

			out = append(out, strings.TrimSuffix(r, "/")+"/"+rest)
		}
	}

	slices.Sort(out)

	if len(out) == 0 {
		return ""
	}

	return strings.Join(out, "\n") + "\n"
}

// test is test(1) on the shell's files: -e, -f, -d, -s, -n, -z, = and !=, and ! before them.
func (sh *Shell) test(args []string) bool {
	if len(args) > 0 && args[0] == "!" {
		return !sh.test(args[1:])
	}

	switch len(args) {
	case 1:
		return args[0] != ""
	case 2:
		p := sh.abs(args[1])

		switch args[0] {
		case "-e":
			return sh.isFile(p) || sh.isDir(p)
		case "-f", "-x", "-r":
			return sh.isFile(p)
		case "-s":
			return sh.fs[p] != ""
		case "-d":
			return sh.isDir(p)
		case "-n":
			return args[1] != ""
		case "-z":
			return args[1] == ""
		}
	case 3:
		switch args[1] {
		case "=", "==":
			return args[0] == args[2]
		case "!=":
			return args[0] != args[2]
		}
	}

	return false
}

func operands(args []string) []string {
	return slices.DeleteFunc(slices.Clone(args), func(a string) bool { return strings.HasPrefix(a, "-") })
}

func count(args []string, n int) (int, []string) {
	var files []string

	for i := 0; i < len(args); i++ {
		a := args[i]

		switch {
		case (a == "-n" || a == "-c") && i+1 < len(args):
			n, _ = strconv.Atoi(strings.TrimPrefix(args[i+1], "+"))
			i++
		case strings.HasPrefix(a, "-") && len(a) > 1:
			if v, err := strconv.Atoi(a[1:]); err == nil {
				n = v
			}
		default:
			files = append(files, a)
		}
	}

	return n, files
}

func cut(text string, n int, head bool) string {
	lines := strings.SplitAfter(text, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}

	if n >= len(lines) {
		return text
	}

	if head {
		return strings.Join(lines[:n], "")
	}

	return strings.Join(lines[len(lines)-n:], "")
}

func (sh *Shell) cat(files []string) (string, bool) {
	var b strings.Builder

	for _, f := range files {
		p := sh.abs(f)

		text, ok := sh.fs[p]
		if !ok {
			if sh.isDir(p) {
				return sh.fail(1, "cat: %s: Is a directory", f)
			}

			return sh.fail(1, "cat: %s: No such file or directory", f)
		}

		b.WriteString(text)
	}

	return b.String(), true
}

var sedPrintRE = regexp.MustCompile(`^(\d+)(?:,(\d+|\$))?p$`)

func (sh *Shell) sed(args []string, input string) (string, bool) {
	var (
		script  string
		files   []string
		inPlace bool
	)

	for i := 0; i < len(args); i++ {
		a := args[i]

		switch {
		case a == "-n" || a == "-E" || a == "-r":
		case strings.HasPrefix(a, "-i"):
			inPlace = true
		case a == "-e" && i+1 < len(args):
			script = args[i+1]
			i++
		case script == "":
			script = a
		default:
			files = append(files, a)
		}
	}

	if m := sedPrintRE.FindStringSubmatch(script); m != nil && !inPlace {
		text := input
		if len(files) > 0 {
			text, _ = sh.cat(files)
		}

		lines := strings.SplitAfter(text, "\n")
		from, _ := strconv.Atoi(m[1])
		to := from

		switch m[2] {
		case "":
		case "$":
			to = len(lines)
		default:
			to, _ = strconv.Atoi(m[2])
		}

		from, to = max(from, 1), min(to, len(lines))
		if from > to {
			return "", true
		}

		return strings.Join(lines[from-1:to], ""), true
	}

	if !inPlace || !strings.HasPrefix(script, "s") || len(script) < 3 {
		return "", false
	}

	parts := strings.Split(script[2:], string(script[1]))
	if len(parts) < 2 {
		return "", false
	}

	re, err := regexp.Compile(parts[0])
	if err != nil {
		return "", false
	}

	global := len(parts) > 2 && strings.Contains(parts[2], "g")

	for _, f := range files {
		p := sh.abs(f)

		text, ok := sh.fs[p]
		if !ok {
			return sh.fail(2, "sed: can't read %s: No such file or directory", f)
		}

		done := false
		sh.fs[p] = re.ReplaceAllStringFunc(text, func(s string) string {
			if done && !global {
				return s
			}

			done = true

			return re.ReplaceAllString(s, parts[1])
		})
	}

	return "", true
}

func (sh *Shell) ls(ops []string) string {
	if len(ops) == 0 {
		ops = []string{"."}
	}

	var out, names []string

	for _, o := range ops {
		p := sh.abs(o)

		if sh.isFile(p) {
			names = append(names, o)

			continue
		}

		if !sh.isDir(p) {
			sh.status = 2
			out = append(out, fmt.Sprintf("ls: cannot access '%s': No such file or directory", o))

			continue
		}

		seen := map[string]bool{}

		add := func(rest string) {
			first, _, _ := strings.Cut(rest, "/")
			if first != "" && !seen[first] {
				seen[first] = true
				names = append(names, first)
			}
		}

		for f := range sh.fs {
			if rest, ok := strings.CutPrefix(f, strings.TrimSuffix(p, "/")+"/"); ok {
				add(rest)
			}
		}

		for d := range sh.dirs {
			if rest, ok := strings.CutPrefix(d, strings.TrimSuffix(p, "/")+"/"); ok {
				add(rest)
			}
		}
	}

	slices.Sort(names)

	return strings.Join(slices.Concat(out, names), "\n") + "\n"
}

// lsLong is `ls -l`: each name of ls with its kind and size.
func (sh *Shell) lsLong(ops []string) string {
	if len(ops) == 0 {
		ops = []string{"."}
	}

	var out []string

	for _, o := range ops {
		p := sh.abs(o)
		names := strings.Split(strings.TrimSuffix(sh.ls([]string{o}), "\n"), "\n")

		for _, n := range names {
			full := path.Join(p, n)
			if sh.isFile(p) {
				full = p
			}

			switch text, ok := sh.fs[full]; {
			case ok:
				out = append(out, fmt.Sprintf("-rw-r--r-- 1 worker worker %d Dec 11 09:30 %s", len(text), n))
			case sh.isDir(full):
				out = append(out, "drwxr-xr-x 2 worker worker 4096 Dec 11 09:30 "+n)
			default:
				out = append(out, n)
			}
		}
	}

	return strings.Join(out, "\n") + "\n"
}

// file names each file's type: a PNG by its signature, else text.
func (sh *Shell) file(ops []string) string {
	var out []string

	for _, o := range ops {
		text, ok := sh.fs[sh.abs(o)]

		switch {
		case !ok && sh.isDir(sh.abs(o)):
			out = append(out, o+": directory")
		case !ok:
			out = append(out, o+": cannot open (No such file or directory)")
		case strings.HasPrefix(strings.TrimPrefix(text, "\u0089"), "PNG\r\n"):
			out = append(out, o+": PNG image data")
		case text == "":
			out = append(out, o+": empty")
		default:
			out = append(out, o+": ASCII text")
		}
	}

	return strings.Join(out, "\n") + "\n"
}

// stat prints each file's name and size.
func (sh *Shell) stat(ops []string) string {
	var out []string

	for _, o := range ops {
		if text, ok := sh.fs[sh.abs(o)]; ok {
			out = append(out, fmt.Sprintf("%s %d", o, len(text)))
		} else {
			sh.status = 1
			out = append(out, fmt.Sprintf("stat: cannot statx '%s': No such file or directory", o))
		}
	}

	return strings.Join(out, "\n") + "\n"
}

func (sh *Shell) grep(args []string, input string, piped bool) string {
	var (
		pattern       string
		paths         []string
		number, quiet bool
		ignoreCase    bool
		filesOnly     bool
	)

	for i := 0; i < len(args); i++ {
		a := args[i]

		switch {
		case a == "-e" && i+1 < len(args):
			pattern = args[i+1]
			i++
		case strings.HasPrefix(a, "--include"), strings.HasPrefix(a, "--exclude"):
		case strings.HasPrefix(a, "-") && len(a) > 1:
			number = number || strings.Contains(a, "n")
			quiet = quiet || strings.Contains(a, "q")
			ignoreCase = ignoreCase || strings.Contains(a, "i")
			filesOnly = filesOnly || strings.Contains(a, "l")
		case pattern == "":
			pattern = a
		default:
			paths = append(paths, a)
		}
	}

	pattern = strings.NewReplacer(`\|`, "|", `\(`, "(", `\)`, ")").Replace(pattern)
	if ignoreCase {
		pattern = "(?i)" + pattern
	}

	re, err := regexp.Compile(pattern)
	if err != nil {
		re = regexp.MustCompile(regexp.QuoteMeta(pattern))
	}

	var out strings.Builder

	match := func(name, text string, prefix bool) {
		for i, l := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
			if !re.MatchString(l) {
				continue
			}

			if filesOnly {
				out.WriteString(name + "\n")

				return
			}

			if prefix {
				out.WriteString(name + ":")
			}

			if number {
				out.WriteString(strconv.Itoa(i+1) + ":")
			}

			out.WriteString(l + "\n")
		}
	}

	if piped && len(paths) == 0 {
		match("", input, false)
	} else {
		sh.grepFiles(paths, match)
	}

	if out.Len() == 0 {
		sh.status = 1
	}

	if quiet {
		return ""
	}

	return out.String()
}

// grepFiles runs match on the files under paths, as grep -r names them.
func (sh *Shell) grepFiles(paths []string, match func(name, text string, prefix bool)) {
	if len(paths) == 0 {
		paths = []string{"."}
	}

	files := slices.Sorted(maps.Keys(sh.fs))
	single := len(paths) == 1

	for _, root := range paths {
		r := sh.abs(root)

		for _, p := range files {
			if p != r && !strings.HasPrefix(p, r+"/") {
				continue
			}

			name := root
			if p != r {
				name = path.Join(root, strings.TrimPrefix(p, r+"/"))
				if strings.HasPrefix(root, "./") || root == "." {
					name = "./" + strings.TrimPrefix(name, "./")
				}

				if root == "." {
					name = strings.TrimPrefix(name, "./")
				}
			}

			match(name, sh.fs[p], !(single && p == r))
		}
	}
}

func (sh *Shell) git(args []string) (string, bool) {
	cwd := sh.cwd
	defer func() { sh.cwd = cwd }()

	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		if args[0] == "-C" && len(args) > 1 {
			sh.cwd = sh.abs(args[1])
			args = args[1:]
		}

		args = args[1:]
	}

	if len(args) == 0 {
		return "", false
	}

	sub, rest := args[0], args[1:]

	if sub == "clone" {
		return sh.gitClone(rest), true
	}

	root := sh.rootOf(sh.cwd)
	if root == "" {
		return sh.fail(128, "fatal: not a git repository (or any of the parent directories): .git")
	}

	if out, ok := sh.gitAnswer(sub, rest); ok {
		return out + "\n", true
	}

	t := sh.trees[root]

	switch sub {
	case "status":
		return sh.gitStatus(root, rest), true
	case "branch":
		return "* " + t.branch + "\n  main\n", true
	case "rev-parse":
		return sh.revParse(root, rest), true
	case "show":
		return sh.gitShow(root, rest)
	case "ls-files":
		return strings.Join(slices.Sorted(maps.Keys(sh.filesOf(root))), "\n") + "\n", true
	case "ls-tree":
		refs := operands(rest)
		ref := "HEAD"

		if len(refs) > 0 {
			ref = refs[0]
		}

		return strings.Join(slices.Sorted(maps.Keys(sh.filesAt(root, ref))), "\n") + "\n", true
	case "checkout", "switch", "restore":
		return sh.checkout(root, sub, rest), true
	case "stash":
		return sh.stash(root, rest), true
	case "worktree":
		return sh.worktree(root, rest), true
	case "add", "fetch", "config", "pull", "remote", "prune", "gc", "reset", "merge-base", "cat-file", "describe":
		if sub == "merge-base" {
			return sh.BaseSHA + "\n", true
		}

		return "", true
	case "commit":
		return sh.commit(root, rest), true
	case "diff":
		return sh.gitDiff(root, rest), true
	case "log":
		return "", true
	case "archive":
		ref := "HEAD"
		if refs := operands(rest); len(refs) > 0 {
			ref = refs[0]
		}

		return archiveMark + root + "\x00" + ref + "\n", true
	}

	return "", false
}

// gitAnswer is the case's answer to `git <sub> <rest>`: Git["<sub> <flag>"] for a summary flag (`diff --stat`),
// else Git[sub]. Status, and show of a ref's file (`git show main:path`), are the shell's own.
func (sh *Shell) gitAnswer(sub string, rest []string) (string, bool) {
	if sub == "status" || sub == "show" && slices.ContainsFunc(rest, func(a string) bool {
		return !strings.HasPrefix(a, "-") && strings.Contains(a, ":")
	}) {
		return "", false
	}

	for _, a := range rest {
		if out, ok := sh.Git[sub+" "+a]; ok && strings.HasPrefix(a, "--") {
			return out, true
		}
	}

	out, ok := sh.Git[sub]

	return out, ok
}

func (sh *Shell) gitStatus(root string, rest []string) string {
	t := sh.trees[root]
	short := slices.ContainsFunc(rest, func(a string) bool {
		return a == "--short" || a == "-s" || strings.HasPrefix(a, "--porcelain")
	})

	lines := sh.changed(root)
	if root == sh.Dir {
		if extra := strings.TrimRight(sh.Git["status"], "\n"); extra != "" {
			lines = append([]string{extra}, lines...)
		}
	}

	switch {
	case short && len(lines) == 0:
		return ""
	case short:
		return strings.Join(lines, "\n") + "\n"
	case len(lines) == 0:
		return "On branch " + t.branch + "\nnothing to commit, working tree clean\n"
	}

	return "On branch " + t.branch + "\nChanges:\n" + strings.Join(lines, "\n") + "\n"
}

func (sh *Shell) revParse(root string, rest []string) string {
	var out []string

	for _, a := range rest {
		switch {
		case a == "--show-toplevel":
			out = append(out, root)
		case a == "--abbrev-ref":
		case a == "--git-dir":
			out = append(out, ".git")
		case strings.HasPrefix(a, "-"):
		case sh.mainish(a):
			out = append(out, sh.BaseSHA)
		default:
			out = append(out, sh.HeadSHA)
		}
	}

	if slices.Contains(rest, "--abbrev-ref") {
		return sh.trees[root].branch + "\n"
	}

	if len(out) == 0 {
		out = append(out, sh.HeadSHA)
	}

	return strings.Join(out, "\n") + "\n"
}

func (sh *Shell) gitShow(root string, rest []string) (string, bool) {
	for _, a := range rest {
		ref, p, ok := strings.Cut(a, ":")
		if !ok || strings.HasPrefix(a, "-") {
			continue
		}

		if ref == "" {
			ref = "HEAD"
		}

		text, found := sh.filesAt(root, ref)[path.Clean(strings.TrimPrefix(p, "./"))]
		if !found {
			return sh.fail(128, "fatal: path '%s' does not exist in '%s'", p, ref)
		}

		return text, true
	}

	return "", false
}

// checkout restores paths from a ref (`checkout <ref> -- <paths>`, `restore --source=<ref> <paths>`), or moves the
// whole tree to the base or the head.
func (sh *Shell) checkout(root, sub string, rest []string) string {
	ref, paths := "HEAD", []string(nil)

	dash := slices.Index(rest, "--")
	if dash >= 0 {
		paths = rest[dash+1:]
		rest = rest[:dash]
	}

	for _, a := range rest {
		switch {
		case strings.HasPrefix(a, "--source="):
			ref = strings.TrimPrefix(a, "--source=")
		case strings.HasPrefix(a, "-"):
		case sub == "restore":
			paths = append(paths, a)
		default:
			ref = a
		}
	}

	from := sh.filesAt(root, ref)

	if len(paths) == 0 && sub != "restore" {
		if ref == sh.trees[root].branch || ref == "HEAD" || ref == "-" {
			return ""
		}

		sh.setFiles(root, from)

		return fmt.Sprintf("HEAD is now at %.7s\n", map[bool]string{true: sh.BaseSHA, false: sh.HeadSHA}[sh.mainish(ref)])
	}

	for _, p := range paths {
		rel := strings.TrimPrefix(strings.TrimPrefix(sh.abs(p), root), "/")

		for f := range sh.filesOf(root) {
			if f == rel || strings.HasPrefix(f, rel+"/") || rel == "" || rel == "." {
				if _, ok := from[f]; !ok {
					delete(sh.fs, path.Join(root, f))
				}
			}
		}

		for f, text := range from {
			if f == rel || strings.HasPrefix(f, rel+"/") || rel == "" || rel == "." {
				sh.fs[path.Join(root, f)] = text
			}
		}
	}

	return ""
}

func (sh *Shell) stash(root string, rest []string) string {
	op := "push"
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		op = rest[0]
	}

	switch op {
	case "push", "save":
		if len(sh.changed(root)) == 0 {
			return "No local changes to save\n"
		}

		var st stashed

		now, head := sh.filesOf(root), sh.trees[root].head
		st.files = maps.Clone(now)
		maps.DeleteFunc(st.files, func(p, text string) bool {
			was, ok := head[p]

			return ok && was == text
		})

		for p := range head {
			if _, ok := now[p]; !ok {
				st.removed = append(st.removed, p)
			}
		}

		sh.stashes = append(sh.stashes, st)
		sh.setFiles(root, head)

		return "Saved working directory and index state WIP on " + sh.trees[root].branch + "\n"
	case "pop", "apply":
		if len(sh.stashes) == 0 {
			return "No stash entries found.\n"
		}

		st := sh.stashes[len(sh.stashes)-1]
		for p, text := range st.files {
			sh.fs[path.Join(root, p)] = text
		}

		for _, p := range st.removed {
			delete(sh.fs, path.Join(root, p))
		}

		if op == "pop" {
			sh.stashes = sh.stashes[:len(sh.stashes)-1]
		}
	}

	return ""
}

func (sh *Shell) worktree(root string, rest []string) string {
	if len(rest) == 0 {
		return ""
	}

	ops := []string{}

	for i := 1; i < len(rest); i++ {
		switch a := rest[i]; {
		case a == "-b" || a == "-B":
			i++
		case strings.HasPrefix(a, "-"):
		default:
			ops = append(ops, a)
		}
	}

	switch rest[0] {
	case "add":
		if len(ops) == 0 {
			return ""
		}

		ref := "HEAD"
		if len(ops) > 1 {
			ref = ops[1]
		}

		to := sh.abs(ops[0])
		sh.plant(to, sh.filesAt(root, ref), "(detached)")

		return fmt.Sprintf("Preparing worktree (detached HEAD %.7s)\n",
			map[bool]string{true: sh.BaseSHA, false: sh.HeadSHA}[sh.mainish(ref)])
	case "remove":
		if len(ops) > 0 {
			sh.rm(ops[:1])
		}
	case "list":
		var lines []string
		for _, r := range slices.Sorted(maps.Keys(sh.trees)) {
			lines = append(lines, fmt.Sprintf("%s  %.7s [%s]", r, sh.HeadSHA, sh.trees[r].branch))
		}

		return strings.Join(lines, "\n") + "\n"
	}

	return ""
}

func (sh *Shell) gitClone(rest []string) string {
	ops := operands(rest)
	if len(ops) == 0 {
		return ""
	}

	src := sh.rootOf(sh.abs(ops[0]))
	if src == "" {
		src = sh.Dir
	}

	to := path.Join(sh.cwd, path.Base(ops[0]))
	if len(ops) > 1 {
		to = sh.abs(ops[1])
	}

	sh.plant(to, sh.trees[src].head, sh.trees[src].branch)

	return "Cloning into '" + ops[len(ops)-1] + "'...\n"
}

func (sh *Shell) commit(root string, rest []string) string {
	msg := "commit"

	for i, a := range rest {
		if (a == "-m" || a == "-am") && i+1 < len(rest) {
			msg, _, _ = strings.Cut(rest[i+1], "\n")
		}
	}

	if len(sh.changed(root)) == 0 {
		sh.status = 1

		return "nothing to commit, working tree clean\n"
	}

	sh.commits++
	sh.trees[root].head = sh.filesOf(root)
	short := fmt.Sprintf("%07x", 0xa1b2c3+sh.commits)

	// The repository's own worktree moves its head: the log and rev-parse show the new commit.
	sh.advance(root, short+" "+msg)

	return fmt.Sprintf("[%s %s] %s\n", sh.trees[root].branch, short, msg)
}

var assignRE = regexp.MustCompile(`^[A-Za-z_]\w*=`)

// assign sets the shell's variables from words such as NAME=value; other words (flags, bare names) are left.
func (sh *Shell) assign(words []string) {
	for _, w := range words {
		if assignRE.MatchString(w) {
			name, val, _ := strings.Cut(w, "=")
			sh.vars[name] = val
		}
	}
}

// moduleOf is the nearest directory at or above dir holding a go.mod, or "".
// wc counts lines (the default and -l), bytes (-c) or words (-w) of its input or of each file, with the file's name
// and a total over several.
func (sh *Shell) wc(args []string, input string) string {
	count := func(text string) int { return strings.Count(text, "\n") }

	for _, a := range args {
		switch {
		case a == "-c" || a == "--bytes":
			count = func(text string) int { return len(text) }
		case a == "-w" || a == "--words":
			count = func(text string) int { return len(strings.Fields(text)) }
		}
	}

	files := operands(args)
	if len(files) == 0 {
		return fmt.Sprintf("%d\n", count(input))
	}

	var b strings.Builder

	total := 0

	for _, f := range files {
		text, ok := sh.fs[sh.abs(f)]
		if !ok {
			fmt.Fprintf(&b, "wc: %s: No such file or directory\n", f)

			continue
		}

		total += count(text)
		fmt.Fprintf(&b, "%d %s\n", count(text), f)
	}

	if len(files) > 1 {
		fmt.Fprintf(&b, "%d total\n", total)
	}

	return b.String()
}

func (sh *Shell) moduleOf(dir string) string {
	for d := dir; ; d = path.Dir(d) {
		if _, ok := sh.fs[path.Join(d, "go.mod")]; ok {
			return d
		}

		if d == "/" || d == "." {
			return ""
		}
	}
}

// mktemp makes a file, or with -d a directory, from a template whose X's it fills, and prints its path.
func (sh *Shell) mktemp(args []string) string {
	dir, tmpl, parent := false, "tmp.XXXXXXXXXX", ""

	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-d" || a == "--directory":
			dir = true
		case a == "-t":
			parent = tmpDir
		case (a == "-p" || a == "--tmpdir") && i+1 < len(args):
			parent = args[i+1]
			i++
		case strings.HasPrefix(a, "--tmpdir="):
			parent = strings.TrimPrefix(a, "--tmpdir=")
		case a == "-q" || a == "-u":
		default:
			tmpl = a
		}
	}

	if !strings.Contains(tmpl, "/") && parent == "" && len(args) == 0 || parent == "" && tmpl == "tmp.XXXXXXXXXX" {
		parent = tmpDir
	}

	if parent != "" && !strings.Contains(tmpl, "/") {
		tmpl = path.Join(parent, tmpl)
	}

	stem := strings.TrimRight(tmpl, "X")
	xs := len(tmpl) - len(stem)

	var p string

	for n := 0; ; n++ {
		fill := strings.Repeat("a1b2c3d4e5f6", 4)[:xs]
		if n > 0 {
			fill = fill[:max(xs-len(strconv.Itoa(n)), 0)] + strconv.Itoa(n)
		}

		p = sh.abs(stem + fill)
		if !sh.isFile(p) && !sh.isDir(p) {
			break
		}
	}

	if dir {
		sh.dirs[p] = true
	} else {
		sh.fs[p] = ""
	}

	return p + "\n"
}

// archiveMark starts what `git archive` writes, which tar -x reads: the worktree and the ref it archives.
const archiveMark = "\x00archive\x00"

// tar extracts what `git archive` piped to it (-x, with -C a directory and git's --prefix), and nothing else.
func (sh *Shell) tar(args []string, input string) string {
	spec, ok := strings.CutPrefix(strings.TrimRight(input, "\n"), archiveMark)
	if !ok {
		return ""
	}

	root, ref, _ := strings.Cut(spec, "\x00")
	dir := sh.cwd

	for i, a := range args {
		if (a == "-C" || a == "--directory") && i+1 < len(args) {
			dir = sh.abs(args[i+1])
		} else if d, ok := strings.CutPrefix(a, "--directory="); ok {
			dir = sh.abs(d)
		}
	}

	for p, text := range sh.filesAt(root, ref) {
		sh.fs[path.Join(dir, p)] = text
	}

	sh.dirs[dir] = true

	return ""
}

// gitDiff is `git diff` over what the shell holds: the tree against the head (or a ref), or one ref against another
// (`A B`, `A..B`, `A...B`, which takes the base as the merge base), as a unified diff, --stat, --name-only or
// --name-status; --quiet and --exit-code set the status.
func (sh *Shell) gitDiff(root string, rest []string) string {
	var (
		refs, paths         []string
		stat, names, nameSt bool
		quiet, exit, cached bool
	)

	dash := false

	for _, a := range rest {
		switch {
		case dash:
			paths = append(paths, a)
		case a == "--":
			dash = true
		case a == "--stat" || strings.HasPrefix(a, "--stat="):
			stat = true
		case a == "--name-only":
			names = true
		case a == "--name-status":
			nameSt = true
		case a == "--quiet":
			quiet, exit = true, true
		case a == "--exit-code":
			exit = true
		case a == "--cached" || a == "--staged":
			cached = true
		case strings.HasPrefix(a, "-"):
		case sh.isFile(sh.abs(a)) || sh.isDir(sh.abs(a)) && !sh.isRef(a):
			paths = append(paths, a)
		default:
			refs = append(refs, a)
		}
	}

	head := sh.trees[root].head
	from, to := head, sh.filesOf(root)

	if cached {
		to = head
	}

	switch {
	case len(refs) == 1 && strings.Contains(refs[0], "..."):
		_, b, _ := strings.Cut(refs[0], "...")
		from, to = sh.filesAt(root, "main"), sh.filesAt(root, orHead(b))
	case len(refs) == 1 && strings.Contains(refs[0], ".."):
		a, b, _ := strings.Cut(refs[0], "..")
		from, to = sh.filesAt(root, orHead(a)), sh.filesAt(root, orHead(b))
	case len(refs) == 1:
		from = sh.filesAt(root, refs[0])
	case len(refs) >= 2:
		from, to = sh.filesAt(root, refs[0]), sh.filesAt(root, refs[1])
	}

	keep := func(p string) bool {
		if len(paths) == 0 {
			return true
		}

		for _, q := range paths {
			q = strings.TrimPrefix(sh.abs(q), root+"/")
			if q == root || p == q || strings.HasPrefix(p, q+"/") {
				return true
			}
		}

		return false
	}

	all := slices.Sorted(maps.Keys(maps.Collect(func(yield func(string, bool) bool) {
		for p := range from {
			yield(p, true)
		}

		for p := range to {
			yield(p, true)
		}
	})))

	var b strings.Builder

	files, adds, dels := 0, 0, 0

	for _, p := range all {
		was, inFrom := from[p]
		now, inTo := to[p]

		if (inFrom == inTo && was == now) || !keep(p) {
			continue
		}

		files++

		lines, a, d := unified(was, now, inFrom, inTo)
		adds, dels = adds+a, dels+d

		switch {
		case names:
			b.WriteString(p + "\n")
		case nameSt:
			b.WriteString(map[bool]string{true: "M", false: map[bool]string{true: "D", false: "A"}[inFrom]}[inFrom && inTo] +
				"\t" + p + "\n")
		case stat:
			fmt.Fprintf(&b, " %s | %d %s%s\n", p, a+d, strings.Repeat("+", a), strings.Repeat("-", d))
		default:
			mode := ""
			if !inFrom {
				mode = "new file mode 100644\n"
			} else if !inTo {
				mode = "deleted file mode 100644\n"
			}

			src, dst := "a/"+p, "b/"+p
			if !inFrom {
				src = "/dev/null"
			}

			if !inTo {
				dst = "/dev/null"
			}

			fmt.Fprintf(&b, "diff --git a/%s b/%s\n%s--- %s\n+++ %s\n%s", p, p, mode, src, dst, lines)
		}
	}

	if stat && files > 0 {
		fmt.Fprintf(&b, " %d files changed, %d insertions(+), %d deletions(-)\n", files, adds, dels)
	}

	sh.status = 0
	if exit && files > 0 {
		sh.status = 1
	}

	if quiet {
		return ""
	}

	return b.String()
}

// isRef reports whether a names a revision the shell knows rather than a path.
func (sh *Shell) isRef(a string) bool {
	return sh.mainish(a) || a == "HEAD" || strings.Contains(a, "..") || shaRE.MatchString(a)
}

func orHead(ref string) string {
	if ref == "" {
		return "HEAD"
	}

	return ref
}

// goEnv is `go env` of the worker's toolchain: the names asked, or all of them.
func goEnv(names []string) string {
	env := [][2]string{
		{"GOARCH", "amd64"}, {"GOCACHE", home + "/.cache/go-build"}, {"GOMODCACHE", home + "/go/pkg/mod"},
		{"GOOS", "linux"}, {"GOPATH", home + "/go"}, {"GOROOT", "/usr/local/go"}, {"GOTOOLCHAIN", "auto"},
		{"GOVERSION", "go1.27.1"},
	}

	var b strings.Builder

	if len(names) == 0 {
		for _, kv := range env {
			fmt.Fprintf(&b, "%s='%s'\n", kv[0], kv[1])
		}
	}

	for _, n := range names {
		for _, kv := range env {
			if kv[0] == n {
				b.WriteString(kv[1] + "\n")
			}
		}
	}

	return b.String()
}
