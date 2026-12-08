package githubapp_test

import (
	"bytes"
	"context"
	"log/slog"
	"net/url"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/githubapp"
	"github.com/kl3inIT/hypomnema/internal/controlplane/githubapp/githubapptest"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/ciwait"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// registered is an App registered and installed on kl3inIT/hypomnema, over a migrated database at path. It is made
// inside the test's bubble, so its database's goroutines are the bubble's.
func registered(t *testing.T, path string, gh *githubapptest.GitHub) *githubapp.App {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: path})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	entry, err := vault.GenerateKey("k1")
	require.NoError(t, err)
	keys, err := vault.ParseKeyring(entry, "k1")
	require.NoError(t, err)

	svc := orchestration.New(db, platform.SystemClock{}, platform.NewID)
	secrets := vault.New(db, platform.SystemClock{}, platform.NewID, keys, svc.Profiles().ProvidersUsingKeyRef)
	app := githubapp.New(svc, secrets, "https://hypomnema.example", gh.Client(), slog.New(slog.DiscardHandler))

	registration, _, err := app.StartRegistration()
	require.NoError(t, err)

	u, err := url.Parse(registration)
	require.NoError(t, err)
	require.NoError(t, app.CompleteRegistration(t.Context(), u.Query().Get("state"), "the-manifest-code"))
	require.NoError(t, app.SyncInstallations(t.Context()))

	return app
}

// Scenario (issue #1262): no event comes for a pull request someone waits for, as when GitHub did not send one or
// the control plane was down when it did. The wait reads the checks when it begins, then once five minutes later,
// which finds them done: it still finishes, having asked GitHub twice in all.
func TestWithNoEventTheWaitReadsTheChecksOnceInFiveMinutesAndStillFinishes(t *testing.T) {
	t.Parallel()

	path := sqlitetest.Migrated(t, orchestration.Migrate)
	gh := githubapptest.New(t)

	synctest.Test(t, func(t *testing.T) {
		app := registered(t, path, gh)
		pr := "https://github.com/kl3inIT/hypomnema/pull/1262"
		start := time.Now()

		ask := func(ctx context.Context, hold time.Duration) (ciwait.State, error) {
			st, err := app.WaitCI(ctx, pr, hold)
			if gh.Reads() == 1 && time.Since(start) >= 4*time.Minute {
				// The check ends while nobody tells the control plane.
				gh.Conclude("SUCCESS")
			}

			return st, err
		}

		var out bytes.Buffer

		st, err := ciwait.Wait(t.Context(), ask, time.Hour, &out)
		require.NoError(t, err)

		assert.Equal(t, "passed", st.State)
		assert.Equal(t, 2, gh.Reads(), "read when the wait began and once after five minutes without an event")
		assert.Equal(t, 5*time.Minute, time.Since(start), "read again five minutes after the first read")
		assert.Contains(t, out.String(), pr+"\tpending")
		assert.Contains(t, out.String(), pr+"\tpassed")
	})
}

// Scenario (issue #2376): a fork fix round carries PushRepo pointing to the contributor's fork. When the GitHub App
// is installed on the fork, TokenOfDispatch mints an installation token scoped to the fork repository rather than
// the upstream repository.
func TestTokenOfDispatchUsesForkPushRepo(t *testing.T) {
	t.Parallel()

	path := sqlitetest.Migrated(t, orchestration.Migrate)
	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: path})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	entry, err := vault.GenerateKey("k1")
	require.NoError(t, err)
	keys, err := vault.ParseKeyring(entry, "k1")
	require.NoError(t, err)

	gh := githubapptest.New(t)
	gh.Repositories = []string{"kl3inIT/hypomnema", "nhuxuanviet/hypomnema"}

	svc := orchestration.New(db, platform.SystemClock{}, platform.NewID)
	secrets := vault.New(db, platform.SystemClock{}, platform.NewID, keys, svc.Profiles().ProvidersUsingKeyRef)
	app := githubapp.New(svc, secrets, "https://hypomnema.example", gh.Client(), slog.New(slog.DiscardHandler))

	registration, _, err := app.StartRegistration()
	require.NoError(t, err)

	u, err := url.Parse(registration)
	require.NoError(t, err)
	require.NoError(t, app.CompleteRegistration(t.Context(), u.Query().Get("state"), "the-manifest-code"))
	require.NoError(t, app.SyncInstallations(t.Context()))

	node, _, err := svc.AddNode(t.Context(), "node-1", 2)
	require.NoError(t, err)
	require.NoError(t, svc.NodeHello(t.Context(), node.ID, orchestration.Hello{
		TaskBranches: true, WorktreeRoot: "/srv/wt",
		Runtimes: []orchestration.RuntimeInfo{{Runtime: "claude", Path: "/usr/local/bin/claude", Version: "1.0.0"}},
	}))

	_, err = svc.Profiles().ApplyProvider(t.Context(), "",
		"name: model-gateway\nkind: model_gateway\nmodels: [claude-opus-5-5]\n")
	require.NoError(t, err)
	_, _, err = svc.Profiles().ApplyProfile(t.Context(), "",
		"name: implementer\ndescription: d\nruntime: claude\nmodel: {provider: model-gateway}\n")
	require.NoError(t, err)

	run, err := svc.CreateRun(t.Context(), orchestration.NewRun{
		Objective: "Fix fork PR #2251", CreatedBy: "owner", Repo: "kl3inIT/hypomnema", Base: "main",
	})
	require.NoError(t, err)

	tasks, err := svc.CreateTasks(t.Context(), run.ID, []orchestration.NewTask{
		{Ref: "fork", Profile: "implementer", Kind: "narrow", Spec: "Fix on fork."},
	})
	require.NoError(t, err)

	_, err = db.ExecContext(t.Context(), `UPDATE tasks SET push_repo = ? WHERE id = ?`,
		"nhuxuanviet/hypomnema", tasks[0].ID)
	require.NoError(t, err)

	d, err := svc.CreateDispatch(t.Context(), tasks[0].ID, orchestration.DispatchSpec{
		NodeID: node.ID, Worktree: "/srv/wt/" + tasks[0].ID, Runtime: "claude",
		AccountRef: profilestore.GatewayAccountRef,
	})
	require.NoError(t, err)

	tok, ok, err := app.TokenOfDispatch(t.Context(), d.ID)
	require.NoError(t, err)
	require.True(t, ok)
	assert.NotEmpty(t, tok.Token)
	require.NotEmpty(t, gh.Scopes())
	assert.Equal(t, []int64{gh.RepositoryID("nhuxuanviet/hypomnema")}, gh.Scopes()[len(gh.Scopes())-1],
		"fork dispatch token must be scoped to the fork repository, not upstream")
}
