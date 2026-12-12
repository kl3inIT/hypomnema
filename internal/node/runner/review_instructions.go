package runner

import (
	"cmp"
	"context"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/node/worktree"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// reviewInstructions reads the reviewed tree by object ID. The review worktree can start at the Run's base, and
// ACP's cwd-based discovery cannot see rules in sibling directories of changed files.
func reviewInstructions(ctx context.Context, o nodeproto.Offer, src worktree.Source) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()

	git := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", args...) // #nosec G204 -- Fixed Git commands with validated refs.
		cmd.Dir = o.Worktree
		cmd.Env = append(os.Environ(), src.Env...)
		cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0", "GIT_LITERAL_PATHSPECS=1")
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("git %s for review instructions: %w", args[0], err)
		}

		return string(out), nil
	}

	tree := "HEAD"
	var changed []string
	req, head, ok := reviewedCommit(o)
	if ok {
		if _, err := git("cat-file", "-e", head+"^{commit}"); err != nil {
			ref := fmt.Sprintf("refs/pull/%d/head", req.Number)
			if githost.Kind(o.RepoKind) == githost.GitLab {
				ref = fmt.Sprintf("refs/merge-requests/%d/head", req.Number)
			}

			// Fetch only objects. The checkout, its refs and other Dispatches' FETCH_HEAD stay unchanged.
			_, err := git("fetch", "--no-auto-gc", "--no-tags", "--no-write-fetch-head", "--refmap=", "origin", ref)
			if err != nil {
				return "", err
			}
		}

		base := "refs/remotes/origin/" + prBase(o)
		names, err := git("diff", "--name-only", "-z", "--no-renames", base+"..."+head, "--")
		if err != nil {
			return "", err
		}

		changed = strings.Split(strings.TrimSuffix(names, "\x00"), "\x00")
		tree = head
		// A fork supplies the diff; the target repository supplies its rules.
		if o.ForkReview {
			tree = base
		}
	}

	read := func(name string) (string, error) {
		for range 5 {
			entry, err := git("ls-tree", "-z", "--full-tree", tree, "--", name)
			if err != nil {
				return "", err
			}

			meta, _, _ := strings.Cut(entry, "\t")
			mode := strings.Fields(meta)
			if len(mode) != 3 || mode[1] != "blob" {
				return "", nil
			}

			body, err := git("cat-file", "blob", mode[2])
			if err != nil || mode[0] != "120000" {
				return body, err
			}

			name = localInstructionPath(name, body)
			if name == "" {
				return "", nil
			}
		}

		return "", nil
	}

	return FormatRepositoryInstructions(changed, read)
}

// reviewedCommit uses the coordinator's review header and recognizes only requests in the offered repository.
func reviewedCommit(o nodeproto.Offer) (githost.Request, string, bool) {
	lines := strings.SplitN(strings.TrimSpace(o.Spec), "\n", 3)
	if len(lines) < 2 {
		return githost.Request{}, "", false
	}

	ref, ok := strings.CutPrefix(strings.TrimSpace(lines[0]), "Review pull request:")
	if !ok {
		ref, ok = strings.CutPrefix(strings.TrimSpace(lines[0]), "Review merge request:")
	}

	head, headField := strings.CutPrefix(strings.TrimSpace(lines[1]), "Head:")
	head = strings.Trim(strings.TrimSpace(head), "`")
	if !ok || !headField || len(head) < 7 || len(head) > 40 {
		return githost.Request{}, "", false
	}

	// hex.DecodeString requires whole bytes; abbreviated Git IDs can have an odd number of digits.
	if _, err := hex.DecodeString("0"[:len(head)%2] + head); err != nil {
		return githost.Request{}, "", false
	}

	host := cmp.Or(o.RepoHost, githost.GitHubHost)
	kind := githost.Kind(cmp.Or(o.RepoKind, string(githost.GitHub)))
	req, ok := githost.ParseRequest(ref, func(h string) (githost.Kind, bool) { return kind, h == host })

	return req, head, ok && req.Repo.Host == host && strings.EqualFold(req.Repo.Path, o.Repo)
}

func localInstructionPath(from, relative string) string {
	if path.IsAbs(relative) || strings.Contains(relative, "\\") {
		return ""
	}

	name := path.Join(path.Dir(from), relative)
	if name == "." || !fs.ValidPath(name) {
		return ""
	}

	return name
}

// FormatRepositoryInstructions includes root and ancestor rules for the paths in the reviewed diff.
func FormatRepositoryInstructions(changed []string, read func(string) (string, error)) (string, error) {
	dirs := map[string]bool{".": true}

	for _, name := range changed {
		for dir := path.Dir(name); !dirs[dir]; dir = path.Dir(dir) {
			dirs[dir] = true
		}
	}

	ordered := make([]string, 0, len(dirs))
	for dir := range dirs {
		ordered = append(ordered, dir)
	}
	slices.Sort(ordered)

	var b strings.Builder
	for _, dir := range ordered {
		name := path.Join(dir, "AGENTS.md")
		body, err := read(name)
		if err != nil {
			return "", err
		}
		writeInstruction(&b, name, body)

		if dir == "." {
			if err := writeClaudeInstruction(&b, body, read); err != nil {
				return "", err
			}
		}
	}

	return b.String(), nil
}

func writeClaudeInstruction(b *strings.Builder, agents string, read func(string) (string, error)) error {
	const name = "CLAUDE.md"
	body, err := read(name)
	if err != nil {
		return err
	}

	trimmed := strings.TrimSpace(body)
	if strings.TrimSpace(agents) == trimmed {
		return nil
	}

	// Claude Code's one-line @import. t3code's GitManager.ts:1219-1229 (70a0e60) skips duplicate content.
	if ref, ok := strings.CutPrefix(trimmed, "@"); ok && !strings.ContainsAny(ref, "\r\n\t ") {
		target := localInstructionPath(name, ref)
		if target != "" && target != name {
			imported, err := read(target)
			if err != nil {
				return err
			}
			if strings.TrimSpace(imported) != strings.TrimSpace(agents) {
				writeInstruction(b, target, imported)
			}
		}

		return nil
	}

	writeInstruction(b, name, body)

	return nil
}

func writeInstruction(b *strings.Builder, name, body string) {
	if strings.TrimSpace(body) == "" {
		return
	}
	fence := "```"
	for strings.Contains(body, fence) {
		fence += "`"
	}
	fmt.Fprintf(b, "### %s\n%s\n%s\n%s\n\n", name, fence, strings.TrimRight(body, "\r\n"), fence)
}
