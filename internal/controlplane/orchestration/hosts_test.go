package orchestration

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

func (w *world) runOn(repo, base string) (Run, error) {
	return w.s.CreateRun(w.t.Context(), NewRun{Objective: "ship it", CreatedBy: "owner", Repo: repo, Base: base})
}

// Scenario: the owner works on GitHub, on GitLab.com and on the company's own
// GitLab server. GitHub and GitLab.com work at once; the company's server
// works once the owner has declared it, and until then a Run on it is refused
// with the command that declares it.
func TestARunIsOnAKnownGitHost(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	old, err := w.runOn("kl3inIT/hypomnema", "")
	require.NoError(t, err)
	assert.Equal(t, [3]string{"github.com", "kl3inIT/hypomnema", DefaultBase}, [3]string{old.RepoHost, old.Repo, old.Base})

	cloud, err := w.runOn("https://gitlab.com/group/sub/project.git", "develop")
	require.NoError(t, err)
	assert.Equal(t, [3]string{"gitlab.com", "group/sub/project", "develop"},
		[3]string{cloud.RepoHost, cloud.Repo, cloud.Base})

	_, err = w.runOn("https://gitlab.company.example/team/app", "")
	require.ErrorIs(t, err, ErrInvalid)
	require.ErrorContains(t, err, "hypomnema hosts add gitlab.company.example --kind gitlab")

	declared, err := w.s.AddGitHost(ctx, "gitlab.company.example", githost.GitLab)
	require.NoError(t, err)
	assert.Equal(t, GitHost{Host: "gitlab.company.example", Kind: githost.GitLab, CreatedAt: declared.CreatedAt}, declared)

	own, err := w.runOn("git@gitlab.company.example:team/app.git", "")
	require.NoError(t, err)
	assert.Equal(t, [2]string{"gitlab.company.example", "team/app"}, [2]string{own.RepoHost, own.Repo})

	none, err := w.s.CreateRun(ctx, NewRun{Objective: "read my mail", CreatedBy: "owner"})
	require.NoError(t, err)
	assert.Empty(t, none.RepoHost, "a Run without a repository is on no host")

	hosts, err := w.s.ListGitHosts(ctx)
	require.NoError(t, err)
	require.Len(t, hosts, 3)
	assert.Equal(t, []string{"github.com", "gitlab.com", "gitlab.company.example"},
		[]string{hosts[0].Host, hosts[1].Host, hosts[2].Host})
	assert.True(t, hosts[0].Known)
	assert.False(t, hosts[2].Known)

	for name, bad := range map[string]func() error{
		"a host that is not a name":      func() error { _, err := w.s.AddGitHost(ctx, "https://x/y", githost.GitLab); return err },
		"a kind that is not known":       func() error { _, err := w.s.AddGitHost(ctx, "git.company.example", "bitbucket"); return err },
		"github.com declared as GitLab":  func() error { _, err := w.s.AddGitHost(ctx, "github.com", githost.GitLab); return err },
		"a repository that is not one":   func() error { _, err := w.runOn("not a repository", ""); return err },
		"a repository with a credential": func() error { _, err := w.runOn("https://me:secret@gitlab.com/g/p", ""); return err },
	} {
		require.ErrorIs(t, bad(), ErrInvalid, name)
	}
}

// Scenario: a host in use is not forgotten by accident: not while an open Run
// or a registered repository is on it. Afterwards it is, and a Run on it is
// refused again.
func TestAHostInUseIsNotForgotten(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	_, err := w.s.AddGitHost(ctx, "gitlab.company.example", githost.GitLab)
	require.NoError(t, err)

	run, err := w.runOn("https://gitlab.company.example/team/app", "")
	require.NoError(t, err)

	_, err = w.s.AddRepo(ctx, "app", "https://gitlab.company.example/team/app", "develop", "", "", "", nil, nil, nil)
	require.NoError(t, err)

	require.ErrorIs(t, w.s.RemoveGitHost(ctx, "gitlab.company.example"), ErrConflict)

	require.NoError(t, w.s.CancelRun(ctx, run.ID, AddressOwner))
	require.ErrorIs(t, w.s.RemoveGitHost(ctx, "gitlab.company.example"), ErrConflict, "a repository is still registered")

	require.NoError(t, w.s.RemoveRepo(ctx, "app"))
	require.NoError(t, w.s.RemoveGitHost(ctx, "gitlab.company.example"))
	require.ErrorIs(t, w.s.RemoveGitHost(ctx, "gitlab.company.example"), ErrNotFound)

	_, err = w.runOn("https://gitlab.company.example/team/app", "")
	require.ErrorIs(t, err, ErrInvalid)
}

// Scenario: the owner registers the repositories worked on most under short
// names. A Run names one and gets its host, its path and its base branch; the
// Run's own base wins; a name that is not registered is read as before.
func TestARunNamesARegisteredRepository(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	_, err := w.s.AddRepo(ctx, "api", "https://gitlab.company.example/team/platform/api", "develop", "", "", "",
		nil, nil, nil)
	require.ErrorIs(t, err, ErrInvalid, "a repository on a host that is not known")

	_, err = w.s.AddGitHost(ctx, "gitlab.company.example", githost.GitLab)
	require.NoError(t, err)

	api, err := w.s.AddRepo(ctx, "api", "https://gitlab.company.example/team/platform/api", "develop", "", "", "",
		nil, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, [4]string{"api", "gitlab.company.example", "team/platform/api", "develop"},
		[4]string{api.Name, api.Host, api.Path, api.Base})

	_, err = w.s.AddRepo(ctx, "hypomnema", "kl3inIT/hypomnema", "", "", "", "", nil, nil, nil)
	require.NoError(t, err)

	run, err := w.runOn("api", "")
	require.NoError(t, err)
	assert.Equal(t, [3]string{"gitlab.company.example", "team/platform/api", "develop"},
		[3]string{run.RepoHost, run.Repo, run.Base})

	hot, err := w.runOn("api", "hotfix")
	require.NoError(t, err)
	assert.Equal(t, "hotfix", hot.Base)

	gh, err := w.runOn("hypomnema", "")
	require.NoError(t, err)
	assert.Equal(t, [3]string{"github.com", "kl3inIT/hypomnema", DefaultBase}, [3]string{gh.RepoHost, gh.Repo, gh.Base})

	_, err = w.runOn("unregistered", "")
	require.ErrorIs(t, err, ErrInvalid)
	require.ErrorContains(t, err, "hypomnema repos add")

	repos, err := w.s.ListRepos(ctx)
	require.NoError(t, err)
	assert.Len(t, repos, 2)

	_, err = w.s.AddRepo(ctx, "Not A Name", "kl3inIT/hypomnema", "", "", "", "", nil, nil, nil)
	require.ErrorIs(t, err, ErrInvalid)
	require.ErrorIs(t, w.s.RemoveRepo(ctx, "missing"), ErrNotFound)
}

// Scenario: a node is offered a Task of a Run on the company's GitLab server.
// The offer names the host and its kind, so the node clones from there and
// tells the worker to open its request with GitLab's tool.
func TestAnOfferNamesTheHostAndItsKind(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	_, err := w.s.AddGitHost(ctx, "gitlab.company.example", githost.GitLab)
	require.NoError(t, err)

	run, err := w.runOn("https://gitlab.company.example/team/app", "develop")
	require.NoError(t, err)

	tasks, err := w.s.CreateTasks(ctx, run.ID, []NewTask{{Ref: "a", Profile: "implementer", Spec: "a"}})
	require.NoError(t, err)

	w.dispatch(tasks[0].ID)

	pending, err := w.s.NodePending(ctx, w.node.ID)
	require.NoError(t, err)
	require.Len(t, pending.Offers, 1)

	o := pending.Offers[0]
	assert.Equal(t, [4]string{"gitlab.company.example", "gitlab", "team/app", "develop"},
		[4]string{o.RepoHost, o.RepoKind, o.Repo, o.Base})
	assert.Empty(t, o.RepoSSHURL, "a repository not registered with an SSH address is cloned over HTTPS")
}

const hostKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIB8TL1wZn5vEveB+nHTVCX490uF9kH8g6jcBT6BgFep8"

// Scenario: the company's GitLab cuts a large clone over HTTPS, so the owner
// registers the repository with its SSH address and the host's key, pasted as
// ssh-keyscan prints it (issue #625). The offer of a Task of a Run on it
// carries the address, and so does the repository's record with the key; the
// Dispatch is one whose worker may have the SSH key, and the host's. Registered
// again without the address, the repository is cloned over HTTPS again. An
// address that is not one, an address without the host's key (never trusted
// on first use) and a key without an address are refused.
func TestARepositoryRegisteredWithAnSSHAddressIsClonedFromIt(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	const sshURL = "ssh://git@167.254.68.172:222/mobility/platform.git"

	_, err := w.s.AddGitHost(ctx, "gitlab.company.example", githost.GitLab)
	require.NoError(t, err)

	_, err = w.s.AddRepo(ctx, "platform", "https://gitlab.company.example/mobility/platform", "", "",
		"https://gitlab.company.example/mobility/platform.git", hostKey, nil, nil, nil)
	require.ErrorIs(t, err, ErrInvalid, "an HTTPS address is not an SSH one")

	_, err = w.s.AddRepo(ctx, "platform", "https://gitlab.company.example/mobility/platform", "", "", sshURL, "",
		nil, nil, nil)
	require.ErrorIs(t, err, ErrInvalid, "an SSH address needs the host's key")

	_, err = w.s.AddRepo(ctx, "platform", "https://gitlab.company.example/mobility/platform", "", "", "", hostKey,
		nil, nil, nil)
	require.ErrorIs(t, err, ErrInvalid, "a host key goes with an SSH address")

	platform, err := w.s.AddRepo(ctx, "platform", "https://gitlab.company.example/mobility/platform", "", "", sshURL,
		"# 167.254.68.172:222 SSH-2.0-OpenSSH_9.6\n[167.254.68.172]:222 "+hostKey+"\n", nil, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, sshURL, platform.SSHURL)
	assert.Equal(t, hostKey, platform.SSHHostKey)

	run, err := w.runOn("platform", "")
	require.NoError(t, err)

	tasks, err := w.s.CreateTasks(ctx, run.ID, []NewTask{{Ref: "a", Profile: "implementer", Spec: "a"}})
	require.NoError(t, err)

	w.dispatch(tasks[0].ID)

	pending, err := w.s.NodePending(ctx, w.node.ID)
	require.NoError(t, err)
	require.Len(t, pending.Offers, 1)
	assert.Equal(t, sshURL, pending.Offers[0].RepoSSHURL)

	got, ok, err := w.s.SSHOfDispatch(ctx, pending.Offers[0].DispatchID)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, hostKey, got)

	_, err = w.s.AddRepo(ctx, "platform", "https://gitlab.company.example/mobility/platform", "", "", "", "",
		nil, nil, nil)
	require.NoError(t, err)

	_, ok, err = w.s.SSHOfDispatch(ctx, pending.Offers[0].DispatchID)
	require.NoError(t, err)
	assert.False(t, ok, "registered without the address, the repository is cloned over HTTPS again")

	_, ok, err = w.s.SSHOfDispatch(ctx, "dsp_unknown")
	require.NoError(t, err)
	assert.False(t, ok)
}

// Scenario: a database with Runs from before hosts existed: one on a
// repository with no host, and one with no repository. After the migration
// the first is on github.com, where it always was, and the second still has
// no host (issue #413).
func TestMigrationNamesTheHostOfRunsFromBeforeHosts(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, _ := databaseAt(t, 71)

	_, err := db.ExecContext(ctx, `INSERT INTO runs (id, objective, status, created_by, repo, created_at, updated_at)
		VALUES ('run_old', 'ship it', 'open', 'owner', 'kl3inIT/hypomnema', 100, 100),
		       ('run_none', 'think', 'open', 'owner', NULL, 100, 100)`)
	require.NoError(t, err)

	require.NoError(t, Migrate(ctx, db))

	s := New(db, &fakeClock{now: t0}, func(prefix string) string { return prefix + "_new" })

	old, err := s.GetRun(ctx, "run_old")
	require.NoError(t, err)
	assert.Equal(t, "github.com", old.RepoHost)

	none, err := s.GetRun(ctx, "run_none")
	require.NoError(t, err)
	assert.Empty(t, none.RepoHost)
}

type repoAccessFunc func(ctx context.Context, kind githost.Kind, conn Connection, path string) (bool, error)

func (f repoAccessFunc) CanReadRepo(
	ctx context.Context, kind githost.Kind, conn Connection, path string,
) (bool, error) {
	return f(ctx, kind, conn, path)
}

// Scenario: issue #2319. A Bot that reaches only a self-hosted GitLab creates a
// Run without naming the host: it gets that GitLab host rather than github.com
// when its Connection can read the repository. When the Connection cannot read
// the repository (e.g. a project access token on another project), when more
// than one host fits, or when none does, the Run is refused naming the hosts
// the Bot has, and no Dispatch is created. A Bot that reaches github.com keeps
// today's behavior.
func TestARunWithoutAHostTakesTheBotsReachableHost(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	const gitlabHost = "git-vmaps-devops.vtii.vn"

	readable := map[string]bool{
		gitlabHost + ":vmap/mobility/vmap-cdp":            true,
		gitlabHost + ":vmap/mobility/data/vmap-cdp":       true,
		githost.GitHubHost + ":default/kl3inIT/hypomnema": true,
		githost.GitHubHost + ":default/mobility/vmap-cdp": true,
	}
	w.s.WithRepoAccess(repoAccessFunc(func(_ context.Context, _ githost.Kind, conn Connection, path string) (bool, error) {
		return readable[Use(conn.Integration, conn.Label)+"/"+path], nil
	}))

	_, err := w.s.AddGitHost(ctx, gitlabHost, githost.GitLab)
	require.NoError(t, err)
	_, err = w.s.SetConnection(ctx, gitlabHost, "vmap", "vmap-bot", "secret-gitlab", nil)
	require.NoError(t, err)
	_, err = w.s.SetConnection(ctx, githost.GitHubHost, "default", "octocat", "secret-github", nil)
	require.NoError(t, err)

	vmapBot, err := w.s.PutBot(ctx, Bot{
		Name:        "VMAP",
		Connections: AllowList{Limited: true, Names: []string{Use(gitlabHost, "vmap")}},
	})
	require.NoError(t, err)

	// 1. Only a GitLab Connection: bare owner/name and subgroup paths readable by it resolve to GitLab.
	glRun, err := w.s.CreateRun(ctx, NewRun{
		Objective: "fix cdp", CreatedBy: "pi", Repo: "mobility/vmap-cdp", Bot: vmapBot.ID,
	})
	require.NoError(t, err)
	assert.Equal(t, [3]string{gitlabHost, "mobility/vmap-cdp", DefaultBase},
		[3]string{glRun.RepoHost, glRun.Repo, glRun.Base})

	subRun, err := w.s.CreateRun(ctx, NewRun{
		Objective: "fix sub", CreatedBy: "pi", Repo: "mobility/data/vmap-cdp", Bot: vmapBot.ID,
	})
	require.NoError(t, err)
	assert.Equal(t, [2]string{gitlabHost, "mobility/data/vmap-cdp"}, [2]string{subRun.RepoHost, subRun.Repo})

	// 1b. Another project on the same GitLab host that the Connection cannot read (e.g. project access token)
	// is refused before saving any Run or creating any Dispatch.
	_, err = w.s.CreateRun(ctx, NewRun{
		Objective: "unreadable project", CreatedBy: "pi", Repo: "mobility/other-project", Bot: vmapBot.ID,
	})
	require.ErrorIs(t, err, ErrInvalid)
	assert.Contains(t, err.Error(), gitlabHost)

	_, err = w.s.CreateRun(ctx, NewRun{
		Objective: "unreadable explicit url", CreatedBy: "pi",
		Repo: "https://" + gitlabHost + "/mobility/other-project", Bot: vmapBot.ID,
	})
	require.ErrorIs(t, err, ErrInvalid)
	assert.Contains(t, err.Error(), gitlabHost)

	// 2. Unreachable explicit host is refused before any Run or Dispatch is created.
	_, err = w.s.CreateRun(ctx, NewRun{
		Objective: "wrong host", CreatedBy: "pi", Repo: "https://github.com/mobility/vmap-cdp", Bot: vmapBot.ID,
	})
	require.ErrorIs(t, err, ErrInvalid)
	assert.Contains(t, err.Error(), gitlabHost)

	// 3. Only a GitHub Connection: bare owner/name keeps today's github.com behavior.
	ghBot, err := w.s.PutBot(ctx, Bot{
		Name:        "GitHubOnly",
		Connections: AllowList{Limited: true, Names: []string{Use(githost.GitHubHost, "default")}},
	})
	require.NoError(t, err)

	ghRun, err := w.s.CreateRun(ctx, NewRun{
		Objective: "ship it", CreatedBy: "pi", Repo: "kl3inIT/hypomnema", Bot: ghBot.ID,
	})
	require.NoError(t, err)
	assert.Equal(t, [3]string{githost.GitHubHost, "kl3inIT/hypomnema", DefaultBase},
		[3]string{ghRun.RepoHost, ghRun.Repo, ghRun.Base})

	// 4. Both GitHub (unscoped) and GitLab: bare path without host is refused naming both hosts,
	// unless --use or a registered repository disambiguates it.
	bothBot, err := w.s.PutBot(ctx, Bot{
		Name: "BothHosts",
		Connections: AllowList{
			Limited: true,
			Names:   []string{Use(githost.GitHubHost, "default"), Use(gitlabHost, "vmap")},
		},
	})
	require.NoError(t, err)

	_, err = w.s.CreateRun(ctx, NewRun{
		Objective: "ambiguous", CreatedBy: "pi", Repo: "mobility/vmap-cdp", Bot: bothBot.ID,
	})
	require.ErrorIs(t, err, ErrInvalid)
	assert.Contains(t, err.Error(), gitlabHost)
	assert.Contains(t, err.Error(), githost.GitHubHost)

	useRun, err := w.s.CreateRun(ctx, NewRun{
		Objective: "via use", CreatedBy: "pi", Repo: "mobility/vmap-cdp",
		Uses: []string{Use(gitlabHost, "vmap")}, Bot: bothBot.ID,
	})
	require.NoError(t, err)
	assert.Equal(t, gitlabHost, useRun.RepoHost)

	// 5. GitHub scoped to another repository + unscoped GitLab: only GitLab holds mobility/vmap-cdp.
	scopedBot, err := w.s.PutBot(ctx, Bot{
		Name: "ScopedGitHub",
		Connections: AllowList{
			Limited: true,
			Names:   []string{Use(githost.GitHubHost, "default"), Use(gitlabHost, "vmap")},
		},
		Scopes: map[string]ConnectionScope{
			Use(githost.GitHubHost, "default"): {Repositories: []string{"kl3inIT/hypomnema"}},
		},
	})
	require.NoError(t, err)

	scopedRun, err := w.s.CreateRun(ctx, NewRun{
		Objective: "only gitlab holds it", CreatedBy: "pi", Repo: "mobility/vmap-cdp", Bot: scopedBot.ID,
	})
	require.NoError(t, err)
	assert.Equal(t, gitlabHost, scopedRun.RepoHost)

	// 6. Limited Bot with no git host Connection: refused, no Run or Dispatch created.
	noGitBot, err := w.s.PutBot(ctx, Bot{
		Name:        "NoGit",
		Connections: AllowList{Limited: true},
	})
	require.NoError(t, err)

	_, err = w.s.CreateRun(ctx, NewRun{
		Objective: "no git", CreatedBy: "pi", Repo: "mobility/vmap-cdp", Bot: noGitBot.ID,
	})
	require.ErrorIs(t, err, ErrInvalid)
	assert.Contains(t, err.Error(), "none")

	// 7. A Run whose host no node reaches gets no Dispatch when scheduled.
	require.NoError(t, w.s.NodeReaches(ctx, w.node.ID, []string{githost.GitHubHost}))
	tasks, err := w.s.CreateTasks(ctx, glRun.ID, []NewTask{{Ref: "a", Profile: "implementer", Spec: "a"}})
	require.NoError(t, err)

	sched, err := w.s.Schedule(ctx)
	require.NoError(t, err)
	assert.Empty(t, sched.Created, "no dispatch for a repository on a host no node reaches")

	got, err := w.s.GetTask(ctx, tasks[0].ID)
	require.NoError(t, err)
	assert.Equal(t, ReasonNoNodeReaches+gitlabHost, got.WaitingReason)
}

// Scenario (review of #2319): registering a GitHub repository under an alias
// with a custom base branch only applies that base when the Run names the alias,
// never when the Run passes the bare owner/name path.
func TestBareGitHubRepoDoesNotInheritRegisteredAliasBase(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	_, err := w.s.SetConnection(ctx, githost.GitHubHost, "default", "octocat", "secret-github", nil)
	require.NoError(t, err)

	ghBot, err := w.s.PutBot(ctx, Bot{
		Name:        "GitHubOnly",
		Connections: AllowList{Limited: true, Names: []string{Use(githost.GitHubHost, "default")}},
	})
	require.NoError(t, err)

	_, err = w.s.AddRepo(ctx, "release", "kl3inIT/hypomnema", "release", "", "", "", nil, nil, nil)
	require.NoError(t, err)

	byAlias, err := w.s.CreateRun(ctx, NewRun{
		Objective: "via alias", CreatedBy: "pi", Repo: "release", Bot: ghBot.ID,
	})
	require.NoError(t, err)
	assert.Equal(t, "release", byAlias.Base, "naming the registered alias keeps its base branch")

	byBare, err := w.s.CreateRun(ctx, NewRun{
		Objective: "via bare path", CreatedBy: "pi", Repo: "kl3inIT/hypomnema", Bot: ghBot.ID,
	})
	require.NoError(t, err)
	assert.Equal(t, githost.GitHubHost, byBare.RepoHost)
	assert.Equal(t, DefaultBase, byBare.Base, "a bare owner/name path must not inherit a registered alias's base branch")
}

// Scenario (review of #2319): a GitLab Connection may hold a project access
// token that only reads one project on the host. When repository access cannot
// be verified, creating a Run for a bare path on that host is refused before
// saving the Run or creating any Dispatch.
func TestGitLabConnectionWithoutVerifiedRepoAccessIsRefused(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	const gitlabHost = "gitlab.company.example"

	_, err := w.s.AddGitHost(ctx, gitlabHost, githost.GitLab)
	require.NoError(t, err)
	_, err = w.s.SetConnection(ctx, gitlabHost, "proj-a", "proj-a-bot", "secret-proj-a", nil)
	require.NoError(t, err)

	bot, err := w.s.PutBot(ctx, Bot{
		Name:        "ProjABot",
		Connections: AllowList{Limited: true, Names: []string{Use(gitlabHost, "proj-a")}},
	})
	require.NoError(t, err)

	_, err = w.s.CreateRun(ctx, NewRun{
		Objective: "read project b", CreatedBy: "pi", Repo: "team/project-b", Bot: bot.ID,
	})
	require.ErrorIs(t, err, ErrInvalid, "unverified GitLab Connection must not be assumed to hold every project")
	assert.Contains(t, err.Error(), gitlabHost)
}

// Scenario (issue #2356): a Bot with a --github-repos scope when the owner has
// no github.com Connection must be refused consistently (bare path, explicit
// URL, and registered alias) with an explanation of why and how to fix it
// (add a github.com Connection or drop the scope).
func TestBotGitHubScopeWithoutGitHubConnectionRefusesWithGuidance(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	_, err := w.s.SetConnection(ctx, githost.GitHubHost, DefaultConnection, "octocat", "secret-github", nil)
	require.NoError(t, err)

	bot, err := w.s.PutBot(ctx, Bot{
		Name: "Scoped",
		Scopes: map[string]ConnectionScope{
			Use(githost.GitHubHost, DefaultConnection): {Repositories: []string{"o/allowed"}},
		},
	})
	require.NoError(t, err)

	_, err = w.s.RemoveConnection(ctx, githost.GitHubHost, DefaultConnection)
	require.NoError(t, err)

	_, err = w.s.AddRepo(ctx, "allowed", "https://github.com/o/allowed", "", "", "", "", nil, nil, nil)
	require.NoError(t, err)

	for _, tc := range []struct {
		name string
		repo string
	}{
		{name: "bare in scope", repo: "o/allowed"},
		{name: "explicit url in scope", repo: "https://github.com/o/allowed"},
		{name: "explicit url outside scope", repo: "https://github.com/o/outside"},
		{name: "registered alias", repo: "allowed"},
	} {
		_, err = w.s.CreateRun(ctx, NewRun{
			Objective: tc.name, CreatedBy: "pi", Repo: tc.repo, Bot: bot.ID,
		})
		require.ErrorIs(t, err, ErrInvalid, tc.name)
		assert.Contains(t, err.Error(), "github.com repository scope (default)", tc.name)
		assert.Contains(t, err.Error(), "no github.com connection", tc.name)
		assert.Contains(t, err.Error(), "hypomnema bots set Scoped --github-repos default=all", tc.name)
	}

	// With another git host connected, repos on that host still work while an
	// unmatched bare path explains both the connected host and the missing
	// github.com connection for the scope.
	const gitlabHost = "gitlab.company.example"

	w.s.WithRepoAccess(repoAccessFunc(func(_ context.Context, _ githost.Kind, conn Connection, path string) (bool, error) {
		return conn.Integration == gitlabHost && path == "team/proj", nil
	}))
	_, err = w.s.AddGitHost(ctx, gitlabHost, githost.GitLab)
	require.NoError(t, err)
	_, err = w.s.SetConnection(ctx, gitlabHost, "work", "gl-bot", "secret-gitlab", nil)
	require.NoError(t, err)

	glRun, err := w.s.CreateRun(ctx, NewRun{
		Objective: "gitlab repo still works", CreatedBy: "pi", Repo: "team/proj", Bot: bot.ID,
	})
	require.NoError(t, err)
	assert.Equal(t, gitlabHost, glRun.RepoHost)

	_, err = w.s.CreateRun(ctx, NewRun{
		Objective: "unmatched bare with gitlab present", CreatedBy: "pi", Repo: "o/allowed", Bot: bot.ID,
	})
	require.ErrorIs(t, err, ErrInvalid)
	assert.Contains(t, err.Error(), gitlabHost)
	assert.Contains(t, err.Error(), "github.com repository scope (default)")
	assert.Contains(t, err.Error(), "hypomnema bots set Scoped --github-repos default=all")

	// Dropping the scope restores access once the stale github.com scope is gone.
	bot.Scopes = nil
	_, err = w.s.PutBot(ctx, bot)
	require.NoError(t, err)

	urlRun, err := w.s.CreateRun(ctx, NewRun{
		Objective: "after dropping scope", CreatedBy: "pi", Repo: "https://github.com/o/allowed", Bot: bot.ID,
	})
	require.NoError(t, err)
	assert.Equal(t, githost.GitHubHost, urlRun.RepoHost)
}
