package orchestration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// Git hosts and repositories (issue #44). github.com and gitlab.com are known;
// the owner declares a company's server once with its kind. A repository can
// be registered under a name, so a Run names it shortly and gets its base
// branch. What a host is and how its kind behaves is in internal/shared/githost.

// GitHost is a host the owner declared, or one everyone knows.
type GitHost struct {
	Host string
	Kind githost.Kind
	// Known is true for github.com and gitlab.com, which need no declaration.
	Known bool
	// Connections are the labels of the host's Connections, oldest first;
	// empty when the owner gave it none.
	Connections []string
	CreatedAt   time.Time
}

// HasToken says whether the owner gave the host a Connection.
func (h GitHost) HasToken() bool { return len(h.Connections) > 0 }

// Repo is a repository registered under a name.
type Repo struct {
	Name string
	Host string
	Path string
	// Base is the branch worktrees start from when a Run names none.
	Base string
	// Connection is the label of the host's Connection work on it uses;
	// empty for the host's only one.
	Connection string
	// SSHURL is the address the node clones and fetches it from over SSH,
	// with the control plane's own key (issue #625); empty for HTTPS with
	// the host's token.
	SSHURL string
	// SSHHostKey is the SSH host's public keys the owner confirmed, one
	// "<type> <base64>" a line: the node trusts the host under them alone.
	// Set whenever SSHURL is.
	SSHHostKey string
	// ReviewStatus reports whether the control plane posts its review commit
	// status on pull or merge requests of this repository (issue #2265).
	ReviewStatus bool
	// MergeOutsideOnCorrect reports whether the control plane turns the host's auto-merge on for a pull request no
	// worker made once its current head is reviewed correct (issue #2510).
	MergeOutsideOnCorrect bool
	// GitLabReviewComments reports whether the control plane writes a review's comments on merge requests of this
	// repository (issue #2930). It has no effect on GitHub.
	GitLabReviewComments bool
	// OutsideReviews is where the automatic review of its merge requests is while GitLabReviewComments is on (issue
	// #2930), nil otherwise. Filled by ListRepos.
	OutsideReviews *OutsideReviews
	// Bot is the id of the Bot that owns its work (issue #1334; botrepos.go), empty for none: a Run on it goes to that
	// Bot's chat. Filled by ListRepos.
	Bot       string
	CreatedAt time.Time
}

var repoNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// AddGitHost declares a host and its kind, or changes the kind of a declared
// one. github.com and gitlab.com are known and cannot be declared otherwise.
func (s *Service) AddGitHost(ctx context.Context, host string, kind githost.Kind) (GitHost, error) {
	if !githost.ValidHost(host) || !githost.ValidKind(kind) {
		return GitHost{}, fmt.Errorf("%w: a host is a name such as gitlab.company.example, of kind github or gitlab",
			ErrInvalid)
	}

	if known, ok := githost.KnownKind(host); ok && known != kind {
		return GitHost{}, fmt.Errorf("%w: %s is %s", ErrInvalid, host, known)
	}

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		if err := q.UpsertGitHost(ctx, store.UpsertGitHostParams{Host: host, Kind: string(kind), Now: now}); err != nil {
			return err
		}

		return s.syncOutsideReviews(ctx, q, now)
	})
	if err != nil {
		return GitHost{}, fmt.Errorf("declaring host %s: %w", host, err)
	}

	return s.GitHostOf(ctx, host)
}

// RemoveGitHost forgets a declared host. It is refused while an open Run or a
// registered repository is on it, and while it still has a Connection: the
// vault holds its credential, so whoever removes a host removes those first.
func (s *Service) RemoveGitHost(ctx context.Context, host string) error {
	if _, known := githost.KnownKind(host); known {
		return fmt.Errorf("%w: %s is always known", ErrInvalid, host)
	}

	return s.write(ctx, func(q *store.Queries, _ int64) error {
		if rows, err := q.ListConnectionsOf(ctx, host); err != nil {
			return fmt.Errorf("listing the connections of %s: %w", host, err)
		} else if len(rows) > 0 {
			return fmt.Errorf("%w: %s still has %d connections", ErrConflict, host, len(rows))
		}

		runs, err := q.CountOpenRunsOnHost(ctx, nullString(host))
		if err != nil {
			return fmt.Errorf("counting the runs on %s: %w", host, err)
		}

		repos, err := q.CountReposOnHost(ctx, host)
		if err != nil {
			return fmt.Errorf("counting the repositories on %s: %w", host, err)
		}

		if runs > 0 || repos > 0 {
			return fmt.Errorf("%w: %s has %d open runs and %d registered repositories", ErrConflict, host, runs, repos)
		}

		n, err := q.DeleteGitHost(ctx, host)
		if err != nil {
			return fmt.Errorf("removing host %s: %w", host, err)
		}

		if n == 0 {
			return fmt.Errorf("%w: host %s is not declared", ErrNotFound, host)
		}

		return nil
	})
}

// ListGitHosts returns the hosts a Run can be on: the known ones, then the
// declared ones by name.
func (s *Service) ListGitHosts(ctx context.Context) ([]GitHost, error) {
	rows, err := s.read().ListGitHosts(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing hosts: %w", err)
	}

	conns, err := s.read().ListConnections(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing connections: %w", err)
	}

	out := []GitHost{
		{Host: githost.GitHubHost, Kind: githost.GitHub, Known: true},
		{Host: githost.GitLabHost, Kind: githost.GitLab, Known: true},
	}

	for _, r := range rows {
		// A row of a known host is left from when it named the host's token.
		if _, known := githost.KnownKind(r.Host); known {
			continue
		}

		out = append(out, gitHostFromRow(r))
	}

	for i := range out {
		for _, c := range conns {
			if c.Integration == out[i].Host {
				out[i].Connections = append(out[i].Connections, c.Label)
			}
		}
	}

	return out, nil
}

func gitHostFromRow(r store.GitHost) GitHost {
	return GitHost{Host: r.Host, Kind: githost.Kind(r.Kind), CreatedAt: millis(r.CreatedAt)}
}

// GitHostOf returns a host a Run can be on, with the labels of its
// Connections; ErrInvalid for a host that is not known.
func (s *Service) GitHostOf(ctx context.Context, host string) (GitHost, error) {
	q := s.read()

	h, err := gitHostOf(ctx, q, host)
	if err != nil {
		return GitHost{}, err
	}

	rows, err := q.ListConnectionsOf(ctx, host)
	if err != nil {
		return GitHost{}, fmt.Errorf("listing the connections of %s: %w", host, err)
	}

	for _, r := range rows {
		h.Connections = append(h.Connections, r.Label)
	}

	return h, nil
}

// gitHostOf returns a host a Run can be on, without its Connections;
// ErrInvalid names the command that declares one that is not known.
func gitHostOf(ctx context.Context, q *store.Queries, host string) (GitHost, error) {
	if kind, ok := githost.KnownKind(host); ok {
		return GitHost{Host: host, Kind: kind, Known: true}, nil
	}

	row, err := q.GetGitHost(ctx, host)

	if errors.Is(err, sql.ErrNoRows) {
		return GitHost{}, fmt.Errorf("%w: the host %s is not known; declare it with `hypomnema hosts add %s --kind gitlab`",
			ErrInvalid, host, host)
	}

	if err != nil {
		return GitHost{}, fmt.Errorf("reading host %s: %w", host, err)
	}

	return gitHostFromRow(row), nil
}

// KindOfHost says the kind of a host a Run can be on, and false for another.
func (s *Service) KindOfHost(ctx context.Context, host string) (githost.Kind, bool) {
	h, err := gitHostOf(ctx, s.read(), host)

	return h.Kind, err == nil
}

// AddRepo registers a repository under a name, or changes what the name means.
// The repository is given as a Run takes it: owner/name or a URL on a host
// that is known. connection, when given, is the label of the host's Connection
// work on it uses; sshURL, when given, is where the node clones it from over
// SSH instead of HTTPS (issue #625), and sshHostKey the host's public keys,
// as ssh-keyscan prints them, which it must then be given: the node trusts
// the host under them alone, never on first use. reviewStatus,
// mergeOutside and gitLabComments, when nil, keep what a name registered on the same host had.
func (s *Service) AddRepo(ctx context.Context, name, repo, base, connection, sshURL, sshHostKey string,
	reviewStatus, mergeOutside, gitLabComments *bool,
) (Repo, error) {
	if !repoNamePattern.MatchString(name) {
		return Repo{}, fmt.Errorf("%w: a repository's name is lower-case letters, digits, dots and dashes", ErrInvalid)
	}

	if sshURL != "" && !githost.ValidSSHURL(sshURL) {
		return Repo{}, fmt.Errorf("%w: an SSH address is ssh://git@host[:port]/group/name.git or "+
			"git@host:group/name.git", ErrInvalid)
	}

	switch {
	case sshURL == "" && sshHostKey != "":
		return Repo{}, fmt.Errorf("%w: an SSH host key goes with an SSH address", ErrInvalid)
	case sshURL != "":
		keys, err := githost.ParseHostKeys(sshHostKey)
		if err != nil {
			return Repo{}, fmt.Errorf("%w: %w; read it with `ssh-keyscan -p <port> <host>` and check its "+
				"fingerprint", ErrInvalid, err)
		}

		sshHostKey = keys
	}

	parsed, err := githost.Parse(repo)
	if err != nil {
		return Repo{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	err = s.write(ctx, func(q *store.Queries, now int64) error {
		host, err := gitHostOf(ctx, q, parsed.Host)
		if err != nil {
			return err
		}

		if connection != "" {
			_, err := q.GetConnection(ctx, store.GetConnectionParams{Integration: parsed.Host, Label: connection})
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("%w: %s has no connection %s", ErrInvalid, parsed.Host, connection)
			}

			if err != nil {
				return fmt.Errorf("reading connection %s:%s: %w", parsed.Host, connection, err)
			}
		}

		enabled, merge, comments := host.Kind != githost.GitLab, false, false
		if existing, err := q.GetRepo(ctx, name); err == nil && existing.Host == parsed.Host {
			enabled, merge = existing.ReviewStatus != 0, existing.MergeOutsideOnCorrect != 0
			comments = existing.GitlabReviewComments != 0
		} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("reading repository %s: %w", name, err)
		}

		if reviewStatus != nil {
			enabled = *reviewStatus
		}

		if mergeOutside != nil {
			merge = *mergeOutside
		}

		if gitLabComments != nil {
			comments = *gitLabComments
		}

		if err := q.UpsertRepo(ctx, store.UpsertRepoParams{
			Name: name, Host: parsed.Host, Path: parsed.Path, Base: nullString(base),
			Connection: nullString(connection), SshUrl: nullString(sshURL), SshHostKey: nullString(sshHostKey),
			ReviewStatus: boolInt(enabled), MergeOutsideOnCorrect: boolInt(merge),
			GitlabReviewComments: boolInt(comments), Now: now,
		}); err != nil {
			return err
		}

		if err := s.syncOutsideReviews(ctx, q, now); err != nil {
			return err
		}

		return endSwitchedOffReviewNotes(ctx, q, now)
	})
	if err != nil {
		return Repo{}, fmt.Errorf("registering repository %s: %w", name, err)
	}

	row, err := s.read().GetRepo(ctx, name)
	if err != nil {
		return Repo{}, notFound(err, "repository", name)
	}

	return repoFromRow(row), nil
}

// RemoveRepo forgets a registered repository. Runs that named it keep their
// host and path.
func (s *Service) RemoveRepo(ctx context.Context, name string) error {
	return s.write(ctx, func(q *store.Queries, now int64) error {
		n, err := q.DeleteRepo(ctx, name)
		if err != nil {
			return fmt.Errorf("removing repository %s: %w", name, err)
		}

		if n == 0 {
			return fmt.Errorf("%w: repository %s is not registered", ErrNotFound, name)
		}

		if err := s.syncOutsideReviews(ctx, q, now); err != nil {
			return err
		}

		return endSwitchedOffReviewNotes(ctx, q, now)
	})
}

// ListRepos returns the registered repositories by name.
func (s *Service) ListRepos(ctx context.Context) ([]Repo, error) {
	q := s.read()

	rows, err := q.ListRepos(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing repositories: %w", err)
	}

	owned, err := q.ListBotRepos(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing the bots' repositories: %w", err)
	}

	// Hosts compare paths without case, as bot_repos does.
	ownerOf := make(map[githost.Repo]string, len(owned))
	for _, o := range owned {
		ownerOf[githost.Repo{Host: o.Host, Path: strings.ToLower(o.Path)}] = o.BotID
	}

	outside, err := s.outsideReviewsOf(ctx, q)
	if err != nil {
		return nil, err
	}

	out := make([]Repo, 0, len(rows))
	for _, r := range rows {
		repo := repoFromRow(r)
		repo.OutsideReviews = outside[outsideKey(r.Host, r.Path)]
		repo.Bot = ownerOf[githost.Repo{Host: r.Host, Path: strings.ToLower(r.Path)}]
		out = append(out, repo)
	}

	return out, nil
}

func repoFromRow(r store.Repo) Repo {
	return Repo{
		Name: r.Name, Host: r.Host, Path: r.Path, Base: r.Base.String, Connection: r.Connection.String,
		SSHURL: r.SshUrl.String, SSHHostKey: r.SshHostKey.String, ReviewStatus: r.ReviewStatus != 0,
		MergeOutsideOnCorrect: r.MergeOutsideOnCorrect != 0, GitLabReviewComments: r.GitlabReviewComments != 0,
		CreatedAt: millis(r.CreatedAt),
	}
}

// SSHOfDispatch is the SSH host keys of the repository a Dispatch's Run
// works on, when the owner registered it with an SSH address (issue #625),
// and false otherwise: only such a Dispatch is given the control plane's SSH
// key, and the host's keys to trust.
func (s *Service) SSHOfDispatch(ctx context.Context, dispatchID string) (string, bool, error) {
	row, err := s.read().SSHOfDispatch(ctx, dispatchID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}

	if err != nil {
		return "", false, fmt.Errorf("reading the SSH address of dispatch %s: %w", dispatchID, err)
	}

	return row.SshHostKey.String, row.SshUrl.Valid, nil
}

// sshURLOf is the SSH address of the repository registered at host and path,
// or "" when it has none.
func sshURLOf(ctx context.Context, q *store.Queries, host, path string) (string, error) {
	url, err := q.SSHURLOfRepo(ctx, store.SSHURLOfRepoParams{Host: host, Path: path})
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}

	if err != nil {
		return "", fmt.Errorf("reading the SSH address of %s/%s: %w", host, path, err)
	}

	return url.String, nil
}

// resolveRepo turns what a Run was given into a host, a path and the base its
// registered repository names: a registered name first, else owner/name or a
// URL. The host must be known.
func (s *Service) resolveRepo(ctx context.Context, q *store.Queries, given string) (githost.Repo, string, error) {
	if repoNamePattern.MatchString(given) {
		row, err := q.GetRepo(ctx, given)
		if err == nil {
			return githost.Repo{Host: row.Host, Path: row.Path}, row.Base.String, nil
		}

		if !errors.Is(err, sql.ErrNoRows) {
			return githost.Repo{}, "", fmt.Errorf("reading repository %s: %w", given, err)
		}
	}

	parsed, err := githost.Parse(given)
	if err != nil {
		return githost.Repo{}, "", fmt.Errorf("%w: %w; or name a repository registered with `hypomnema repos add`",
			ErrInvalid, err)
	}

	if _, err := gitHostOf(ctx, q, parsed.Host); err != nil {
		return githost.Repo{}, "", err
	}

	return parsed, "", nil
}

type repoAccessCheck struct {
	allowed     map[string]bool
	hostAllowed map[string]bool
	errors      map[string]error
}

type repoAccessCandidate struct {
	kind githost.Kind
	conn Connection
}

// probeRunRepoAccess checks candidate git host Connections outside the SQLite
// write transaction so network I/O never holds the writer lock (issue #2319).
func (s *Service) probeRunRepoAccess(ctx context.Context, nr NewRun) (*repoAccessCheck, error) {
	q := s.read()

	targetHost, path, ok, err := probeRepoTarget(ctx, q, nr.Repo)
	if err != nil {
		return nil, err
	}

	if !ok {
		return &repoAccessCheck{}, nil
	}

	var callerBot *Bot

	if nr.Bot != "" {
		if b, found, err := botIfAny(ctx, q, nr.Bot); err == nil && found {
			callerBot = &b
		}
	} else if nr.ChatID != "" {
		if chat, err := q.GetChat(ctx, nr.ChatID); err == nil && chat.BotID != "" {
			if b, found, err := botIfAny(ctx, q, chat.BotID); err == nil && found {
				callerBot = &b
			}
		}
	}

	knownHosts, conns, err := loadGitHostConnections(ctx, q)
	if err != nil {
		return nil, err
	}

	var candidates []repoAccessCandidate

	for _, c := range conns {
		kind, isGit := knownHosts[c.Integration]
		if !isGit {
			continue
		}

		if targetHost != "" && c.Integration != targetHost {
			continue
		}

		use := Use(c.Integration, c.Label)
		if callerBot != nil && !callerBot.Connections.Allows(use) {
			continue
		}

		if c.Integration == githost.GitHubHost {
			if strings.Count(path, "/") != 1 {
				continue
			}

			if callerBot != nil {
				if repos, limited := callerBot.GitHubRepos(use); limited && !slices.Contains(repos, strings.ToLower(path)) {
					continue
				}
			}
		}

		candidates = append(candidates, repoAccessCandidate{kind: kind, conn: connectionFromRow(c)})
	}

	res := &repoAccessCheck{
		allowed:     make(map[string]bool, len(candidates)),
		hostAllowed: make(map[string]bool),
		errors:      make(map[string]error),
	}

	for _, cand := range candidates {
		allowed, err := s.repoAccess.CanReadRepo(ctx, cand.kind, cand.conn, path)
		res.allowed[Use(cand.conn.Integration, cand.conn.Label)] = allowed
		if err != nil && res.errors[cand.conn.Integration] == nil {
			res.errors[cand.conn.Integration] = err
		}
	}

	// A GitHub App installation can grant workers access to github.com only when
	// there is truly no github.com Connection and the Bot is not limited on
	// Connections or GitHub repositories.
	if !hasConnectionOnHost(conns, githost.GitHubHost) && (targetHost == "" || targetHost == githost.GitHubHost) &&
		strings.Count(path, "/") == 1 &&
		(callerBot == nil || (!callerBot.Connections.Limited && !hasGitHubScope(callerBot))) {
		allowed, err := s.repoAccess.CanReadRepo(ctx, githost.GitHub, Connection{Integration: githost.GitHubHost}, path)
		if allowed {
			res.hostAllowed[githost.GitHubHost] = true
		}

		if err != nil && res.errors[githost.GitHubHost] == nil {
			res.errors[githost.GitHubHost] = err
		}
	}

	return res, nil
}

// probeRepoTarget extracts the host (if known) and repository path to probe for
// given; ok is false when given is malformed or clones over SSH (no HTTPS token
// check applies), leaving resolveRunRepo to handle it.
func probeRepoTarget(
	ctx context.Context, q *store.Queries, given string,
) (targetHost, path string, ok bool, err error) {
	switch {
	case repoNamePattern.MatchString(given):
		row, getErr := q.GetRepo(ctx, given)
		if getErr == nil {
			if row.SshUrl.Valid && row.SshUrl.String != "" {
				return "", "", false, nil
			}

			return row.Host, row.Path, true, nil
		}

		if !errors.Is(getErr, sql.ErrNoRows) {
			return "", "", false, fmt.Errorf("reading repository %s: %w", given, getErr)
		}
	case githost.HasHost(given):
		if parsed, parseErr := githost.Parse(given); parseErr == nil {
			return parsed.Host, parsed.Path, true, nil
		}
	default:
		if p, parseErr := githost.ParseBare(given); parseErr == nil {
			return "", p, true, nil
		}
	}

	return "", "", false, nil
}

// resolveRunRepo turns what a new Run was given into a host, a path and any
// registered base branch (issue #2319). Registered names and explicit URLs keep
// their host; a bare path without a host is resolved from the Run's uses,
// registered/owned repositories, or the Bot's git host Connections (cli/cli
// DefaultHost + OpenMausBot connector-scopes + ConnectionFor's unique-match
// rule: never guess when none or more than one host fits). A registered alias's
// base branch applies only when the Run names that alias, not a bare path.
// For a Bot whose Connections are limited (or any host with Connections when
// access is checked), a repository that cannot be reached is refused before
// any Run or Dispatch is created.
func (s *Service) resolveRunRepo(ctx context.Context, q *store.Queries, given string, uses []string, bot *Bot,
	checked *repoAccessCheck,
) (githost.Repo, string, error) {
	if repoNamePattern.MatchString(given) {
		row, err := q.GetRepo(ctx, given)
		if err == nil {
			repo := githost.Repo{Host: row.Host, Path: row.Path}
			if !row.SshUrl.Valid || row.SshUrl.String == "" {
				if err := checkBotRepoReachable(ctx, q, bot, repo, checked); err != nil {
					return githost.Repo{}, "", err
				}
			}

			return repo, row.Base.String, nil
		}

		if !errors.Is(err, sql.ErrNoRows) {
			return githost.Repo{}, "", fmt.Errorf("reading repository %s: %w", given, err)
		}
	}

	if githost.HasHost(given) {
		parsed, err := githost.Parse(given)
		if err != nil {
			return githost.Repo{}, "", fmt.Errorf("%w: %w; or name a repository registered with `hypomnema repos add`",
				ErrInvalid, err)
		}

		if _, err := gitHostOf(ctx, q, parsed.Host); err != nil {
			return githost.Repo{}, "", err
		}

		if err := checkBotRepoReachable(ctx, q, bot, parsed, checked); err != nil {
			return githost.Repo{}, "", err
		}

		return parsed, "", nil
	}

	path, err := githost.ParseBare(given)
	if err != nil {
		return githost.Repo{}, "", fmt.Errorf("%w: %w; or name a repository registered with `hypomnema repos add`",
			ErrInvalid, err)
	}

	knownHosts, conns, err := loadGitHostConnections(ctx, q)
	if err != nil {
		return githost.Repo{}, "", err
	}

	allHosts, matchingHosts := gitHostsForRepo(bot, path, knownHosts, conns, checked)

	// 1. Explicit git host(s) in the Run's --use.
	if useHost, ok, err := uniqueUseGitHost(given, uses, knownHosts); err != nil {
		return githost.Repo{}, "", err
	} else if ok {
		repo, err := githost.ForHost(useHost, path)
		if err != nil {
			return githost.Repo{}, "", fmt.Errorf("%w: %w", ErrInvalid, err)
		}

		if err := ensureBotCanReach(bot, repo, allHosts, matchingHosts, conns, checked); err != nil {
			return githost.Repo{}, "", err
		}

		return repo, "", nil
	}

	// 2. Registered repositories or Bot-owned repositories matching path on a reachable host.
	// Only the host is resolved here; a registered alias's base branch applies only when naming the alias.
	regHost, ok, err := uniqueRegisteredHost(ctx, q, given, path, bot, allHosts, matchingHosts, conns, checked)
	if err != nil {
		return githost.Repo{}, "", err
	}

	if ok {
		repo, err := githost.ForHost(regHost, path)
		if err != nil {
			return githost.Repo{}, "", fmt.Errorf("%w: %w", ErrInvalid, err)
		}

		return repo, "", nil
	}

	// 3. The Bot's (or system's) git host Connections that hold the repository.
	switch len(matchingHosts) {
	case 1:
		repo, err := githost.ForHost(matchingHosts[0], path)
		if err != nil {
			return githost.Repo{}, "", fmt.Errorf("%w: %w", ErrInvalid, err)
		}

		return repo, "", nil
	case 0:
		if (bot != nil && (bot.Connections.Limited || hasGitHubScope(bot))) || len(allHosts) > 0 {
			return githost.Repo{}, "", noMatchingHostError(given, bot, allHosts, conns, checked)
		}

		// No git host Connections are configured at all and the Bot is unlimited: keep github.com default.
		repo, err := githost.ForHost(githost.GitHubHost, path)
		if err != nil {
			return githost.Repo{}, "", fmt.Errorf("%w: %w; or name a repository registered with `hypomnema repos add`",
				ErrInvalid, err)
		}

		return repo, "", nil
	default:
		if bot != nil {
			return githost.Repo{}, "", fmt.Errorf(
				"%w: repository %q has no host and bot %s has more than one git host (%s); pass its URL such as https://%s/%s",
				ErrInvalid, given, bot.Name, strings.Join(matchingHosts, ", "), matchingHosts[0], path)
		}

		return githost.Repo{}, "", fmt.Errorf(
			"%w: repository %q has no host and more than one git host is connected (%s); pass its URL such as https://%s/%s",
			ErrInvalid, given, strings.Join(matchingHosts, ", "), matchingHosts[0], path)
	}
}

func loadGitHostConnections(ctx context.Context, q *store.Queries,
) (map[string]githost.Kind, []store.Connection, error) {
	rows, err := q.ListGitHosts(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("listing git hosts: %w", err)
	}

	known := map[string]githost.Kind{
		githost.GitHubHost: githost.GitHub,
		githost.GitLabHost: githost.GitLab,
	}
	for _, r := range rows {
		known[r.Host] = githost.Kind(r.Kind)
	}

	conns, err := q.ListConnections(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("listing connections: %w", err)
	}

	return known, conns, nil
}

// gitHostsForRepo returns (allHosts, matchingHosts) for bot and bare repository path:
// allHosts are the distinct git hosts of Connections the bot is allowed to use;
// matchingHosts are those whose Connection can hold path (respecting GitHub's owner/name
// shape, any ConnectionScope.Repositories on github.com, and live RepoAccess verification).
func gitHostsForRepo(bot *Bot, path string, known map[string]githost.Kind, conns []store.Connection,
	checked *repoAccessCheck,
) (allHosts, matchingHosts []string) {
	for _, c := range conns {
		if _, isGit := known[c.Integration]; !isGit {
			continue
		}

		if bot != nil && !bot.Connections.Allows(Use(c.Integration, c.Label)) {
			continue
		}

		allHosts = append(allHosts, c.Integration)

		if connectionHoldsRepo(c, bot, path, checked) {
			matchingHosts = append(matchingHosts, c.Integration)
		}
	}

	if !hasConnectionOnHost(conns, githost.GitHubHost) &&
		checked != nil && checked.hostAllowed[githost.GitHubHost] &&
		(bot == nil || (!bot.Connections.Limited && !hasGitHubScope(bot))) {
		allHosts = append(allHosts, githost.GitHubHost)
		matchingHosts = append(matchingHosts, githost.GitHubHost)
	}

	slices.Sort(allHosts)
	allHosts = slices.Compact(allHosts)

	slices.Sort(matchingHosts)
	matchingHosts = slices.Compact(matchingHosts)

	return allHosts, matchingHosts
}

func connectionHoldsRepo(c store.Connection, bot *Bot, path string, checked *repoAccessCheck) bool {
	use := Use(c.Integration, c.Label)

	if c.Integration == githost.GitHubHost {
		if strings.Count(path, "/") != 1 {
			return false
		}

		if bot != nil {
			if repos, limited := bot.GitHubRepos(use); limited && !slices.Contains(repos, strings.ToLower(path)) {
				return false
			}
		}

		if checked != nil {
			return checked.allowed[use]
		}

		return true
	}

	// Non-github.com hosts (such as GitLab project/group access tokens) do not
	// store their repository list in orchestration; require verified access and
	// fail closed when it cannot be determined.
	if checked == nil {
		return false
	}

	return checked.allowed[use]
}

func uniqueUseGitHost(given string, uses []string, known map[string]githost.Kind) (string, bool, error) {
	var hosts []string

	for _, u := range uses {
		integration, _, ok := SplitUse(strings.TrimSpace(u))
		if !ok {
			continue
		}

		if _, isGit := known[integration]; isGit {
			hosts = append(hosts, integration)
		}
	}

	slices.Sort(hosts)
	hosts = slices.Compact(hosts)

	switch len(hosts) {
	case 0:
		return "", false, nil
	case 1:
		return hosts[0], true, nil
	default:
		return "", false, fmt.Errorf(
			"%w: repository %q has no host and --use names more than one git host (%s); pass its URL",
			ErrInvalid, given, strings.Join(hosts, ", "))
	}
}

func uniqueRegisteredHost(
	ctx context.Context, q *store.Queries, given, path string, bot *Bot,
	allHosts, matchingHosts []string, conns []store.Connection, checked *repoAccessCheck,
) (host string, ok bool, err error) {
	repos, err := q.ListRepos(ctx)
	if err != nil {
		return "", false, fmt.Errorf("listing repositories: %w", err)
	}

	botRepos, err := q.ListBotRepos(ctx)
	if err != nil {
		return "", false, fmt.Errorf("listing bot repositories: %w", err)
	}

	var hosts []string

	for _, r := range repos {
		if !strings.EqualFold(r.Path, path) {
			continue
		}

		if ensureBotCanReach(bot, githost.Repo{Host: r.Host, Path: r.Path}, allHosts, matchingHosts, conns, checked) != nil {
			continue
		}

		hosts = append(hosts, r.Host)
	}

	for _, r := range botRepos {
		if !strings.EqualFold(r.Path, path) {
			continue
		}

		if ensureBotCanReach(bot, githost.Repo{Host: r.Host, Path: r.Path}, allHosts, matchingHosts, conns, checked) != nil {
			continue
		}

		hosts = append(hosts, r.Host)
	}

	slices.Sort(hosts)
	hosts = slices.Compact(hosts)

	switch len(hosts) {
	case 0:
		return "", false, nil
	case 1:
		return hosts[0], true, nil
	default:
		return "", false, fmt.Errorf(
			"%w: repository %q is registered on more than one host (%s); pass its URL",
			ErrInvalid, given, strings.Join(hosts, ", "))
	}
}

func checkBotRepoReachable(ctx context.Context, q *store.Queries, bot *Bot, repo githost.Repo,
	checked *repoAccessCheck,
) error {
	if bot == nil && checked == nil {
		return nil
	}

	knownHosts, conns, err := loadGitHostConnections(ctx, q)
	if err != nil {
		return err
	}

	allHosts, matchingHosts := gitHostsForRepo(bot, repo.Path, knownHosts, conns, checked)

	return ensureBotCanReach(bot, repo, allHosts, matchingHosts, conns, checked)
}

func ensureBotCanReach(bot *Bot, repo githost.Repo, allHosts, matchingHosts []string, conns []store.Connection,
	checked *repoAccessCheck,
) error {
	if bot != nil && repo.Host == githost.GitHubHost && hasGitHubScope(bot) &&
		!hasConnectionOnHost(conns, githost.GitHubHost) {
		return githubScopeWithoutConnectionError(bot, repo.String(), allHosts)
	}

	if bot != nil && bot.Connections.Limited {
		if slices.Contains(matchingHosts, repo.Host) {
			return nil
		}

		return fmt.Errorf("%w: bot %s cannot reach %s (hosts: %s)%s",
			ErrInvalid, bot.Name, repo, formatHosts(allHosts), repoCheckReason(checked, repo.Host))
	}

	// When the host has Connection(s), require at least one allowed Connection to hold repo
	// (respecting GitHub scopes and live RepoAccess verification).
	if (bot != nil || checked != nil) && hasConnectionOnHost(conns, repo.Host) &&
		!slices.Contains(matchingHosts, repo.Host) {
		if bot != nil {
			return fmt.Errorf("%w: bot %s cannot reach %s (hosts: %s)%s",
				ErrInvalid, bot.Name, repo, formatHosts(allHosts), repoCheckReason(checked, repo.Host))
		}

		return fmt.Errorf("%w: no connection on %s can read %s (hosts: %s)%s",
			ErrInvalid, repo.Host, repo, formatHosts(allHosts), repoCheckReason(checked, repo.Host))
	}

	return nil
}

func hasConnectionOnHost(conns []store.Connection, host string) bool {
	for _, c := range conns {
		if c.Integration == host {
			return true
		}
	}

	return false
}

func hasGitHubScope(bot *Bot) bool {
	return len(githubScopeLabels(bot)) > 0
}

func githubScopeLabels(bot *Bot) []string {
	if bot == nil {
		return nil
	}

	var labels []string

	for use := range bot.Scopes {
		if integration, label, ok := SplitUse(use); ok && integration == githost.GitHubHost {
			labels = append(labels, label)
		}
	}

	slices.Sort(labels)

	return labels
}

func dropGitHubScopeHint(bot *Bot, labels []string) string {
	label := "<label>"
	if len(labels) == 1 {
		label = labels[0]
	}

	return fmt.Sprintf("`hypomnema bots set %s --github-repos %s=all`", bot.Name, label)
}

func githubScopeWithoutConnectionError(bot *Bot, target string, allHosts []string) error {
	labels := githubScopeLabels(bot)

	return fmt.Errorf(
		"%w: bot %s cannot reach %s (hosts: %s): it has a github.com repository scope (%s) "+
			"but no github.com connection is configured; add a github.com connection or drop the scope with %s",
		ErrInvalid, bot.Name, target, formatHosts(allHosts), strings.Join(labels, ", "),
		dropGitHubScopeHint(bot, labels))
}

func noMatchingHostError(given string, bot *Bot, allHosts []string, conns []store.Connection,
	checked *repoAccessCheck,
) error {
	if bot != nil && hasGitHubScope(bot) && !hasConnectionOnHost(conns, githost.GitHubHost) {
		if len(allHosts) == 0 {
			return githubScopeWithoutConnectionError(bot, fmt.Sprintf("%q", given), allHosts)
		}

		labels := githubScopeLabels(bot)

		return fmt.Errorf(
			"%w: repository %q has no host and no git host connection of bot %s holds it (hosts: %s)%s; "+
				"it also has a github.com repository scope (%s) but no github.com connection is configured "+
				"(add a github.com connection, drop the scope with %s, or pass its URL)",
			ErrInvalid, given, bot.Name, formatHosts(allHosts), repoCheckReason(checked, ""),
			strings.Join(labels, ", "), dropGitHubScopeHint(bot, labels))
	}

	hosts := formatHosts(allHosts)
	reason := repoCheckReason(checked, "")

	if bot != nil {
		return fmt.Errorf(
			"%w: repository %q has no host and no git host connection of bot %s holds it (hosts: %s)%s; pass its URL or grant a git host connection",
			ErrInvalid, given, bot.Name, hosts, reason)
	}

	return fmt.Errorf(
		"%w: repository %q has no host and no connected git host holds it (hosts: %s)%s; pass its URL",
		ErrInvalid, given, hosts, reason)
}

func repoCheckReason(checked *repoAccessCheck, host string) string {
	if checked == nil || len(checked.errors) == 0 {
		return ""
	}

	if host != "" {
		if err := checked.errors[host]; err != nil {
			return fmt.Sprintf(" (access check failed: %v)", err)
		}

		return ""
	}

	hosts := make([]string, 0, len(checked.errors))
	for h := range checked.errors {
		hosts = append(hosts, h)
	}

	slices.Sort(hosts)

	return fmt.Sprintf(" (access check failed on %s: %v)", hosts[0], checked.errors[hosts[0]])
}

func formatHosts(hosts []string) string {
	if len(hosts) == 0 {
		return "none"
	}

	return strings.Join(hosts, ", ")
}
