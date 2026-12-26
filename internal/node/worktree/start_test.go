package worktree

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// startRig is a Git host, someone who pushes to it, and one node with its mirror.
type startRig struct {
	t      *testing.T
	root   string
	host   string
	person string
	src    Source
	maker  Maker
	main   string
}

func newStartRig(t *testing.T) *startRig {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}

	root := realTempDir(t)
	origin(t, root)
	g := &startRig{t: t, root: root, host: filepath.Join(root, "host.git"), person: filepath.Join(root, "person")}
	run(t, root, "clone", "-q", "--bare", filepath.Join(root, "kl3inIT", "second-bite"), g.host)
	run(t, root, "clone", "-q", g.host, g.person)
	g.src = Source{URL: g.host, Repo: githost.Repo{Host: githost.GitHubHost, Path: "kl3inIT/second-bite"}}
	g.maker = Maker{Root: filepath.Join(root, "node")}
	g.main = run(t, g.host, "rev-parse", "main")

	return g
}

// push moves branch on the host to one new commit on from, forced as a person may.
func (g *startRig) push(branch, from, message string) string {
	g.t.Helper()
	run(g.t, g.person, "checkout", "-q", "--detach", from)
	run(g.t, g.person, "commit", "-q", "--allow-empty", "-m", message)
	run(g.t, g.person, "push", "-q", "--force", "origin", "HEAD:refs/heads/"+branch)

	return run(g.t, g.person, "rev-parse", "HEAD")
}

func (g *startRig) mirror() string { return g.maker.mirrorPath(g.src.Repo) }

// clone gives the node its mirror as the host is now, through another Task.
func (g *startRig) clone() {
	g.t.Helper()
	_, err := g.maker.EnsureWriter(g.t.Context(), g.src, "main", "hyp/seed", "seed", filepath.Join(g.root, "wt", "seed"))
	require.NoError(g.t, err)
}

// local puts commits on the mirror's hyp/tsk_1 that the host never had.
func (g *startRig) local(from string, commits int) string {
	g.t.Helper()
	for i := range commits {
		from = run(g.t, g.mirror(), "commit-tree", from+"^{tree}", "-p", from, "-m", fmt.Sprintf("local %d", i))
	}
	run(g.t, g.mirror(), "update-ref", "refs/heads/hyp/tsk_1", from)

	return from
}

func (g *startRig) kept(task string) string {
	g.t.Helper()

	return run(g.t, g.mirror(), "for-each-ref", "--format=%(refname) %(objectname)", "refs/hypomnema/kept/"+task+"/")
}

func fromHost(head, push string) string {
	return "started from commit " + head + ", then the head of `" + push + "` on the host."
}

func keptLine(sha, commits, are, them string) string {
	ref := "refs/hypomnema/kept/tsk_1/" + sha

	return " This node's copy of the repository had a local `hyp/tsk_1` at `" + sha + "`, with " + commits +
		" this worktree lacks, copied from the host earlier or made on this node. " + are + " kept at `" + ref +
		"`: read " + them + " (`git log HEAD.." + ref + "`) and merge only what the task still needs."
}

// Scenario (issue #2955): a Task gets a new worktree on a node whose mirror may hold an old local branch of it. The
// worktree starts from the Task's branch as the host has it, or from the start branch when the host has none; commits
// only the local branch has are kept under a ref and named to the worker; and the first publish is accepted.
func TestANewWorktreeStartsFromTheHostsBranch(t *testing.T) {
	t.Parallel()

	const own = "hyp/tsk_1"
	type want struct{ head, kept, text string }

	for _, tc := range []struct {
		name        string
		start, push string
		setup       func(g *startRig) want
	}{
		{name: "host ahead, no local branch", start: "main", push: own, setup: func(g *startRig) want {
			g.clone()
			head := g.push(own, "main", "pushed")

			return want{head: head, text: fromHost(head, own)}
		}},
		{name: "mirror cloned at the host's head", start: "main", push: own, setup: func(g *startRig) want {
			head := g.push(own, "main", "pushed")
			g.clone()

			return want{head: head, text: fromHost(head, own)}
		}},
		{name: "mirror cloned before the host moved on", start: "main", push: own, setup: func(g *startRig) want {
			old := g.push(own, "main", "pushed")
			g.clone()
			head := g.push(own, old, "pushed later")

			return want{head: head, text: fromHost(head, own)}
		}},
		{name: "host forced away from the local copy", start: "main", push: own, setup: func(g *startRig) want {
			old := g.push(own, g.push(own, "main", "one"), "two")
			g.clone()
			head := g.push(own, "main", "rewritten")

			return want{head, old, fromHost(head, own) + keptLine(old, "2 commits", "They are", "them")}
		}},
		{name: "local commits on the host's head", start: "main", push: own, setup: func(g *startRig) want {
			head := g.push(own, "main", "pushed")
			g.clone()
			local := g.local(head, 1)

			return want{head, local, fromHost(head, own) + keptLine(local, "1 commit", "It is", "it")}
		}},
		{name: "nothing pushed, no local branch", start: "main", push: own, setup: func(g *startRig) want {
			g.clone()

			return want{head: g.main, text: "started from main."}
		}},
		{name: "nothing pushed, local branch behind", start: "main", push: own, setup: func(g *startRig) want {
			g.clone()
			g.local(g.main, 0)
			head := g.push("main", "main", "main moved")

			return want{head: head, text: "started from main."}
		}},
		{name: "nothing pushed, local branch ahead", start: "main", push: own, setup: func(g *startRig) want {
			g.clone()
			local := g.local(g.main, 2)

			return want{g.main, local,
				"started from main; the host has no `hyp/tsk_1`." + keptLine(local, "2 commits", "They are", "them")}
		}},
		{name: "stacked on another branch, already pushed", start: "hyp/tsk_0", push: own,
			setup: func(g *startRig) want {
				head := g.push(own, g.push("hyp/tsk_0", "main", "parent"), "pushed")

				return want{head: head, text: fromHost(head, own)}
			}},
		{name: "continued Task", start: "hyp/tsk_0", push: "hyp/tsk_0", setup: func(g *startRig) want {
			g.clone()
			local := g.local(g.main, 1)
			head := g.push("hyp/tsk_0", "main", "earlier Task")

			return want{head, local, fromHost(head, "hyp/tsk_0") + keptLine(local, "1 commit", "It is", "it")}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newStartRig(t)
			w := tc.setup(g)
			path := filepath.Join(g.root, "wt", "tsk_1")

			start, err := g.maker.EnsureWriter(t.Context(), g.src, tc.start, tc.push, "tsk_1", path)
			require.NoError(t, err)
			assert.Equal(t, w.head, run(t, path, "rev-parse", "HEAD"))
			assert.Equal(t, own, run(t, path, "symbolic-ref", "--short", "HEAD"))
			assert.Equal(t, w.text, start.String())
			if w.kept == "" {
				assert.Empty(t, g.kept("tsk_1"))
			} else {
				assert.Equal(t, "refs/hypomnema/kept/tsk_1/"+w.kept+" "+w.kept, g.kept("tsk_1"))
			}

			run(t, path, "commit", "-q", "--allow-empty", "-m", "the new worker's")
			sha, err := Publish(t.Context(), g.src, path, "tsk_1", tc.push)
			require.NoError(t, err, "the first publish is not refused")
			assert.Equal(t, run(t, path, "rev-parse", "HEAD"), sha)
		})
	}
}

// Scenario: the node stopped while it made the worktree, after the branch was set and its old head kept. The next
// start makes the worktree again from the host as it is now, and still names what was kept.
func TestARecoveredStartFollowsTheHostAndStillNamesWhatWasKept(t *testing.T) {
	t.Parallel()
	g := newStartRig(t)
	g.clone()
	local := g.local(g.main, 1)
	first := g.push("hyp/tsk_1", "main", "pushed")
	path := filepath.Join(g.root, "wt", "tsk_1")
	_, err := g.maker.EnsureWriter(t.Context(), g.src, "main", "hyp/tsk_1", "tsk_1", path)
	require.NoError(t, err)

	state, err := g.maker.lockPath("worktree", path)
	require.NoError(t, err)
	require.NoError(t, markPending(state+".pending"))
	head := g.push("hyp/tsk_1", first, "pushed later")

	start, err := g.maker.EnsureWriter(t.Context(), g.src, "main", "hyp/tsk_1", "tsk_1", path)
	require.NoError(t, err)
	assert.Equal(t, head, run(t, path, "rev-parse", "HEAD"))
	assert.Equal(t, fromHost(head, "hyp/tsk_1")+keptLine(local, "1 commit", "It is", "it"), start.String())
	assert.NoFileExists(t, state+".pending")
}

func TestAnExistingWorktreeIsLeftAsItIs(t *testing.T) {
	t.Parallel()
	g := newStartRig(t)
	path := filepath.Join(g.root, "wt", "tsk_1")
	_, err := g.maker.EnsureWriter(t.Context(), g.src, "main", "hyp/tsk_1", "tsk_1", path)
	require.NoError(t, err)
	run(t, path, "commit", "-q", "--allow-empty", "-m", "not pushed")
	head := run(t, path, "rev-parse", "HEAD")
	require.NoError(t, os.WriteFile(filepath.Join(path, "README.md"), []byte("half done\n"), 0o600))
	g.push("hyp/tsk_1", "main", "pushed elsewhere")

	start, err := g.maker.EnsureWriter(t.Context(), g.src, "main", "hyp/tsk_1", "tsk_1", path)
	require.NoError(t, err)
	assert.Equal(t, "already here, now at commit "+head+".", start.String())
	assert.Equal(t, head, run(t, path, "rev-parse", "HEAD"))
	assert.Equal(t, "M README.md", run(t, path, "status", "--porcelain"))
	assert.Empty(t, g.kept("tsk_1"))
}

const uncommitted = " This directory may hold changes that are not committed: check `git status` before you edit, " +
	"and discard none you did not make."

// lookAt is all a new session must not find changed in an existing worktree: its HEAD, index, tracked edits, and
// untracked files with their contents.
func lookAt(t *testing.T, path string) map[string]string {
	t.Helper()

	seen := map[string]string{
		"HEAD": run(t, path, "rev-parse", "HEAD"), "branch": run(t, path, "symbolic-ref", "HEAD"),
		"index": run(t, path, "ls-files", "--stage"), "status": run(t, path, "status", "--porcelain"),
	}
	index, err := os.ReadFile(run(t, path, "rev-parse", "--path-format=absolute", "--git-path", "index"))
	require.NoError(t, err)
	seen["index file"] = string(index)
	for _, name := range []string{"README.md", "staged.txt", "untracked.txt"} {
		data, err := os.ReadFile(filepath.Join(path, name)) //nolint:gosec // the test's own worktree
		require.NoError(t, err)
		seen[name] = string(data)
	}

	return seen
}

// Scenario (issue #2955, row 5): a Dispatch starts a new session in a worktree the node already has, with staged,
// unstaged and untracked work and a commit that was never pushed. The node fetches and says what the host has that the
// worktree lacks, or that it could not read it, and changes nothing there.
func TestANewSessionInAnExistingWorktreeIsToldWhatTheHostHas(t *testing.T) {
	t.Parallel()

	const own = "hyp/tsk_1"

	for _, tc := range []struct {
		name, push string
		host       func(g *startRig, path string)
		want       string
	}{
		{name: "host ahead by two", push: own, host: func(g *startRig, _ string) {
			g.push(own, g.push(own, "main", "one"), "two")
		}, want: " `hyp/tsk_1` on the host has 2 commits this worktree lacks: merge them with " +
			"`git fetch origin hyp/tsk_1 && git merge FETCH_HEAD`."},
		{name: "host ahead by one, on the branch of a continued Task", push: "hyp/tsk_0", host: func(g *startRig, _ string) {
			g.push("hyp/tsk_0", "main", "one")
		}, want: " `hyp/tsk_0` on the host has 1 commit this worktree lacks: merge it with " +
			"`git fetch origin hyp/tsk_0 && git merge FETCH_HEAD`."},
		{name: "host has what the worktree has", push: own, host: func(g *startRig, path string) {
			run(g.t, path, "push", "-q", "origin", "HEAD:refs/heads/"+own)
		}},
		{name: "never pushed", push: own, host: func(*startRig, string) {}, want: " The host has no `hyp/tsk_1`."},
		{name: "branch deleted on the host", push: own, host: func(g *startRig, path string) {
			run(g.t, path, "push", "-q", "origin", "HEAD:refs/heads/"+own)
			g.clone()
			run(g.t, g.host, "update-ref", "-d", "refs/heads/"+own)
		}, want: " The host has no `hyp/tsk_1`."},
		{name: "host unreachable", push: own, host: func(g *startRig, _ string) {
			g.push(own, "main", "seen by an earlier fetch")
			g.clone()
			require.NoError(g.t, os.Rename(g.host, g.host+".gone"))
		}, want: " The node could not read `hyp/tsk_1` from the host, which may have commits this worktree lacks."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newStartRig(t)
			path := filepath.Join(g.root, "wt", "tsk_1")
			_, err := g.maker.EnsureWriter(t.Context(), g.src, "main", own, "tsk_1", path)
			require.NoError(t, err)
			run(t, path, "commit", "-q", "--allow-empty", "-m", "not pushed")
			for name, data := range map[string]string{"README.md": "half\n", "staged.txt": "a\n", "untracked.txt": "b\n"} {
				require.NoError(t, os.WriteFile(filepath.Join(path, name), []byte(data), 0o600))
			}
			run(t, path, "add", "staged.txt")
			tc.host(g, path)
			before := lookAt(t, path)

			start, err := g.maker.EnsureWriter(t.Context(), g.src, "main", tc.push, "tsk_1", path)
			require.NoError(t, err)
			start, err = g.maker.CompareWithHost(t.Context(), g.src, tc.push, path, start)
			require.NoError(t, err)
			assert.Equal(t, "already here, now at commit "+before["HEAD"]+"."+uncommitted+tc.want, start.String())
			assert.Equal(t, before, lookAt(t, path))
			assert.Empty(t, g.kept("tsk_1"))
		})
	}
}

// Scenario: a new session's worktree whose HEAD cannot be read. The launch goes on and nothing is claimed of the host.
func TestAnExistingWorktreeWithoutAReadableHeadStillStarts(t *testing.T) {
	t.Parallel()
	g := newStartRig(t)
	path := filepath.Join(g.root, "wt", "tsk_1")
	_, err := g.maker.EnsureWriter(t.Context(), g.src, "main", "hyp/tsk_1", "tsk_1", path)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(path, ".git"), []byte("gitdir: /nowhere\n"), 0o600))

	start, err := g.maker.EnsureWriter(t.Context(), g.src, "main", "hyp/tsk_1", "tsk_1", path)
	require.NoError(t, err)
	start, err = g.maker.CompareWithHost(t.Context(), g.src, "hyp/tsk_1", path, start)
	require.NoError(t, err)
	assert.Equal(t, "already here."+uncommitted+
		" The node could not read `hyp/tsk_1` from the host, which may have commits this worktree lacks.", start.String())
}

// Scenario: another registered worktree holds the Task's branch, so Git refuses to set it and the launch fails.
func TestABranchAnotherWorktreeHoldsIsNotMoved(t *testing.T) {
	t.Parallel()
	g := newStartRig(t)
	holder := filepath.Join(g.root, "wt", "old", "tsk_1")
	_, err := g.maker.EnsureWriter(t.Context(), g.src, "main", "hyp/tsk_1", "tsk_1", holder)
	require.NoError(t, err)
	run(t, holder, "commit", "-q", "--allow-empty", "-m", "not pushed")
	head := run(t, holder, "rev-parse", "HEAD")
	g.push("hyp/tsk_1", "main", "pushed")

	path := filepath.Join(g.root, "wt", "new", "tsk_1")
	_, err = g.maker.EnsureWriter(t.Context(), g.src, "main", "hyp/tsk_1", "tsk_1", path)
	require.ErrorContains(t, err, "hyp/tsk_1' ")
	require.ErrorContains(t, err, "at '"+filepath.ToSlash(holder)+"'")
	assert.NoFileExists(t, filepath.Join(path, ".git"))
	assert.Equal(t, head, run(t, holder, "rev-parse", "HEAD"))
}

func TestAStartBranchGoneFromTheHostFailsAndLeavesTheLocalBranch(t *testing.T) {
	t.Parallel()
	g := newStartRig(t)
	g.clone()
	local := g.local(g.main, 1)

	_, err := g.maker.EnsureWriter(t.Context(), g.src, "hyp/tsk_0", "hyp/tsk_0", "tsk_1", filepath.Join(g.root, "wt", "t"))
	require.ErrorContains(t, err, "the branch hyp/tsk_0 does not exist on the repository's host")
	assert.Equal(t, local, run(t, g.mirror(), "rev-parse", "refs/heads/hyp/tsk_1"))
}

func TestCleanDeletesTheTasksKeptRefs(t *testing.T) {
	t.Parallel()
	if !diskguard.ScopeAvailable() {
		t.Skip("git worktree cleanup needs filesystem confinement")
	}
	g := newStartRig(t)
	g.clone()
	g.local(g.main, 1)
	path := filepath.Join(g.maker.Root, "worktrees", "run_1", "tsk_1")
	_, err := g.maker.EnsureWriter(t.Context(), g.src, "main", "hyp/tsk_1", "tsk_1", path)
	require.NoError(t, err)
	require.NotEmpty(t, g.kept("tsk_1"))
	run(t, g.mirror(), "update-ref", "refs/hypomnema/kept/tsk_10/"+g.main, g.main)

	require.NoError(t, g.maker.Clean(t.Context(), path, true, func() bool { return true }))
	assert.Empty(t, g.kept("tsk_1"))
	assert.NotEmpty(t, g.kept("tsk_10"), "another Task's")
}

// Scenario (issue #2971): the worktree of one Task was switched by hand to another Task's branch. Cleanup of it
// deletes the refs of the Task whose path it removes, and none of the other's.
func TestCleanOfASwitchedWorktreeKeepsTheOtherTasksRefs(t *testing.T) {
	t.Parallel()
	if !diskguard.ScopeAvailable() {
		t.Skip("git worktree cleanup needs filesystem confinement")
	}
	g := newStartRig(t)
	g.clone()
	path := filepath.Join(g.maker.Root, "worktrees", "run_1", "tsk_1")
	_, err := g.maker.EnsureWriter(t.Context(), g.src, "main", "hyp/tsk_1", "tsk_1", path)
	require.NoError(t, err)
	for _, task := range []string{"tsk_1", "tsk_2"} {
		run(t, g.mirror(), "update-ref", TaskKeptPrefix(task)+g.main, g.main)
		run(t, g.mirror(), "update-ref", CheckpointRef(task, "dsp_1", "pre"), g.main)
	}
	run(t, path, "switch", "-q", "-c", "hyp/tsk_2")

	require.NoError(t, g.maker.Clean(t.Context(), path, true, func() bool { return true }))
	assert.NoDirExists(t, path)
	assert.Equal(t, []string{
		CheckpointRef("tsk_2", "dsp_1", "pre"),
		TaskKeptPrefix("tsk_2") + g.main,
	}, strings.Fields(run(t, g.mirror(), "for-each-ref", "--format=%(refname)", "refs/hypomnema/")))
}

// Scenario (issue #2955, acceptance 1 and 2): node A pushes and goes silent; node B, which has a mirror, goes on from
// A's commit, on a GitHub host and on a GitLab one, where A's first push is a plain `git push`. A pushes once more after B started: B's publish is refused with the
// merge instruction, goes through after the merge, and A's next publish is refused.
func TestTwoNodesGoOnWithOneBranch(t *testing.T) {
	t.Parallel()

	for _, repo := range []githost.Repo{
		{Host: githost.GitHubHost, Path: "kl3inIT/second-bite"}, {Host: "gitlab.company.example", Path: "team/app"},
	} {
		t.Run(repo.Host, func(t *testing.T) {
			t.Parallel()
			g := newStartRig(t)
			g.src.Repo = repo
			g.clone()

			nodeA := Maker{Root: filepath.Join(g.root, "nodeA")}
			a, b := filepath.Join(g.root, "a"), filepath.Join(g.root, "b")
			work := func(path, message string) string {
				run(t, path, "commit", "-q", "--allow-empty", "-m", message)

				return run(t, path, "rev-parse", "HEAD")
			}
			publish := func(path string) error {
				_, err := Publish(t.Context(), g.src, path, "tsk_1", "")

				return err
			}

			_, err := nodeA.EnsureWriter(t.Context(), g.src, "main", "hyp/tsk_1", "tsk_1", a)
			require.NoError(t, err)
			x := work(a, "X")
			if repo.Host == githost.GitHubHost {
				require.NoError(t, publish(a))
			} else {
				run(t, a, "push", "-q", "origin", "HEAD:refs/heads/hyp/tsk_1")
			}

			start, err := g.maker.EnsureWriter(t.Context(), g.src, "main", "hyp/tsk_1", "tsk_1", b)
			require.NoError(t, err)
			assert.Equal(t, x, run(t, b, "rev-parse", "HEAD"))
			assert.Equal(t, fromHost(x, "hyp/tsk_1"), start.String())
			work(b, "Y")
			require.NoError(t, publish(b))

			run(t, a, "fetch", "-q", "origin", "hyp/tsk_1")
			run(t, a, "merge", "-q", "FETCH_HEAD")
			z := work(a, "Z")
			require.NoError(t, publish(a))

			mine := work(b, "after Z")
			require.ErrorContains(t, publish(b), "`git fetch origin refs/heads/hyp/tsk_1 && git merge FETCH_HEAD`")
			run(t, b, "fetch", "-q", "origin", "refs/heads/hyp/tsk_1")
			run(t, b, "merge", "-q", "--no-edit", "FETCH_HEAD")
			require.NoError(t, publish(b))
			run(t, g.host, "merge-base", "--is-ancestor", z, "hyp/tsk_1")
			run(t, g.host, "merge-base", "--is-ancestor", mine, "hyp/tsk_1")

			work(a, "too late")
			require.ErrorContains(t, publish(a), "the push is never forced")
		})
	}
}
