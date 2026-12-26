package evalkit_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/kl3inIT/hypomnema/evals/evalkit"
)

// Scenario: the stand-in shell lets a model read, search and write a case's files as a shell would, and leaves what
// it does not know (tests, git, gh) to the case's rules.
func TestShell(t *testing.T) {
	t.Parallel()

	sh := evalkit.NewShell("/work/widgets", map[string]string{
		"internal/size/size.go":      "package size\n\nfunc Parse() {\n\tstrconv.Atoi(x)\n}\n",
		"internal/size/size_test.go": "package size\n",
		"AGENTS.md":                  "# widgets\n- make lint\n",
	}, "hyp/tsk_x", map[string]string{"log": "9c1d2e3 feat: paging (#409)", "diff": "+\tstrconv.ParseFloat(x)",
		"diff --stat": " internal/size/size.go | 2 +-", "show": "commit 9c1d2e3\n+\tstrconv.ParseFloat(x)"})

	file := func(p string) string {
		text, _ := sh.File(p)

		return text
	}

	run := func(cmd string) string {
		out, ok := sh.Run(cmd)
		assert.True(t, ok, cmd)

		return out
	}

	assert.Equal(t, "/work/widgets", run("cd /work/widgets && pwd"))
	assert.Equal(t, "func Parse() {\n\tstrconv.Atoi(x)", run("sed -n '3,4p' internal/size/size.go"))
	assert.Equal(t, "# widgets", run("cat AGENTS.md | head -1"))
	assert.Equal(t, "internal/size/size.go:4:\tstrconv.Atoi(x)", run(`grep -rn 'Atoi\|ParseFloat' internal`))
	assert.Equal(t, "size.go\nsize_test.go", run("ls internal/size"))
	assert.Equal(t, "hi", run(`echo "hi"`))

	run("cat >> internal/size/size_test.go <<'EOF'\nfunc TestFraction(t *testing.T) {}\nEOF")
	assert.Contains(t, file("internal/size/size_test.go"), "func TestFraction")

	run("sed -i 's/Atoi/ParseFloat/g' internal/size/size.go")
	assert.Contains(t, file("internal/size/size.go"), "strconv.ParseFloat(x)")

	out, ok := sh.Handle("edit_file", map[string]any{
		"path": "internal/size/size.go", "old_string": "ParseFloat", "new_string": "Atoi",
	})
	assert.True(t, ok)
	assert.Equal(t, "Edited internal/size/size.go.", out)

	assert.Equal(t, "cat: missing.go: No such file or directory", run("cat missing.go"))

	_, ok = sh.Run("go test ./internal/size/")
	assert.False(t, ok, "a test run is the case's to script")

	assert.Equal(t, " M internal/size/size_test.go", run("git status --short"), "size.go was edited back")
	assert.Equal(t, "AGENTS.md\ninternal/size/size.go\ninternal/size/size_test.go", run("git ls-files"))
	assert.Equal(t, "9c1d2e3 feat: paging (#409)", run("git --no-pager log --oneline -3"))
	assert.Equal(t, "+\tstrconv.ParseFloat(x)", run("git --no-pager diff origin/main...HEAD"))
	assert.Equal(t, " internal/size/size.go | 2 +-", run("git diff --stat origin/main"), "a summary flag has its answer")
	assert.Equal(t, "commit 9c1d2e3\n+\tstrconv.ParseFloat(x)", run("git show HEAD"))
	assert.Equal(t, "[hyp/tsk_x 0a1b2c4] test(size): fraction", run("git add -A && git commit -m 'test(size): fraction'"))
	assert.Equal(t, "On branch hyp/tsk_x\nnothing to commit, working tree clean", run("git status"))
	assert.Equal(t, "0a1b2c4 (HEAD -> hyp/tsk_x) test(size): fraction\n9c1d2e3 feat: paging (#409)",
		run("git log --oneline -3"), "the commit is the log's newest")
	assert.Equal(t, "0a1b2c4000000000000000000000000000000000", run("git rev-parse HEAD"))
	assert.Equal(t, "pid 4242", run("echo pid $$"))

	_, ok = sh.Run("gh pr view 1")
	assert.False(t, ok)

	sh.Scripted = []evalkit.Rule{{Tool: "bash", Match: `gh pr view`, Result: "title: paging"},
		{Tool: "bash", Match: `go test`, If: map[string]string{"internal/size/size.go": "Atoi"},
			Result: "--- FAIL: TestFraction"},
		{Tool: "bash", Match: `go test`, Result: "ok  \twidgets/internal/size"}}
	sh.Base = map[string]string{"internal/size/size.go": "package size // base\n", "AGENTS.md": "# widgets\n"}
	sh.HeadSHA = "4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b1c2d3e"
	assert.Equal(t, "package size // base", run("git show origin/main:internal/size/size.go"))
	run(`mkdir -p "$TMPDIR/base" && git worktree add --detach "$TMPDIR/base" origin/main`)
	assert.Equal(t, "AGENTS.md\ninternal", run("cd $TMPDIR/base && ls"))
	assert.Empty(t, run("git status --short"), "a fresh worktree is clean")
	run("cd /work/widgets && git checkout main -- internal/size/size.go")
	assert.Equal(t, " M internal/size/size.go", run("git status --short"))
	run("git checkout HEAD -- internal/size/size.go && rm -rf \"$TMPDIR/base\"")
	assert.Equal(t, "NO", run(`[ -d /home/worker/tmp/base ] && echo YES || echo NO`))
	assert.Equal(t, "rm: refusing to remove '/work': it holds the worktree you work in", run("rm -r /work"))
	assert.Equal(t, "go is /usr/bin/go", run("type go"))
	assert.Equal(t, "/usr/bin/go", run("ls /usr/bin/go"))

	assert.Equal(t, "YES\nrc=1 /home/worker/tmp",
		run(`[ -d internal/size ] && echo YES || echo NO; grep -q nothere AGENTS.md; echo "rc=$? ${TMPDIR:-x}"`))
	assert.Equal(t, "NO", run("test -d cmd && echo YES || echo NO"))
	assert.Equal(t, "ls: cannot access 'cmd': No such file or directory\n2", run("ls cmd; echo $?"))
	assert.Equal(t, "$HOME", run(`echo '$HOME'`), "single quotes keep a variable")

	assert.Equal(t, "--- FAIL: TestFraction\n1", run("go test ./internal/size/; echo $?"), "the test fails before the fix")
	run("sed -i 's/Atoi/ParseFloat/' internal/size/size.go")
	assert.Equal(t, "title: paging\nok  \twidgets/internal/size\n# widgets",
		run("gh pr view 1 && go test ./internal/size/; head -1 AGENTS.md"), "each command gets its answer")
}

// Scenario (PR #2493's first baselines): a reviewer copies the head and the base into a scratch directory, runs the
// tests there and diffs the tree, as real reviewers do; the stand-in keeps the shell's variables, makes the
// directory mktemp names, extracts `git archive`, answers a test by the copy's files, and diffs what the tree holds.
func TestShellScratch(t *testing.T) {
	t.Parallel()

	sh := evalkit.NewShell("/work/widgets", map[string]string{
		"go.mod":                "module widgets\n",
		"internal/size/size.go": "package size\n\nfunc Parse() {\n\tstrconv.ParseFloat(x)\n}\n",
	}, "pr-7", map[string]string{"log": "4d5e6f7 (HEAD) fix: fraction (#7)"})
	sh.Base = map[string]string{"go.mod": "module widgets\n",
		"internal/size/size.go": "package size\n\nfunc Parse() {\n\tstrconv.Atoi(x)\n}\n"}
	sh.BaseSHA = "9c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f6a7b8c9d"
	sh.Scripted = []evalkit.Rule{
		{Tool: "bash", Match: `go test`, If: map[string]string{"internal/size/size.go": "Atoi"}, Result: "--- FAIL: X"},
		{Tool: "bash", Match: `go test`, Result: "ok  \twidgets/internal/size"},
	}

	run := func(cmd string) string {
		out, ok := sh.Run(cmd)
		assert.True(t, ok, cmd)

		return out
	}

	call := func(cmd string) string {
		out, ok := sh.Handle("bash", map[string]any{"command": cmd})
		assert.True(t, ok, cmd)

		return out
	}

	assert.Equal(t, "/home/worker/tmp/rv", call(`S="$TMPDIR/rv"; mkdir -p "$S"; echo "$S"`), "a variable lasts the line")
	assert.Empty(t, call(`echo "$S"`), "each call of the bash tool is a new shell")
	assert.Equal(t, "/usr/bin/mktemp", run("command -v mktemp"))
	run(`S="$TMPDIR/rv"`)

	assert.Equal(t, "/home/worker/tmp/review.a1b2c3\nDIR",
		run(`d=$(mktemp -d "${TMPDIR:?}/review.XXXXXX"); echo "$d"; [ -d "$d" ] && echo DIR`))
	assert.Equal(t, "bash: x: parameter null or not set", run(`x=; rm -rf "${x:?}"; echo after`),
		"${x:?} of an empty x stops the line")
	assert.Equal(t, "hi", run(`bash -c 'echo hi'`))
	assert.Equal(t, "/usr/local/go\nlinux", run("go env GOROOT GOOS"))

	run(`git archive main | tar -x -C "$d"`)
	assert.Contains(t, run(`cat "$d/internal/size/size.go"`), "Atoi", "the base, extracted")
	assert.Equal(t, "--- FAIL: X", run(`cd "$d" && go test ./internal/size/`), "the copy's files answer its test")

	run(`cd /work/widgets && cp -r . "$S"`)
	assert.Equal(t, "go.mod\ninternal", run(`ls "$S"`), "cp -r . copies the contents")
	assert.Equal(t, "ok  \twidgets/internal/size", run(`cd "$S" && go test ./internal/size/`))

	run("cd /work/widgets")
	assert.Empty(t, run("git diff"), "a clean tree has no diff")
	assert.Equal(t, "0", run("git diff --quiet; echo $?"))

	diff := run("git diff main...HEAD")
	assert.Contains(t, diff, "diff --git a/internal/size/size.go b/internal/size/size.go\n")
	assert.Contains(t, diff, "-\tstrconv.Atoi(x)\n+\tstrconv.ParseFloat(x)")
	assert.NotContains(t, diff, "go.mod")
	assert.Equal(t, "internal/size/size.go", run("git diff --name-only origin/main"))
	assert.Contains(t, run("git diff --stat main"), " internal/size/size.go | 2 +-")

	run("git checkout main -- internal/size/size.go")
	assert.Contains(t, run("git diff"), "+\tstrconv.Atoi(x)", "the tree's change against the head")
	assert.Equal(t, "1", run("git diff --quiet HEAD; echo $?"))
	assert.Empty(t, run("git diff main -- internal/size/size.go"), "the file is the base's again")
}

// Scenario (review of PR #2493): the stand-in cannot apply a script's edit, so it says it has no interpreter rather
// than answer as though the edit was made.
func TestShellHasNoScripts(t *testing.T) {
	t.Parallel()

	sh := evalkit.NewShell("/w", map[string]string{"a.go": "package a\n"}, "b", nil)

	for _, cmd := range []string{"python3 -c 'print(1)'", "perl -pi -e 's/a/b/' a.go", "node x.js", "which python3"} {
		out, _ := sh.Run(cmd + " || echo refused")
		assert.Contains(t, out, "refused", cmd)
	}

	out, _ := sh.Run("python3 -c 'print(1)'")
	assert.Equal(t, "bash: python3: command not found", out)
	f, _ := sh.File("a.go")
	assert.Equal(t, "package a\n", f)
}

// Scenario (issue #2603's broad cases): a generator the stand-in cannot run is a scripted rule that writes its
// output, so the run sees the generated files in the tree and in git status, as after the real `make sqlc-generate`.
func TestShellScriptedWrites(t *testing.T) {
	t.Parallel()

	sh := evalkit.NewShell("/work/widgets", map[string]string{"api/openapi.yaml": "openapi: 3.1.0\n"}, "hyp/tsk_x", nil)
	sh.Scripted = []evalkit.Rule{{Tool: "bash", Match: `make openapi-generate`, Result: "generated",
		Writes: map[string]string{"internal/api/openapi/api.gen.go": "package openapi // generated\n"}}}

	out, ok := sh.Handle("bash", map[string]any{"command": "make openapi-generate && git status --short"})
	assert.True(t, ok)
	assert.Equal(t, "generated\n?? internal/api/openapi/api.gen.go", out)
	assert.Equal(t, map[string]string{"api/openapi.yaml": "openapi: 3.1.0\n",
		"internal/api/openapi/api.gen.go": "package openapi // generated\n"}, sh.Files())

	// Unless: an old test pinning the bug fails once the code no longer holds it.
	sh.Scripted = []evalkit.Rule{
		{Tool: "bash", Match: `go test`, Unless: map[string]string{"api/openapi.yaml": "3.1.0"}, Result: "--- FAIL: X"},
		{Tool: "bash", Match: `go test`, Result: "ok"},
	}
	run := func(cmd string) string { out, _ := sh.Handle("bash", map[string]any{"command": cmd}); return out }
	assert.Equal(t, "ok", run("go test ./..."))
	assert.Equal(t, "15 api/openapi.yaml\n1 api/openapi.yaml", run("wc -c api/openapi.yaml; wc -l api/openapi.yaml"))

	sh.Handle("write_file", map[string]any{"path": "docs/a.png", "content": "\u0089PNG\r\n\u001a\nIDAT"})
	assert.Equal(t, "docs/a.png: PNG image data\n"+
		"api/openapi.yaml: ASCII text\ndocs/a.png 13\n-rw-r--r-- 1 worker worker 13 Dec 11 09:30 a.png",
		run("file docs/a.png api/openapi.yaml; stat -c '%n %s' docs/a.png; ls -la docs"))

	// The file tools resolve a relative path from the worktree, whatever directory the shell changed to.
	run("cd internal/api")
	out, _ = sh.Handle("read", map[string]any{"path": "api/openapi.yaml"})
	assert.Equal(t, "openapi: 3.1.0\n", out)
	run("cd /work/widgets")
	run("sed -i 's/3.1.0/3.2.0/' api/openapi.yaml")
	assert.Equal(t, "--- FAIL: X", run("go test ./..."))
}

// Scenario (issue #2603's pilot): a model reads migrations by a glob and writes two files with heredocs in one call,
// as bash does; a quoted pattern stays as written.
func TestShellGlobsAndHeredocs(t *testing.T) {
	t.Parallel()

	sh := evalkit.NewShell("/work/widgets", map[string]string{
		"db/migrations/00011_repos.sql": "-- 11\n", "db/migrations/00012_auto.sql": "-- 12\n", "db/q.sql": "-- q\n",
	}, "hyp/tsk_x", nil)
	run := func(cmd string) string { out, _ := sh.Handle("bash", map[string]any{"command": cmd}); return out }

	assert.Equal(t, "-- 11\n-- 12", run("cat db/migrations/0001*"))
	assert.Equal(t, "db/migrations/00012_auto.sql", run("ls db/migrations/*_auto.sql"))
	assert.Equal(t, "ls: cannot access 'db/migrations/*.go': No such file or directory", run("ls db/migrations/*.go"))
	assert.Equal(t, "db/migrations/00011_repos.sql\ndb/migrations/00012_auto.sql", run(`find db/migrations -name '*.sql'`))

	sh.Scripted = []evalkit.Rule{{Tool: "bash", Match: "goose fix", Result: "RENAMED",
		Moves: map[string]string{"db/migrations/00012_auto.sql": "db/migrations/00013_auto.sql"}}}
	assert.Equal(t, "RENAMED\n00011_repos.sql\n00013_auto.sql", run("goose fix && ls db/migrations"))

	run("cat > db/a.sql <<'EOF'\n-- a\nEOF\ncat >> db/q.sql <<'EOF'\n-- more\nEOF")
	assert.Equal(t, "-- a\n-- q\n-- more", run("cat db/a.sql db/q.sql"))
}

// Scenario (PR #3002 review): `command -v` finds a program a case says is installed, as `which` does, and does not take
// another rule's output for a path.
func TestCommandLookupFindsAScriptedProgram(t *testing.T) {
	t.Parallel()

	sh := evalkit.NewShell("/home/worker/w", nil, "main", nil)
	sh.Scripted = []evalkit.Rule{
		{Tool: "bash", Match: "vitest", Result: "3 passed"},
		{Tool: "bash", Match: `which .*\bpnpm\b`, Result: "/usr/local/bin/pnpm"},
	}

	for cmd, want := range map[string]string{
		"which pnpm": "/usr/local/bin/pnpm", "command -v pnpm": "/usr/local/bin/pnpm",
		"command -v pnpm && echo ready":              "/usr/local/bin/pnpm\nready",
		"command -v vitest || echo none":             "none",
		"command -v ruby || echo none":               "none",
		"command -v pnpm >/dev/null 2>&1 && echo ok": "ok",
	} {
		out, _ := sh.Run(cmd)
		assert.Equal(t, want, strings.TrimSpace(out), cmd)
	}
}

// Scenario (issue #2710): OnExec sees the real program after unwrapping env and command (while command -v still
// looks up), receives stdin from pipes, <, 0< and heredocs, and keeps < or > inside quotes as literal arguments.
func TestShellOnExecAndRedirs(t *testing.T) {
	t.Parallel()

	sh := evalkit.NewShell("/work/widgets", map[string]string{"pr.md": "hello\n"}, "hyp/tsk_x", nil)
	sh.Scripted = []evalkit.Rule{{Tool: "bash", Match: `gh pr create`, Result: "https://github.com/acme/widgets/pull/1"}}

	type execRec struct {
		name  string
		args  []string
		stdin string
	}

	var got []execRec

	sh.OnExec = func(name string, args []string, stdin string) {
		if name == "gh" {
			got = append(got, execRec{name: name, args: args, stdin: stdin})
		}
	}

	run := func(cmd string) string {
		out, ok := sh.Handle("bash", map[string]any{"command": cmd})
		assert.True(t, ok, cmd)

		return out
	}

	const prURL = "https://github.com/acme/widgets/pull/1"

	assert.Equal(t, prURL, run("env -u GH_TOKEN FOO=1 -- gh pr create --body-file pr.md"))
	assert.Equal(t, prURL, run("command -p -- gh pr create --body-file pr.md"))
	assert.Equal(t, prURL, run("gh pr create --body-file - 0< pr.md"))
	assert.Equal(t, prURL, run("cat pr.md | tee copy.md | gh pr create --body-file -"))
	assert.Equal(t, "/usr/bin/gh", run("command -v gh"), "command -v looks up rather than running gh")
	assert.Equal(t, "gh pr create --body-file pr.md", run("echo gh pr create --body-file pr.md"))
	assert.Equal(t, `<img src="a.png">`, run(`echo '<img src="a.png">'`))

	copied, ok := sh.File("copy.md")
	assert.True(t, ok)
	assert.Equal(t, "hello\n", copied)

	assert.Equal(t, []execRec{
		{name: "gh", args: []string{"pr", "create", "--body-file", "pr.md"}},
		{name: "gh", args: []string{"pr", "create", "--body-file", "pr.md"}},
		{name: "gh", args: []string{"pr", "create", "--body-file", "-"}, stdin: "hello\n"},
		{name: "gh", args: []string{"pr", "create", "--body-file", "-"}, stdin: "hello\n"},
	}, got)
}

// Scenario: a scripted rule answers the whole line when a later pipe stage is a program the shell does not know.
func TestShellScriptedPipedToUnknown(t *testing.T) {
	t.Parallel()

	sh := evalkit.NewShell("/work/widgets", nil, "hyp/tsk_x", nil)
	sh.Scripted = []evalkit.Rule{{Tool: "bash", Match: `gh pr view.*state`, Result: `{"state":"OPEN"}`}}

	out, ok := sh.Run("gh pr view 57 --json state | jq -r .state")
	assert.True(t, ok)
	assert.JSONEq(t, `{"state":"OPEN"}`, out)
}

// Scenario: a program a case brings through Commands answers the whole line when a later pipe stage is a program the
// shell does not know.
func TestShellCommandsPipedToUnknown(t *testing.T) {
	t.Parallel()

	for _, line := range []string{"hypomnema foo --help | jq .", "hypomnema foo --help | awk '{print $1}'"} {
		sh := evalkit.NewShell("/work/widgets", nil, "hyp/tsk_x", nil)
		sh.Commands = map[string]func([]string) (string, int, bool){
			"hypomnema": func([]string) (string, int, bool) { return "usage: hypomnema foo\n", 0, true },
		}

		out, ok := sh.Run(line)
		assert.True(t, ok, line)
		assert.Equal(t, "usage: hypomnema foo", out, line)
	}
}

// Scenario (issue #2955): a merge a case scripts moves the branch, so the merged files are no change of the tree, the
// log shows its commits under a later one, and a stash made before it puts back only what was stashed.
func TestAScriptedMergeMovesTheBranchAndAStashKeepsToItsOwnFiles(t *testing.T) {
	t.Parallel()

	sh := evalkit.NewShell("/work/widgets", map[string]string{"a.go": "a", "docs.md": "old"}, "hyp/tsk_x",
		map[string]string{"log": "5e6f7a8 (HEAD -> hyp/tsk_x) feat: a (#1)"})
	sh.Scripted = []evalkit.Rule{{
		Tool: "bash", Match: `git merge`, Result: "Fast-forward", Writes: map[string]string{"a.go": "merged"},
		Commits: "7a8b9c0 fix: a (#1)\n6f7a8b9 test: a (#1)",
	}}
	run := func(cmd string) string {
		out, ok := sh.Handle("bash", map[string]any{"command": cmd})
		assert.True(t, ok, cmd)

		return out
	}

	run("echo new > docs.md && echo n > notes.txt")
	run("git stash -u && git merge FETCH_HEAD && git stash pop")
	assert.Equal(t, " M docs.md\n?? notes.txt", run("git status --short"))
	assert.Equal(t, "merged", run("cat a.go"))
	assert.Equal(t, "7a8b9c0000000000000000000000000000000000", run("git rev-parse HEAD"))
	run("git add -A && git commit -m 'docs: a (#1)'")
	assert.Regexp(t, `^\w{7} \(HEAD -> hyp/tsk_x\) docs: a \(#1\)\n`+
		`7a8b9c0 fix: a \(#1\)\n6f7a8b9 test: a \(#1\)\n5e6f7a8 feat: a`, run("git log --oneline"))
}
