// Package githost is what Hypomnema knows about a git host (issue #44): how a
// repository is named, where it is cloned from, which command opens a pull
// request and where that request is read on the web. Both binaries use it, so
// nothing else names a host. There is one Adapter a kind of host, as Orca has
// a ForgeProvider (src/main/source-control/forge-provider.ts), t3code a
// SourceControlProvider and Omnigent a GitProvider a host; the kinds are
// GitHub and GitLab, and a company's GitLab server is the GitLab kind at
// another host.
//
// A request to merge is called a pull request everywhere in Hypomnema
// (docs/glossary.md); GitLab's own word for it, merge request, appears only
// in what a worker is told to run.
package githost

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"
)

// Kind is a kind of git host.
type Kind string

// The kinds of host.
const (
	GitHub Kind = "github"
	GitLab Kind = "gitlab"
)

// The hosts whose kind is known without the owner saying so.
const (
	GitHubHost = "github.com"
	GitLabHost = "gitlab.com"
)

// ErrInvalid marks a repository or a host that cannot be one.
var ErrInvalid = errors.New("invalid repository")

// Repo is a repository on a host. Path is owner/name on GitHub and
// group/[subgroup/...]project on GitLab, without ".git".
type Repo struct {
	Host string
	Path string
}

// String is the repository as the owner writes it: owner/name on github.com,
// its https URL elsewhere.
func (r Repo) String() string {
	if r.Host == GitHubHost {
		return r.Path
	}

	return "https://" + r.Host + "/" + r.Path
}

var (
	hostPattern    = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?(:[0-9]{1,5})?$`)
	segmentPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)
	scpPattern     = regexp.MustCompile(`^[\w.-]+@([\w.-]+):(.+)$`)
)

// ValidHost reports whether s can be a host: a lower-case name, optionally
// with a port.
func ValidHost(s string) bool {
	return hostPattern.MatchString(s) && strings.Contains(s, ".") && !strings.Contains(s, "..")
}

// HasHost reports whether s explicitly names a git host (an https URL or git's
// user@host:path form).
func HasHost(s string) bool {
	s = strings.TrimSpace(s)

	return strings.Contains(s, "://") || scpPattern.MatchString(s)
}

// ParseBare reads a repository path given without a host (owner/name or
// group/subgroup/project), dropping any surrounding "/" and trailing ".git".
func ParseBare(s string) (string, error) {
	path := strings.TrimSuffix(strings.Trim(strings.TrimSpace(s), "/"), ".git")
	if !validPath(path) {
		return "", fmt.Errorf("%w: %q is not owner/name or the URL of a repository", ErrInvalid, strings.TrimSpace(s))
	}

	return path, nil
}

// ForHost combines a host and a repository path (as ParseBare returns it) and
// checks that the path is valid on that host.
func ForHost(host, path string) (Repo, error) {
	host = strings.ToLower(strings.TrimSpace(host))
	path = strings.TrimSuffix(strings.Trim(strings.TrimSpace(path), "/"), ".git")

	if !ValidHost(host) || !validPath(path) {
		return Repo{}, fmt.Errorf("%w: %q is not owner/name or the URL of a repository", ErrInvalid, path)
	}

	if host == GitHubHost && strings.Count(path, "/") != 1 {
		return Repo{}, fmt.Errorf("%w: a GitHub repository is owner/name, not %q", ErrInvalid, path)
	}

	return Repo{Host: host, Path: path}, nil
}

// Parse reads a repository as the owner or a coordinator gives it: owner/name
// (GitHub, as before hosts existed), an https URL, or git's user@host:path
// form. A trailing ".git" and "/" are dropped. It does not say whether the
// host is known.
func Parse(s string) (Repo, error) {
	s = strings.TrimSpace(s)

	var host, path string

	switch m := scpPattern.FindStringSubmatch(s); {
	case strings.Contains(s, "://"):
		u, err := url.Parse(s)
		if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return Repo{}, fmt.Errorf("%w: %q is not an https URL of a repository", ErrInvalid, s)
		}

		host, path = strings.ToLower(u.Host), u.Path
	case m != nil:
		host, path = strings.ToLower(m[1]), m[2]
	default:
		host, path = GitHubHost, s
	}

	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	r := Repo{Host: host, Path: path}

	if !ValidHost(host) || !validPath(path) {
		return Repo{}, fmt.Errorf("%w: %q is not owner/name or the URL of a repository", ErrInvalid, s)
	}

	if host == GitHubHost && strings.Count(path, "/") != 1 {
		return Repo{}, fmt.Errorf("%w: a GitHub repository is owner/name, not %q", ErrInvalid, path)
	}

	return r, nil
}

// validPath reports whether p is two or more names that can be part of a
// repository's path. A name never starts with a dash or a dot, so a path can
// not be read as an option or climb out of a directory.
func validPath(p string) bool {
	segments := strings.Split(p, "/")
	if len(segments) < 2 {
		return false
	}

	for _, seg := range segments {
		if !segmentPattern.MatchString(seg) || strings.HasSuffix(seg, ".") {
			return false
		}
	}

	return true
}

// KnownKind is the kind of a host everyone knows; other hosts are declared by
// the owner.
func KnownKind(host string) (Kind, bool) {
	switch host {
	case GitHubHost:
		return GitHub, true
	case GitLabHost:
		return GitLab, true
	default:
		return "", false
	}
}

// ValidKind reports whether k is a kind of host.
func ValidKind(k Kind) bool { return k == GitHub || k == GitLab }

// Adapter is what differs between kinds of host.
type Adapter interface {
	// CloneURL is where git fetches the repository from.
	CloneURL(r Repo) string
	// OpenCommand is the command a worker runs to open the pull request of
	// branch into base, without its title and body.
	OpenCommand(base, branch string) string
	// OpenForkCommand is the command a worker in a fork worktree runs to open a
	// pull request from forkPath's branch into upstream's base (issue #2376).
	OpenForkCommand(upstream Repo, forkPath, base, branch string) string
	// ReadyCommand is the command a worker runs to mark a draft pull request
	// ready for review once finished and local checks pass (issue #2830).
	ReadyCommand() string
	// ListCommand is the command a worker runs to list open pull requests of
	// branch; when fork is true, it targets upstream instead of the fork origin.
	ListCommand(upstream Repo, fork bool, branch string) string
	// RequestURL is the page of the repository's pull request number n.
	RequestURL(r Repo, n int) string
	// AutoMerge is how a worker has the host merge the pull request of
	// repository r into base by itself once its required checks pass (issue
	// #714): what it checks first, read-only, and the commands it runs.
	AutoMerge(r Repo, base string) AutoMerge
	// Env is the environment that lets git and the host's CLI act on host
	// with token: nothing is written to disk, and nothing is in a command's
	// arguments. It is empty for an empty token.
	Env(host, token string) []string
	// userURL is where the account a token belongs to is read on host
	// (identity.go); ErrNoIdentity when the host gives no identity.
	userURL(host string) (string, error)
	// identity reads that account, as git names it, from host's answer.
	identity(host string, body []byte) (Identity, error)
	// splitRequest reads the repository's path and the pull request's
	// number from the path of a request's URL.
	splitRequest(path string) (repo string, n int, ok bool)
}

// For returns the Adapter of a kind; ok is false for an unknown kind.
func For(k Kind) (Adapter, bool) {
	switch k {
	case GitHub:
		return github{}, true
	case GitLab:
		return gitlab{}, true
	default:
		return nil, false
	}
}

// AutoMerge is what a worker reads and runs to have the host merge its pull
// request by itself (issue #714). In the commands, <url> is the pull
// request's URL, <iid> its number on GitLab, and <sha> the commit the worker
// pushed.
//
// gh and glab merge at once, without waiting for any check, when the host
// says the request can be merged now: gh on CLEAN, HAS_HOOKS and UNSTABLE
// (cli/cli pkg/cmd/pr/merge/merge.go:593, 826-832), glab when the merge
// request has no pipeline yet (gitlab-org/cli mr_merge.go:223-230). So every
// Ready check must hold before Enable is run, as Kodiak and bors refuse to
// work without required checks (evaluation.py:718-723; bors_toml.ex:157-158).
type AutoMerge struct {
	// Ready are the repository's settings without which auto-merge would
	// not wait for the checks.
	Ready []ReadyCheck
	// View reads the request's state; Draft and Conflict say how it shows a
	// draft and a conflict.
	View, Draft, Conflict string
	// Before is a condition on the request before Enable, empty when there
	// is none.
	Before string
	// Enable turns auto-merge on, pinned to the commit pushed.
	Enable string
	// Method says when another merge method than Enable's is used, empty
	// when there is no choice.
	Method string
	// Watch waits for the required checks; Merged says whether it merged.
	Watch, Merged string
}

// ReadyCheck is one read-only check: the commands, what they must show, and
// what the repository lacks when they do not, as the worker says it.
type ReadyCheck struct {
	Commands []string
	Shows    string
	Lacks    string
}

type github struct{}

func (github) CloneURL(r Repo) string { return "https://" + r.Host + "/" + r.Path + ".git" }

// gh does not find the branch's remote in a worktree of the node's mirror, so
// --head names it (found with the first real Task, issue #79). Workers open
// pull requests as drafts and mark them ready once local checks pass (#2830).
func (github) OpenCommand(base, branch string) string {
	return "gh pr create --draft --base " + shellWord(base) + " --head " + shellWord(branch)
}

func (github) OpenForkCommand(upstream Repo, forkPath, base, branch string) string {
	head := branch
	if owner, _, ok := strings.Cut(forkPath, "/"); ok && owner != "" {
		head = owner + ":" + branch
	}

	return "gh pr create --draft -R " + shellWord(ghRepoSpec(upstream)) +
		" --base " + shellWord(base) + " --head " + shellWord(head)
}

func (github) ReadyCommand() string { return "gh pr ready <url>" }

func (github) ListCommand(upstream Repo, fork bool, branch string) string {
	if fork && upstream.Path != "" {
		return "gh pr list -R " + shellWord(ghRepoSpec(upstream)) +
			" --head " + shellWord(branch) + " --state open"
	}

	return "gh pr list --head " + shellWord(branch) + " --state open"
}

func ghRepoSpec(r Repo) string {
	if r.Host != "" && !strings.EqualFold(r.Host, GitHubHost) {
		return r.Host + "/" + r.Path
	}

	return r.Path
}

var plainShellWord = regexp.MustCompile(`^[a-zA-Z0-9_./:-]+$`)

func shellWord(value string) string {
	if plainShellWord.MatchString(value) {
		return value
	}

	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func (github) RequestURL(r Repo, n int) string {
	return "https://" + r.Host + "/" + r.Path + "/pull/" + strconv.Itoa(n)
}

// AutoMerge on GitHub needs "Allow auto-merge" (allow_auto_merge, read as
// Renovate does, platform/github/index.ts:1957-1963) and a required status
// check on the base branch, from a ruleset or from branch protection, both
// read as Kodiak reads them (evaluation.py:513-528). The merge is a merge
// commit, as t3code's (GitHubPullRequestApi.ts:2841) and GitHub's Dependabot
// workflow (fetch-metadata README.md:167-170), pinned to the pushed commit
// with --match-head-commit (merge.go:184).
//
// Every check names the host with --hostname: without a token the worker's
// gh has no GH_HOST (Env), and `gh api` would read github.com's repository
// of the same path. The request's own commands take its URL, which holds the
// host.
func (github) AutoMerge(r Repo, base string) AutoMerge {
	api := "gh api --hostname " + r.Host + " repos/" + r.Path

	return AutoMerge{
		Ready: []ReadyCheck{
			{
				Commands: []string{api + " --jq .allow_auto_merge"},
				Shows:    "prints true",
				Lacks:    "auto-merge is off in the repository's settings",
			},
			{
				Commands: []string{
					api + shellWord("/rules/branches/"+base),
					api + shellWord("/branches/"+base+"/protection/required_status_checks"),
				},
				Shows: "the first lists a rule of type required_status_checks, or the second lists a check " +
					"(a 404 means none)",
				Lacks: "no required check on " + base,
			},
		},
		View:     "gh pr view <url> --json isDraft,mergeStateStatus",
		Draft:    "isDraft is true",
		Conflict: "mergeStateStatus is DIRTY",
		Enable:   "gh pr merge <url> --auto --merge --match-head-commit <sha>",
		Method:   "use --squash or --rebase in place of --merge only when the repository allows only that",
		Watch:    "gh pr checks <url> --required --watch --interval 60",
		Merged:   "gh pr view <url> --json state,mergedAt",
	}
}

// Env gives gh its token (GH_TOKEN on github.com, GH_ENTERPRISE_TOKEN with
// GH_HOST elsewhere, as `gh help environment` says) and git the same token
// over HTTPS, as the user x-access-token.
func (github) Env(host, token string) []string {
	if token == "" {
		return nil
	}

	env := gitAuth(host, "x-access-token", token)
	if host == GitHubHost {
		return append(env, "GH_TOKEN="+token)
	}

	return append(env, "GH_ENTERPRISE_TOKEN="+token, "GH_HOST="+host)
}

var githubRequest = regexp.MustCompile(`^(.+)/pull/([0-9]+)(/.*)?$`)

func (github) splitRequest(path string) (string, int, bool) { return split(githubRequest, path) }

type gitlab struct{}

func (gitlab) CloneURL(r Repo) string { return "https://" + r.Host + "/" + r.Path + ".git" }

func (gitlab) OpenCommand(base, branch string) string {
	return "glab mr create --draft --target-branch " + shellWord(base) + " --source-branch " + shellWord(branch) + " --yes"
}

func (gitlab) OpenForkCommand(upstream Repo, _, base, branch string) string {
	return "glab mr create --draft --target-project " + shellWord(upstream.Path) +
		" --target-branch " + shellWord(base) + " --source-branch " + shellWord(branch) + " --yes"
}

func (gitlab) ReadyCommand() string { return "glab mr update <iid> --ready" }

func (gitlab) ListCommand(upstream Repo, fork bool, branch string) string {
	if fork && upstream.Path != "" {
		return "glab mr list -R " + shellWord(glabRepoSpec(upstream)) +
			" --source-branch " + shellWord(branch)
	}

	return "glab mr list --source-branch " + shellWord(branch)
}

func glabRepoSpec(r Repo) string {
	if r.Host != "" && !strings.EqualFold(r.Host, GitLabHost) {
		return r.Host + "/" + r.Path
	}

	return r.Path
}

func (gitlab) RequestURL(r Repo, n int) string {
	return "https://" + r.Host + "/" + r.Path + "/-/merge_requests/" + strconv.Itoa(n)
}

// AutoMerge on GitLab needs "Pipelines must succeed"
// (only_allow_merge_if_pipeline_succeeds) and a pipeline on the merge
// request: glab sends auto_merge only when there is one, and merges at once
// otherwise (mr_merge.go:223-230, 286-289), so the worker waits once for it:
// one bounded wait, as a glab wait for a merge request pipeline was not found
// in mr_merge.go (the rest of glab was not read). Renovate polls instead
// (platform/gitlab/index.ts:641-700), which the worker rule on waiting forbids.
// Enable is t3code's
// (GitLabPullRequestCli.ts:1018-1023), pinned with --sha (mr_merge.go:91).
// Not tried on a live GitLab project.
func (gitlab) AutoMerge(r Repo, _ string) AutoMerge {
	return AutoMerge{
		Ready: []ReadyCheck{{
			Commands: []string{"glab api projects/" + url.PathEscape(r.Path)},
			Shows:    "has only_allow_merge_if_pipeline_succeeds: true",
			Lacks:    "\"Pipelines must succeed\" is off in the project's settings",
		}},
		View:     "glab mr view <iid> --output json",
		Draft:    "draft is true",
		Conflict: "has_conflicts is true",
		Before: "its pipeline is not null; if it is null, wait once with `sleep 60` and read it one more time, " +
			"never in a loop; if it is still null, do not enable auto-merge: finish and say the merge request " +
			"has no pipeline",
		Enable: "glab mr merge <iid> --auto-merge --yes --sha <sha>",
		Watch:  "glab ci status --live --branch <branch>",
		Merged: "glab mr view <iid> --output json",
	}
}

// Env gives glab its token and host (GITLAB_TOKEN, GITLAB_HOST) and git the
// same token over HTTPS, as the user oauth2.
func (gitlab) Env(host, token string) []string {
	if token == "" {
		return nil
	}

	return append(gitAuth(host, gitlabUser, token), "GITLAB_TOKEN="+token, "GITLAB_HOST="+host)
}

var gitlabRequest = regexp.MustCompile(`^(.+)/-/merge_requests/([0-9]+)(/.*)?$`)

func (gitlab) splitRequest(path string) (string, int, bool) { return split(gitlabRequest, path) }

// gitAuth makes git send user and token to host and to no other, through
// configuration given in the environment (GIT_CONFIG_COUNT, git 2.31): an
// http.<url>.extraheader for https://host/ only.
func gitAuth(host, user, token string) []string {
	return []string{
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http.https://" + host + "/.extraheader",
		"GIT_CONFIG_VALUE_0=Authorization: Basic " + basicAuth(user, token),
	}
}

func basicAuth(user, token string) string {
	return base64.StdEncoding.EncodeToString([]byte(user + ":" + token))
}

// gitlabUser is whom git names beside a GitLab token.
const gitlabUser = "oauth2"

// GitLabBasicAuth is token as the header git sends to GitLab carries it, for hiding it (gitlab.Env).
func GitLabBasicAuth(token string) string { return basicAuth(gitlabUser, token) }

func split(re *regexp.Regexp, path string) (string, int, bool) {
	m := re.FindStringSubmatch(strings.Trim(path, "/"))
	if m == nil {
		return "", 0, false
	}

	n, err := strconv.Atoi(m[2])
	if err != nil || n <= 0 {
		return "", 0, false
	}

	return m[1], n, true
}

// Request is a pull request named by a worker's evidence.
type Request struct {
	Repo   Repo
	Number int
}

var shortRequest = regexp.MustCompile(`^([A-Za-z0-9_][A-Za-z0-9._-]*/[A-Za-z0-9_][A-Za-z0-9._-]*)#([0-9]+)$`)

// ParseRequest reads a pull request from a worker's evidence: its https URL
// on a host of the given kind, or owner/name#N, which workers reported before
// hosts existed and which means github.com. kindOf says the kind of a host,
// and false for a host that is not known.
func ParseRequest(ref string, kindOf func(host string) (Kind, bool)) (Request, bool) {
	ref = strings.TrimSpace(ref)

	if m := shortRequest.FindStringSubmatch(ref); m != nil {
		n, err := strconv.Atoi(m[2])

		return Request{Repo: Repo{Host: GitHubHost, Path: m[1]}, Number: n}, err == nil && n > 0
	}

	u, err := url.Parse(ref)
	if err != nil || u.Scheme != "https" || u.User != nil {
		return Request{}, false
	}

	host := strings.ToLower(u.Host)

	kind, ok := kindOf(host)
	if !ok {
		return Request{}, false
	}

	adapter, ok := For(kind)
	if !ok {
		return Request{}, false
	}

	path, n, ok := adapter.splitRequest(u.Path)
	if !ok || !validPath(path) {
		return Request{}, false
	}

	return Request{Repo: Repo{Host: host, Path: path}, Number: n}, true
}

// ParseHostKeys reads an SSH host's public keys as the owner pastes them:
// what `ssh-keyscan -p <port> <host>` prints ("<host> <type> <base64>" a
// line, comments starting with #), or "<type> <base64>" lines. It returns
// them as "<type> <base64>" lines, each checked to be a key ssh reads, and
// refuses none at all: a host is trusted under keys the owner confirmed,
// never on first use (issue #625).
func ParseHostKeys(s string) (string, error) {
	var keys []string

	for line := range strings.SplitSeq(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		key, err := hostKeyOf(strings.Fields(line))
		if err != nil {
			return "", fmt.Errorf("%w: %q is not an SSH host key", ErrInvalid, line)
		}

		keys = append(keys, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))))
	}

	if len(keys) == 0 {
		return "", fmt.Errorf("%w: an SSH address needs the host's key", ErrInvalid)
	}

	return strings.Join(keys, "\n"), nil
}

// hostKeyOf reads "<type> <base64>" from a line's fields, after ssh-keyscan's
// host when the line has one: the node does not need it, as it trusts the keys
// for this repository's address only.
func hostKeyOf(fields []string) (ssh.PublicKey, error) {
	var err error

	for _, from := range []int{0, 1} {
		if len(fields) < from+2 {
			break
		}

		var key ssh.PublicKey
		if key, _, _, _, err = ssh.ParseAuthorizedKey([]byte(fields[from] + " " + fields[from+1])); err == nil {
			return key, nil
		}
	}

	return nil, errors.New("not a key")
}

// HostKeyFingerprints are the SHA256 fingerprints of keys as ParseHostKeys
// returns them, as ssh prints them, for the owner to check against the
// host's own.
func HostKeyFingerprints(keys string) []string {
	var out []string

	for line := range strings.SplitSeq(keys, "\n") {
		if key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line)); err == nil {
			out = append(out, key.Type()+" "+ssh.FingerprintSHA256(key))
		}
	}

	return out
}

// userPattern is the user an SSH address logs in as: git on GitHub and GitLab.
var userPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)

// ValidSSHURL reports whether s is an address git can clone a repository
// from over SSH (issue #625): ssh://user@host[:port]/path, or git's
// user@host:path form, as a host shows it under "Clone with SSH". The host
// and the path follow Parse's rules, so nothing in it can be read by ssh or
// git as an option.
func ValidSSHURL(s string) bool {
	var user, host, path string

	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil || u.Scheme != "ssh" || u.User == nil || u.RawQuery != "" || u.Fragment != "" {
			return false
		}

		if _, hasPassword := u.User.Password(); hasPassword {
			return false
		}

		user, host, path = u.User.Username(), u.Host, u.Path
	} else {
		var ok bool

		if user, host, ok = strings.Cut(s, "@"); !ok {
			return false
		}

		if host, path, ok = strings.Cut(host, ":"); !ok {
			return false
		}
	}

	return userPattern.MatchString(user) && ValidHost(host) &&
		validPath(strings.TrimSuffix(strings.Trim(path, "/"), ".git"))
}
