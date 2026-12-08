package worktree

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// Publish pushes the exact commit of the Task's branch to target, the Task's own branch or the one of the Task it
// continues (issue #690), using the repository configured by the node. It returns no SHA for an up-to-date ref:
// observing an existing head is not proof of pushing it. The push is never forced, as t3code's
// (GitVcsDriverCore.ts:3545) and Orca's without the user's explicit ask (remote.ts:23-48): when target moved on the
// host, the error says to merge it first.
func Publish(ctx context.Context, src Source, path, taskID, target string) (string, error) {
	if target == "" {
		target = Branch(taskID)
	}
	head, _, err := publishGit(ctx, path, nil, "rev-parse", "--verify", "refs/heads/"+Branch(taskID)+"^{commit}")
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(head)
	if _, err := hex.DecodeString(sha); len(sha) != 40 || err != nil {
		return "", fmt.Errorf("expected the branch's GitHub commit SHA")
	}
	objects, _, err := publishGit(ctx, path, nil, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return "", err
	}
	scratch, err := os.MkdirTemp("", "hyp-publish-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	if _, _, err := publishGit(ctx, scratch, nil, "init", "--bare", "--template=", "--object-format=sha1"); err != nil {
		return "", err
	}
	env := append(append([]string{}, src.Env...),
		"GIT_ALTERNATE_OBJECT_DIRECTORIES="+strings.TrimSpace(objects), "LC_ALL=C")
	branch := "refs/heads/" + target
	output, stderr, err := publishGit(ctx, scratch, env, "-c", "http.followRedirects=false",
		"push", "--porcelain", "--no-verify", "--no-follow-tags",
		"--recurse-submodules=no", "--", src.URL, sha+":"+branch)
	if err != nil {
		if nonFastForward(output, sha+":"+branch) {
			return "", fmt.Errorf("the host refused the push because %s has commits your branch does not have "+
				"(it moved meanwhile): run `git fetch origin %s && git merge FETCH_HEAD`, resolve and commit any "+
				"conflicts, then publish again; the push is never forced", target, branch)
		}
		if reason, ok := workflowPermissionRefused(output, stderr); ok {
			// GitHub requires the explicit `workflows` App permission (or `workflow` PAT/OAuth scope) to push
			// commits touching .github/workflows/, including merges of an upstream base that changed a workflow
			// (issue #2376). Report the refusal plainly instead of escalating credentials.
			return "", fmt.Errorf("the host refused the push because it creates or updates a file under "+
				".github/workflows/ without workflow permission (this also happens when merging a base branch that "+
				"changed a workflow): %s", reason)
		}
		if detail := pushErrorDetail(output, stderr); detail != "" {
			return "", fmt.Errorf("the host refused the push: %s (%w)", detail, err)
		}
		return "", err
	}
	for line := range strings.SplitSeq(output, "\n") {
		flag, rest, _ := strings.Cut(line, "\t")
		refspec, _, _ := strings.Cut(rest, "\t")
		if refspec != sha+":"+branch {
			continue
		}
		switch flag {
		case "*", " ":
			return sha, nil
		case "=":
			return "", nil
		}
	}
	return "", fmt.Errorf("git did not confirm the branch update")
}

func nonFastForward(output, refspec string) bool {
	for line := range strings.SplitSeq(output, "\n") {
		flag, rest, _ := strings.Cut(line, "\t")
		got, reason, _ := strings.Cut(rest, "\t")
		if flag == "!" && got == refspec {
			return reason == "[rejected] (non-fast-forward)" || reason == "[rejected] (fetch first)"
		}
	}
	return false
}

func workflowPermissionRefused(output, stderr string) (string, bool) {
	for _, stream := range []string{stderr, output} {
		for line := range strings.SplitSeq(stream, "\n") {
			trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "remote:"))
			lower := strings.ToLower(trimmed)
			if strings.Contains(lower, "refusing to allow") && strings.Contains(lower, "create or update workflow") {
				return trimmed, true
			}
		}
	}
	return "", false
}

const maxPushErrorBytes = 512

func pushErrorDetail(output, stderr string) string {
	var parts []string
	for line := range strings.SplitSeq(stderr, "\n") {
		trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "remote:"))
		if trimmed == "" || strings.HasPrefix(trimmed, "To ") || strings.HasPrefix(trimmed, "! [") {
			continue
		}
		parts = append(parts, trimmed)
	}
	if len(parts) == 0 {
		for line := range strings.SplitSeq(output, "\n") {
			flag, rest, _ := strings.Cut(line, "\t")
			if flag == "!" && rest != "" {
				parts = append(parts, strings.TrimSpace(rest))
			}
		}
	}
	detail := strings.Join(parts, "; ")
	if len(detail) > maxPushErrorBytes {
		return detail[:maxPushErrorBytes] + "..."
	}
	return detail
}

// publishGit returns git's stdout and stderr, also when it fails: a refused push says why there.
//
//nolint:gosec // the node fixes the commands, ref and remote
func publishGit(ctx context.Context, dir string, env []string, args ...string) (string, string, error) {
	cmd := exec.CommandContext(ctx, "git", append(gitOptions(true), args...)...)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), "GIT_TERMINAL_PROMPT=0"), env...)
	out, err := cmd.Output()
	if err != nil {
		var stderr string
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			stderr = string(exit.Stderr)
		}
		return string(out), stderr, fmt.Errorf("git command while publishing: %w", err)
	}
	return string(out), "", nil
}
