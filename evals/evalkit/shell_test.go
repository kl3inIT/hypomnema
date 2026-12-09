package evalkit_test

import (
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
