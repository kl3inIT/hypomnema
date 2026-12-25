package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/kl3inIT/hypomnema/internal/node/bridge"
	"github.com/kl3inIT/hypomnema/internal/node/githubapp"
	"github.com/kl3inIT/hypomnema/internal/node/gitssh"
	"github.com/kl3inIT/hypomnema/internal/node/worktree"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

func canPublish(o nodeproto.Offer) bool {
	return o.Repo != "" && o.RepoHost == githost.GitHubHost && !isReadOnlyOffer(o)
}

func canPublishPRBody(o nodeproto.Offer) bool {
	if o.Repo == "" || o.RepoHost == "" || isReadOnlyOffer(o) {
		return false
	}

	switch githost.Kind(o.RepoKind) {
	case githost.GitLab:
		return o.RepoToken != ""
	case githost.GitHub:
		return o.RepoToken != "" || o.GitHubApp
	default:
		return o.RepoHost == githost.GitHubHost && (o.RepoToken != "" || o.GitHubApp)
	}
}

// pushBranch is the branch the Task's commits go to: the branch of the Task it continues, else its own (issue #690).
func pushBranch(o nodeproto.Offer) string {
	if o.PushBranch != "" {
		return o.PushBranch
	}
	return worktree.Branch(o.TaskID)
}

// startBranch is the branch the Task's worktree starts from: the Run's base, or the branch it continues or stacks on.
func startBranch(o nodeproto.Offer) string {
	if o.StartFrom != "" {
		return o.StartFrom
	}
	return o.Base
}

// prBase is the base of the pull request the Task opens or reviews.
func prBase(o nodeproto.Offer) string {
	if o.PRBase != "" {
		return o.PRBase
	}
	return o.Base
}

// targetRepo is the repository the Task starts from and pushes to: PushRepo when the pull request lives on a fork,
// else the Run's own Repo (issue #2278).
func targetRepo(o nodeproto.Offer) string {
	if o.PushRepo != "" {
		return o.PushRepo
	}
	return o.Repo
}

// isFork reports whether the Task's worktree clones and pushes to a different repository than the Run's own Repo.
func isFork(o nodeproto.Offer) bool {
	return o.PushRepo != "" && !strings.EqualFold(o.PushRepo, o.Repo)
}

func githubPushRemote(o nodeproto.Offer) bool {
	if o.RepoSSHURL == "" || isFork(o) {
		return true
	}
	remote := o.RepoSSHURL
	if strings.HasPrefix(remote, "ssh://") {
		parsed, err := url.Parse(remote)
		if err != nil {
			return false
		}
		switch parsed.Host {
		case "github.com", "github.com:22", "ssh.github.com:443":
			parsed.Scheme, parsed.Host, parsed.User = "https", githost.GitHubHost, nil
			remote = parsed.String()
		default:
			return false
		}
	}
	repo, err := githost.Parse(remote)
	return err == nil && repo.Host == githost.GitHubHost && strings.EqualFold(repo.Path, o.Repo)
}

func (s *Supervisor) repoSource(o nodeproto.Offer) (worktree.Source, error) {
	return s.repoSourceWith(o, o.RepoToken)
}

// freshSource is the repository with the offer's token, or, when the offer is the owner's GitHub App's, which
// carries none, with a fresh token of the App's asked of the agent API now (issue #1262).
func (s *Supervisor) freshSource(ctx context.Context, o nodeproto.Offer) (worktree.Source, error) {
	if !o.GitHubApp {
		return s.repoSource(o)
	}

	token, err := (githubapp.Client{URL: s.URL, Key: o.AgentKey, HTTP: &http.Client{Timeout: time.Minute}}).Token(ctx)
	if err != nil {
		return worktree.Source{}, err
	}

	return s.repoSourceWith(o, token)
}

func (s *Supervisor) repoSourceWith(o nodeproto.Offer, token string) (worktree.Source, error) {
	repo := targetRepo(o)
	src, err := worktree.SourceOf(o.RepoHost, o.RepoKind, repo, token)
	src.Identity = githost.Identity{Name: o.GitName, Email: o.GitEmail}
	src.Committer = githost.Identity{Name: o.GitCommitterName, Email: o.GitCommitterEmail}
	if err != nil || o.RepoSSHURL == "" || !strings.EqualFold(repo, o.Repo) {
		return src, err
	}
	if s.URL == "" || o.AgentKey == "" {
		return worktree.Source{}, errors.New("the repository is cloned over SSH, but the node has no key or control plane " +
			"address to ask for the SSH key with")
	}
	return src.OverSSH(o.RepoSSHURL, gitssh.Env(s.Exe, s.URL, o.AgentKey))
}

func (s *Supervisor) relayPublish(ctx context.Context, w *Worker) {
	if !canPublish(w.offer) {
		return
	}
	dir := bridge.Dir(w.dir)
	requests, err := bridge.PublishRequests(dir)
	if err != nil {
		w.Report(ctx, err)
		return
	}
	for _, id := range requests {
		if ctx.Err() != nil {
			return
		}
		result, done, err := bridge.Published(dir, id)
		if err != nil {
			w.Report(ctx, err)
			continue
		}
		if !done {
			message, err := s.publishBranch(ctx, w)
			result = bridge.PublishResult{Message: message, Failed: err != nil}
			if err != nil {
				result.Message = err.Error()
			}
		}
		w.Report(ctx, bridge.CompletePublish(dir, id, result))
	}
}

func (s *Supervisor) publishBranch(ctx context.Context, w *Worker) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	o := w.offer
	if !githubPushRemote(o) {
		return "", errors.New("the configured SSH destination does not match this Run's GitHub repository")
	}
	if isFork(o) && !o.GitHubApp && o.RepoToken == "" {
		return "", fmt.Errorf("cannot push to fork %s: the GitHub App is not installed on %s and no %s Connection "+
			"token is available for this Dispatch", o.PushRepo, o.PushRepo, o.RepoHost)
	}
	src, err := s.freshSource(ctx, o)
	if err != nil {
		return "", err
	}
	branch := pushBranch(o)
	sha, err := worktree.Publish(ctx, src, o.Worktree, o.TaskID, branch)
	if err != nil {
		return "", err
	}
	if sha == "" {
		return "The branch is already up to date. No new push evidence was recorded.", nil
	}
	if err := w.r.PublishedHead(ctx, nodeproto.PublishedHead{Branch: branch, SHA: sha}); err != nil {
		return "", fmt.Errorf("pushed %s but could not queue its push evidence: %w", branch, err)
	}
	return "Pushed " + branch + " at " + sha + ".", nil
}

const maxPRBodyBytes = 1 << 20

func (s *Supervisor) httpClient() *http.Client {
	if s.HTTP != nil {
		return s.HTTP
	}

	return &http.Client{Timeout: time.Minute}
}

func (s *Supervisor) relayPublishPRBody(ctx context.Context, w *Worker) {
	if !canPublishPRBody(w.offer) {
		return
	}

	dir := bridge.Dir(w.dir)
	requests, err := bridge.PRBodyRequests(dir)
	if err != nil {
		w.Report(ctx, err)
		return
	}

	for _, id := range requests {
		if ctx.Err() != nil {
			return
		}

		result, done, err := bridge.PublishedPRBody(dir, id)
		if err != nil {
			w.Report(ctx, err)
			continue
		}

		if !done {
			req, readErr := bridge.ReadPRBodyRequest(dir, id)
			var message string
			if readErr != nil {
				err = readErr
			} else {
				message, err = s.publishPRBody(ctx, w, req)
			}

			result = bridge.PublishResult{Message: message, Failed: err != nil}
			if err != nil {
				result.Message = err.Error()
			}
		}

		w.Report(ctx, bridge.CompletePublishPRBody(dir, id, result))
	}
}

func (s *Supervisor) publishPRBody(ctx context.Context, w *Worker, req bridge.PRBodyRequest) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	o := w.offer

	body := req.Body
	if strings.TrimSpace(req.Path) != "" {
		var err error
		body, err = readWorktreeBodyFile(ctx, o.Worktree, req.Path)
		if err != nil {
			return "", err
		}
	}

	kind := githost.Kind(o.RepoKind)
	if kind == "" && o.RepoHost == githost.GitHubHost {
		kind = githost.GitHub
	}

	token := o.RepoToken
	if o.GitHubApp {
		var err error
		token, err = (githubapp.Client{URL: s.URL, Key: o.AgentKey, HTTP: s.httpClient()}).Token(ctx)
		if err != nil {
			return "", err
		}
	}

	if token == "" {
		return "", fmt.Errorf("cannot update pull request body on %s: no credentials are available for this Dispatch",
			o.RepoHost)
	}

	res, err := githost.UpdateRequestBody(
		ctx, s.httpClient(), kind,
		githost.Repo{Host: o.RepoHost, Path: o.Repo},
		targetRepo(o), pushBranch(o), body, token,
	)
	if err != nil {
		return "", err
	}

	if err := w.r.PublishedPRBody(ctx, nodeproto.PublishedPRBody{
		PullRequest: res.URL,
		SHA256:      res.SHA256,
		UpdatedAt:   res.UpdatedAt,
	}); err != nil {
		return "", fmt.Errorf("updated %s body but could not queue its evidence: %w", res.URL, err)
	}

	if res.UpdatedAt != "" {
		return fmt.Sprintf("Updated %s body (sha256: %s, updated_at: %s).", res.URL, res.SHA256, res.UpdatedAt), nil
	}

	return fmt.Sprintf("Updated %s body (sha256: %s).", res.URL, res.SHA256), nil
}

// readWorktreeBodyFile reads the file name of the worktree, waiting for it no longer than ctx: a disk that hangs must not
// hold the relay of every worker.
func readWorktreeBodyFile(ctx context.Context, worktreeDir, name string) (string, error) {
	type result struct {
		body string
		err  error
	}

	read := make(chan result, 1)

	go func() {
		body, err := readBodyIn(worktreeDir, name)
		read <- result{body, err}
	}()

	select {
	case r := <-read:
		return r.body, r.err
	case <-ctx.Done():
		return "", fmt.Errorf("reading %s: %w", name, ctx.Err())
	}
}

// readBodyIn opens name through the worktree's root, so a link swapped in while it is read cannot lead outside, and
// checks the file it opened, not its name. O_NONBLOCK keeps the open of a FIFO from waiting for a writer.
func readBodyIn(worktreeDir, name string) (string, error) {
	if worktreeDir == "" {
		return "", errors.New("no worktree is set for this Dispatch")
	}

	rel, ok := worktreePath(worktreeDir, name)
	if !ok {
		return "", fmt.Errorf("path %q must be inside the worktree", name)
	}

	root, err := os.OpenRoot(worktreeDir)
	if err != nil {
		return "", fmt.Errorf("opening the worktree: %w", err)
	}
	defer root.Close() //nolint:errcheck // only read through

	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", fmt.Errorf("opening %q inside the worktree: %w", name, err)
	}
	defer f.Close() //nolint:errcheck // read-only file

	info, err := f.Stat()
	if err != nil {
		return "", err
	}

	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%q is not a regular file", name)
	}

	data, err := io.ReadAll(io.LimitReader(f, maxPRBodyBytes+1))
	if err != nil {
		return "", err
	}

	if len(data) > maxPRBodyBytes {
		return "", fmt.Errorf("pull request body file %q exceeds %d bytes", name, maxPRBodyBytes)
	}

	return string(data), nil
}

// worktreePath is name relative to the worktree, when it is in it. An absolute name may reach the worktree by another
// path than worktreeDir, such as one with its links resolved.
func worktreePath(worktreeDir, name string) (string, bool) {
	if !filepath.IsAbs(name) {
		name = filepath.Clean(name)

		return name, filepath.IsLocal(name)
	}

	if rel, err := filepath.Rel(worktreeDir, name); err == nil && filepath.IsLocal(rel) {
		return rel, true
	}

	dir, err := filepath.EvalSymlinks(worktreeDir)
	if err != nil {
		return "", false
	}

	parent, err := filepath.EvalSymlinks(filepath.Dir(name))
	if err != nil {
		return "", false
	}

	rel, err := filepath.Rel(dir, filepath.Join(parent, filepath.Base(name)))

	return rel, err == nil && filepath.IsLocal(rel)
}
