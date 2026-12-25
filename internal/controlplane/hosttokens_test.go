package controlplane

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/connproxy"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

const gitlabToken = "glpat-0123456789abcdef-never-printed"

// tokensWorld is a control plane's database with a vault and the place its
// Connections' tokens are kept; withKey false is a vault that was never set up.
func tokensWorld(t *testing.T, withKey bool) (connections, *orchestration.Service, string) {
	t.Helper()

	path := sqlitetest.Migrated(t, orchestration.Migrate)

	cfg, err := LoadConfig(func(name string) string {
		if name == "HYPOMNEMA_DATABASE_PATH" {
			return path
		}

		return ""
	})
	require.NoError(t, err)

	if withKey {
		cfg = vaultConfig(t, path, "k1", keygen(t, "k1"))
	}

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: path})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	svc := orchestration.New(db, platform.SystemClock{}, platform.NewID)
	secrets := vault.New(db, platform.SystemClock{}, platform.NewID, cfg.VaultKeys, svc.Profiles().ProvidersUsingKeyRef)

	return connections{svc: svc, vault: secrets}, svc, path
}

// tokenOf is the token a Dispatch on host and path is given.
func tokenOf(ctx context.Context, c connections, host, path string) (string, bool) {
	cred, ok := c.Credential(ctx, host, path)

	return cred.Token, ok
}

// Scenario: the owner connects the company's GitLab server with a token,
// replaces it, and disconnects. A Dispatch on that host gets the current
// token; the token is sealed in the database, never in the clear; the host's
// record only names its Connections.
func TestAConnectionsTokenIsKeptInTheVault(t *testing.T) {
	t.Parallel()

	tokens, svc, path := tokensWorld(t, true)
	ctx := t.Context()

	const host = "gitlab.company.example:8443"

	_, err := svc.AddGitHost(ctx, host, githost.GitLab)
	require.NoError(t, err)

	_, ok := tokenOf(ctx, tokens, host, "team/app")
	assert.False(t, ok, "a host starts without a connection")

	require.NoError(t, tokens.Connect(ctx, host, orchestration.DefaultConnection, "  "+gitlabToken+"\n", nil))

	got, ok := tokenOf(ctx, tokens, host, "team/app")
	require.True(t, ok)
	assert.Equal(t, gitlabToken, got, "the token is kept without the spaces around it")

	known, err := svc.GitHostOf(ctx, host)
	require.NoError(t, err)
	assert.Equal(t, []string{"default"}, known.Connections)

	conn, err := svc.ConnectionOf(ctx, host, "default")
	require.NoError(t, err)
	assert.Equal(t, "conn-gitlab-company-example-8443-default", conn.Secret)

	raw, err := os.ReadFile(path) //nolint:gosec // the test's own database
	require.NoError(t, err)
	assert.NotContains(t, string(raw), gitlabToken, "the database holds the token sealed, not in the clear")

	require.NoError(t, tokens.Connect(ctx, host, "default", "glpat-the-second-one", nil))

	got, _ = tokenOf(ctx, tokens, host, "")
	assert.Equal(t, "glpat-the-second-one", got, "a new token replaces the old one, in the same secret")

	// github.com is known without a declaration and takes a connection as well.
	require.NoError(t, tokens.Connect(ctx, githost.GitHubHost, "default", "github_pat_x", nil))

	hosts, err := svc.ListGitHosts(ctx)
	require.NoError(t, err)
	require.Len(t, hosts, 3)
	assert.Equal(t, []bool{true, false, true}, []bool{hosts[0].HasToken(), hosts[1].HasToken(), hosts[2].HasToken()})

	require.NoError(t, tokens.Disconnect(ctx, host, "default"))
	require.NoError(t, tokens.Disconnect(ctx, host, "default"), "disconnecting twice changes nothing")

	_, ok = tokenOf(ctx, tokens, host, "team/app")
	assert.False(t, ok)

	// A token given again after it was taken away is kept as a new secret.
	require.NoError(t, tokens.Connect(ctx, host, "default", gitlabToken, nil))
	require.NoError(t, tokens.RemoveHost(ctx, host), "removing a host removes its connections with it")

	_, err = svc.GitHostOf(ctx, host)
	require.ErrorIs(t, err, orchestration.ErrInvalid)

	_, ok = tokenOf(ctx, tokens, host, "team/app")
	assert.False(t, ok)
}

// Scenario: the owner has two accounts on github.com, his own and his
// company's. Work on a repository registered with one of them uses that one;
// work on another repository of the host gets no token, because nothing is
// guessed between two; once one account is disconnected the other is the
// host's only one and is used everywhere. An account a repository names
// cannot be disconnected.
func TestAHostWithSeveralConnections(t *testing.T) {
	t.Parallel()

	tokens, svc, _ := tokensWorld(t, true)
	ctx := t.Context()

	require.NoError(t, tokens.Connect(ctx, githost.GitHubHost, "personal", "ghp_personal", nil))

	got, ok := tokenOf(ctx, tokens, githost.GitHubHost, "acme/shop")
	require.True(t, ok, "the host's only connection is used for every repository")
	assert.Equal(t, "ghp_personal", got)

	require.NoError(t, tokens.Connect(ctx, githost.GitHubHost, "work", "ghp_work", nil))

	known, err := svc.GitHostOf(ctx, githost.GitHubHost)
	require.NoError(t, err)
	assert.Equal(t, []string{"personal", "work"}, known.Connections, "oldest first")

	_, ok = tokenOf(ctx, tokens, githost.GitHubHost, "acme/shop")
	assert.False(t, ok, "with two connections and none named, none is used")

	_, err = svc.AddRepo(ctx, "shop", "acme/shop", "", "nobody", "", "", nil, nil, nil)
	require.ErrorIs(t, err, orchestration.ErrInvalid, "a repository can only name a connection its host has")

	repo, err := svc.AddRepo(ctx, "shop", "acme/shop", "", "work", "", "", nil, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, "work", repo.Connection)

	got, ok = tokenOf(ctx, tokens, githost.GitHubHost, "acme/shop")
	require.True(t, ok)
	assert.Equal(t, "ghp_work", got, "the repository's connection")

	_, ok = tokenOf(ctx, tokens, githost.GitHubHost, "someone/else")
	assert.False(t, ok, "another repository of the host names none")

	err = tokens.Disconnect(ctx, githost.GitHubHost, "work")
	require.ErrorIs(t, err, orchestration.ErrConflict, "a repository still uses it")

	got, ok = tokenOf(ctx, tokens, githost.GitHubHost, "acme/shop")
	require.True(t, ok, "a refused disconnect leaves the token where it was")
	assert.Equal(t, "ghp_work", got)

	require.NoError(t, tokens.Disconnect(ctx, githost.GitHubHost, "personal"))

	got, ok = tokenOf(ctx, tokens, githost.GitHubHost, "someone/else")
	require.True(t, ok, "one connection left: it is the host's only one")
	assert.Equal(t, "ghp_work", got)
}

// Scenario: what is not a token, a label that is not one, a host that is not
// known, and a vault without a key are each refused, and the error never
// repeats what was given.
func TestATokenThatCannotBeKeptIsRefused(t *testing.T) {
	t.Parallel()

	tokens, _, _ := tokensWorld(t, true)
	ctx := t.Context()

	for name, bad := range map[string]string{
		"nothing":      "  ",
		"two lines":    "glpat-one\nglpat-two",
		"with a space": "Bearer glpat-secret",
		"too long":     strings.Repeat("x", maxTokenBytes+1),
	} {
		err := tokens.Connect(ctx, githost.GitLabHost, "default", bad, nil)
		require.ErrorIs(t, err, orchestration.ErrInvalid, name)
		assert.NotContains(t, err.Error(), "glpat", name)
	}

	for _, label := range []string{"", "Work", "my account", strings.Repeat("a", 32)} {
		err := tokens.Connect(ctx, githost.GitLabHost, label, gitlabToken, nil)
		require.ErrorIs(t, err, orchestration.ErrInvalid, label)
		assert.NotContains(t, err.Error(), gitlabToken)
	}

	err := tokens.Connect(ctx, "unknown.example", "default", gitlabToken, nil)
	require.ErrorIs(t, err, orchestration.ErrInvalid)
	assert.NotContains(t, err.Error(), gitlabToken)

	unset, svc, _ := tokensWorld(t, false)

	err = unset.Connect(ctx, githost.GitLabHost, "default", gitlabToken, nil)
	require.ErrorIs(t, err, orchestration.ErrUnavailable)
	require.ErrorContains(t, err, "HYPOMNEMA_VAULT_KEYS")
	assert.NotContains(t, err.Error(), gitlabToken)

	known, err := svc.GitHostOf(ctx, githost.GitLabHost)
	require.NoError(t, err)
	assert.False(t, known.HasToken(), "a token that could not be kept leaves the host without a connection")
}

// A long host leaves room for the label in a secret's 63 characters.
func TestSecretNameFitsTheVault(t *testing.T) {
	t.Parallel()

	name := secretName(strings.Repeat("very-long-host.", 6)+"example", "work")
	assert.LessOrEqual(t, len(name), 63)
	assert.True(t, strings.HasPrefix(name, "conn-very-long-host-"))
	assert.True(t, strings.HasSuffix(name, "-work"))
}

// Scenario (review of #2319): a GitLab Connection with a project access token
// can read project A (HTTP 200) and gets HTTP 404 for project B. With
// RepoAccess wired, creating a Run for bare team/project-a resolves to GitLab,
// while creating a Run for bare team/project-b is refused before any Run or
// Dispatch is created.
func TestGitLabProjectAccessTokenRepoCheckOnCreateRun(t *testing.T) {
	t.Parallel()

	tokens, svc, _ := tokensWorld(t, true)
	ctx := t.Context()

	const host = "gitlab.company.example"

	_, err := svc.AddGitHost(ctx, host, githost.GitLab)
	require.NoError(t, err)

	tokens.identities = &gitIdentities{
		logger: slog.New(slog.DiscardHandler),
		ways: &connproxy.Transports{
			Direct: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				user, got, ok := r.BasicAuth()
				if !ok || user != "oauth2" || got != "glpat-proj-a" || r.URL.Host != host {
					return &http.Response{StatusCode: http.StatusUnauthorized, Body: io.NopCloser(strings.NewReader(``))}, nil
				}

				switch r.URL.Path {
				case "/team/project-a.git/info/refs":
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"application/x-git-upload-pack-advertisement"}},
						Body:       io.NopCloser(strings.NewReader("")),
					}, nil
				default:
					return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(``))}, nil
				}
			}),
		},
	}

	require.NoError(t, tokens.Connect(ctx, host, "proj-a", "glpat-proj-a", nil))
	svc.WithRepoAccess(tokens)

	bot, err := svc.PutBot(ctx, orchestration.Bot{
		Name:        "ProjA",
		Connections: orchestration.AllowList{Limited: true, Names: []string{orchestration.Use(host, "proj-a")}},
	})
	require.NoError(t, err)

	okRun, err := svc.CreateRun(ctx, orchestration.NewRun{
		Objective: "work on project A", CreatedBy: "pi", Repo: "team/project-a", Bot: bot.ID,
	})
	require.NoError(t, err)
	assert.Equal(t, host, okRun.RepoHost)
	assert.Equal(t, "team/project-a", okRun.Repo)

	_, err = svc.CreateRun(ctx, orchestration.NewRun{
		Objective: "work on project B", CreatedBy: "pi", Repo: "team/project-b", Bot: bot.ID,
	})
	require.ErrorIs(t, err, orchestration.ErrInvalid)
	assert.Contains(t, err.Error(), host)
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Scenario (review of PR #2327, finding 1): a GitLab Guest PAT on a private
// project gets HTTP 200 from the Projects API but HTTP 403 from git-upload-pack.
// CreateRun must refuse the Run before saving any Run or creating a Dispatch.
func TestGitLabGuestMetadataOnlyTokenIsRefusedOnCreateRun(t *testing.T) {
	t.Parallel()

	tokens, svc, _ := tokensWorld(t, true)
	ctx := t.Context()

	const host = "gitlab.company.example"

	_, err := svc.AddGitHost(ctx, host, githost.GitLab)
	require.NoError(t, err)

	tokens.identities = &gitIdentities{
		logger: slog.New(slog.DiscardHandler),
		ways: &connproxy.Transports{
			Direct: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.EscapedPath() {
				case "/api/v4/projects/team%2Fprivate-app":
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
				case "/team/private-app.git/info/refs":
					return &http.Response{StatusCode: http.StatusForbidden, Body: io.NopCloser(strings.NewReader(``))}, nil
				default:
					return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(``))}, nil
				}
			}),
		},
	}

	require.NoError(t, tokens.Connect(ctx, host, "guest", "glpat-guest", nil))
	svc.WithRepoAccess(tokens)

	bot, err := svc.PutBot(ctx, orchestration.Bot{
		Name:        "GuestBot",
		Connections: orchestration.AllowList{Limited: true, Names: []string{orchestration.Use(host, "guest")}},
	})
	require.NoError(t, err)

	_, err = svc.CreateRun(ctx, orchestration.NewRun{
		Objective: "clone private app", CreatedBy: "pi", Repo: "team/private-app", Bot: bot.ID,
	})
	require.ErrorIs(t, err, orchestration.ErrInvalid)

	runs, err := svc.ListRuns(ctx, orchestration.RunFilter{}, nil, 10)
	require.NoError(t, err)
	assert.Empty(t, runs.Runs, "no Run or Dispatch may be created when git-upload-pack returns 403")
}

// Scenario (review of PR #2327, finding 2): a github.com Connection holds a
// fine-grained PAT restricted to another repository, while the GitHub App is
// installed on the target repository and mints tokens for it. CreateRun must
// accept the repository (both bare and explicit URL) because workers use the
// GitHub App token. Also covers an unlimited Run when only a GitLab Connection
// exists alongside the GitHub App.
func TestGitHubAppCoveredRepoSucceedsWhenPATCannotReadIt(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	w := newAppWorld(t)

	const targetRepo = "o/app-covered"

	w.gh.Repositories = append(w.gh.Repositories, targetRepo)
	resp, body := w.register()
	require.Equal(t, http.StatusSeeOther, resp.StatusCode, body)
	w.install()

	tok, covered, err := w.app.TokenFor(ctx, githost.GitHubHost, targetRepo)
	require.NoError(t, err)
	require.True(t, covered)
	require.NotEmpty(t, tok.Value)

	tokens := connections{
		svc:   w.svc,
		vault: w.vault,
		app:   w.app,
		identities: &gitIdentities{
			logger: slog.New(slog.DiscardHandler),
			ways: &connproxy.Transports{
				Direct: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
					// Fine-grained PAT is restricted to other/repo only.
					if strings.Contains(r.URL.Path, "other/repo") {
						return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
					}

					return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(``))}, nil
				}),
			},
		},
	}

	require.NoError(t, tokens.Connect(ctx, githost.GitHubHost, orchestration.DefaultConnection, "github_pat_other", nil))
	w.svc.WithRepoAccess(tokens)

	run, err := w.svc.CreateRun(ctx, orchestration.NewRun{
		Objective: "work via app", CreatedBy: "pi", Repo: targetRepo,
	})
	require.NoError(t, err)
	assert.Equal(t, githost.GitHubHost, run.RepoHost)
	assert.Equal(t, targetRepo, run.Repo)

	explicitRun, err := w.svc.CreateRun(ctx, orchestration.NewRun{
		Objective: "work via app explicit url", CreatedBy: "pi",
		Repo: "https://github.com/" + targetRepo,
	})
	require.NoError(t, err)
	assert.Equal(t, githost.GitHubHost, explicitRun.RepoHost)
	assert.Equal(t, targetRepo, explicitRun.Repo)

	// Disconnecting the github.com PAT and adding a GitLab Connection must still
	// allow an unlimited Run on a repo covered by the GitHub App.
	require.NoError(t, tokens.Disconnect(ctx, githost.GitHubHost, orchestration.DefaultConnection))

	const glHost = "gitlab.company.example"

	_, err = w.svc.AddGitHost(ctx, glHost, githost.GitLab)
	require.NoError(t, err)
	require.NoError(t, tokens.Connect(ctx, glHost, "default", "glpat-only", nil))

	appOnlyRun, err := w.svc.CreateRun(ctx, orchestration.NewRun{
		Objective: "work via app without github PAT", CreatedBy: "pi", Repo: targetRepo,
	})
	require.NoError(t, err)
	assert.Equal(t, githost.GitHubHost, appOnlyRun.RepoHost)
	assert.Equal(t, targetRepo, appOnlyRun.Repo)
}

// Scenario (review of PR #2327, round 3 P1): a Bot with the default Connection
// list and --github-repos default=o/allowed must stay limited to o/allowed even
// when the owner's GitHub App is also installed on o/app-covered. Creating a
// Run for o/app-covered (bare or explicit URL) must be refused with no Run,
// Dispatch, or App token minted.
func TestGitHubAppRespectsBotRepositoryScope(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	w := newAppWorld(t)

	const (
		allowedRepo = "o/allowed"
		outsideRepo = "o/app-covered"
	)

	w.gh.Repositories = append(w.gh.Repositories, allowedRepo, outsideRepo)
	resp, body := w.register()
	require.Equal(t, http.StatusSeeOther, resp.StatusCode, body)
	w.install()

	tokens := connections{
		svc:   w.svc,
		vault: w.vault,
		app:   w.app,
		identities: &gitIdentities{
			logger: slog.New(slog.DiscardHandler),
			ways: &connproxy.Transports{
				Direct: roundTripperFunc(func(_ *http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(``))}, nil
				}),
			},
		},
	}

	require.NoError(t, tokens.Connect(ctx, githost.GitHubHost, orchestration.DefaultConnection, "github_pat_scoped", nil))
	w.svc.WithRepoAccess(tokens)

	bot, err := w.svc.PutBot(ctx, orchestration.Bot{
		Name: "Scoped",
		Scopes: map[string]orchestration.ConnectionScope{
			orchestration.Use(githost.GitHubHost, orchestration.DefaultConnection): {
				Repositories: []string{allowedRepo},
			},
		},
	})
	require.NoError(t, err)

	tokensBefore := len(w.gh.TokenBodies())

	_, err = w.svc.CreateRun(ctx, orchestration.NewRun{
		Objective: "outside scope bare", CreatedBy: "pi", Repo: outsideRepo, Bot: bot.ID,
	})
	require.ErrorIs(t, err, orchestration.ErrInvalid)

	_, err = w.svc.CreateRun(ctx, orchestration.NewRun{
		Objective: "outside scope explicit url", CreatedBy: "pi",
		Repo: "https://github.com/" + outsideRepo, Bot: bot.ID,
	})
	require.ErrorIs(t, err, orchestration.ErrInvalid)

	runs, err := w.svc.ListRuns(ctx, orchestration.RunFilter{}, nil, 10)
	require.NoError(t, err)
	assert.Empty(t, runs.Runs, "no Run or Dispatch may be created for a repository outside the Bot's --github-repos scope")
	assert.Len(t, w.gh.TokenBodies(), tokensBefore,
		"no GitHub App token may be minted for a repository outside the Bot's --github-repos scope")

	// The repository inside the Bot's --github-repos scope still succeeds via the App.
	allowedRun, err := w.svc.CreateRun(ctx, orchestration.NewRun{
		Objective: "inside scope", CreatedBy: "pi", Repo: allowedRepo, Bot: bot.ID,
	})
	require.NoError(t, err)
	assert.Equal(t, githost.GitHubHost, allowedRun.RepoHost)
	assert.Equal(t, allowedRepo, allowedRun.Repo)
}

// Scenario (issue #2356): a Bot with a --github-repos scope when the owner has
// only the GitHub App and no github.com Connection is refused with clear
// guidance (add a github.com Connection or drop the scope) without creating a
// Run or minting an App token. Dropping the scope lets the App fallback run.
func TestGitHubScopeWithoutConnectionRefusesEvenWithAppInstalled(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	w := newAppWorld(t)

	const (
		allowedRepo = "o/allowed"
		outsideRepo = "o/outside"
	)

	w.gh.Repositories = append(w.gh.Repositories, allowedRepo, outsideRepo)
	resp, body := w.register()
	require.Equal(t, http.StatusSeeOther, resp.StatusCode, body)
	w.install()

	tokens := connections{
		svc:   w.svc,
		vault: w.vault,
		app:   w.app,
	}

	require.NoError(t, tokens.Connect(ctx, githost.GitHubHost, orchestration.DefaultConnection, "github_pat_temp", nil))
	w.svc.WithRepoAccess(tokens)

	bot, err := w.svc.PutBot(ctx, orchestration.Bot{
		Name: "Scoped",
		Scopes: map[string]orchestration.ConnectionScope{
			orchestration.Use(githost.GitHubHost, orchestration.DefaultConnection): {
				Repositories: []string{allowedRepo},
			},
		},
	})
	require.NoError(t, err)

	// Remove the github.com Connection, leaving only the GitHub App and the Bot's scope.
	require.NoError(t, tokens.Disconnect(ctx, githost.GitHubHost, orchestration.DefaultConnection))

	tokensBefore := len(w.gh.TokenBodies())

	for _, repo := range []string{allowedRepo, "https://github.com/" + allowedRepo, "https://github.com/" + outsideRepo} {
		_, err = w.svc.CreateRun(ctx, orchestration.NewRun{
			Objective: "refused without connection", CreatedBy: "pi", Repo: repo, Bot: bot.ID,
		})
		require.ErrorIs(t, err, orchestration.ErrInvalid, repo)
		assert.Contains(t, err.Error(), "no github.com connection", repo)
		assert.Contains(t, err.Error(), "hypomnema bots set Scoped --github-repos default=all", repo)
	}

	runs, err := w.svc.ListRuns(ctx, orchestration.RunFilter{}, nil, 10)
	require.NoError(t, err)
	assert.Empty(t, runs.Runs)
	assert.Len(t, w.gh.TokenBodies(), tokensBefore, "no GitHub App token may be minted while the scope has no connection")

	// Dropping the scope allows the GitHub App fallback to serve in-App repos again.
	bot.Scopes = nil
	_, err = w.svc.PutBot(ctx, bot)
	require.NoError(t, err)

	run, err := w.svc.CreateRun(ctx, orchestration.NewRun{
		Objective: "app fallback after dropping scope", CreatedBy: "pi", Repo: allowedRepo, Bot: bot.ID,
	})
	require.NoError(t, err)
	assert.Equal(t, githost.GitHubHost, run.RepoHost)
	assert.Equal(t, allowedRepo, run.Repo)
}
