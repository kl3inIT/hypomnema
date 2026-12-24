package controlplane

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/secretmask"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// Scenario (issue #2930, acceptance 5): the Connection's token is replaced and the control plane restarted while the
// review of a merge request runs. Its result holds the old token: what is kept and what is posted hold *** instead.
func TestAnOfferedTokenIsMaskedAfterItsRotationAndARestart(t *testing.T) {
	t.Parallel()

	const (
		host = "gitlab.company.example"
		head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)

	ctx := t.Context()
	path := sqlitetest.Migrated(t, orchestration.Migrate)
	cfg := vaultConfig(t, path, "k1", keygen(t, "k1"))
	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: path})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	clock := &restartClock{now: time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)}

	// serve is a control plane that starts on the database, as controlplane.New wires it.
	serve := func() (*orchestration.Service, connections, *secretmask.Masker) {
		mask := secretmask.New()
		svc := orchestration.New(db, clock, platform.NewID, orchestration.WithSecretMask(mask),
			orchestration.WithVaultMaskVersionCleanup(vault.DestroyUnusedMaskVersionsTx))
		secrets := vault.New(db, clock, platform.NewID, cfg.VaultKeys, secretReferrers(svc))
		maskReadSecrets(ctx, svc, secrets, mask, slog.New(slog.DiscardHandler))

		return svc, connections{svc: svc, vault: secrets}, mask
	}

	svc, tokens, mask := serve()

	_, err = svc.Profiles().ApplyProvider(ctx, "", "name: gateway\nkind: model_gateway\nmodels: [claude-opus-5-5]\n")
	require.NoError(t, err)
	_, _, err = svc.Profiles().ApplyProfile(ctx, "",
		"name: reviewer\ndescription: d\nruntime: claude\nmodel: {provider: gateway, name: claude-opus-5-5}\n")
	require.NoError(t, err)
	_, err = svc.AddGitHost(ctx, host, githost.GitLab)
	require.NoError(t, err)
	require.NoError(t, tokens.Connect(ctx, host, orchestration.DefaultConnection, gitlabToken, nil))

	on := true
	_, err = svc.AddRepo(ctx, "platform", "https://"+host+"/mobility/platform", "", "", "", "", nil, nil, &on)
	require.NoError(t, err)

	mr := githost.OpenRequest{
		Number: 5, Status: githost.RequestOpen, Head: head, Target: orchestration.DefaultBase, Source: "feature",
		Author: "colleague", Created: clock.Now().Add(time.Minute), Title: "Load faster",
	}
	outside := orchestration.OutsideHost{
		List: func(context.Context, githost.Repo, int) (githost.RequestPage, error) {
			return githost.RequestPage{Requests: []githost.OpenRequest{mr}, Date: clock.Now()}, nil
		},
		Read: func(context.Context, githost.Request) (githost.OpenRequest, error) { return mr, nil },
		Diff: func(context.Context, githost.Request) (string, bool, error) {
			return "diff --git a/x b/x\n", false, nil
		},
	}

	require.NoError(t, svc.ReviewOutsideRequests(ctx, outside))
	clock.advance(time.Hour)
	require.NoError(t, svc.ReviewOutsideRequests(ctx, outside))

	n, _, err := svc.AddNode(ctx, "box-1", 1)
	require.NoError(t, err)
	require.NoError(t, svc.NodeHello(ctx, n.ID, orchestration.Hello{WorktreeRoot: "/srv/wt",
		Runtimes: []orchestration.RuntimeInfo{{Runtime: "claude", Path: "/usr/local/bin/claude", Version: "1.0.0"}}}))
	require.NoError(t, svc.NodeHeartbeat(ctx, n.ID))

	sch, err := svc.Schedule(ctx)
	require.NoError(t, err)
	require.Len(t, sch.Created, 1)

	d, err := svc.GetDispatch(ctx, sch.Created[0])
	require.NoError(t, err)

	cred, ok := tokens.Credential(ctx, host, "mobility/platform")
	require.True(t, ok)
	require.NoError(t, tokens.maskOffered(mask)(ctx, d.ID, cred))
	assert.Equal(t, "*** ***", mask.String(gitlabToken+" "+githost.GitLabBasicAuth(gitlabToken)))

	call := orchestration.NodeCall{NodeID: n.ID, DispatchID: d.ID, RequestID: "req_1"}
	acc, err := svc.AcceptDispatch(ctx, call)
	require.NoError(t, err)

	call.Epoch, call.RequestID = acc.Epoch, "req_2"
	require.NoError(t, svc.ReportStarted(ctx, call, "pid:42@1", "sess_1"))

	require.NoError(t, tokens.Connect(ctx, host, orchestration.DefaultConnection, "glpat-the-new-one-0123456789", nil))

	svc, _, _ = serve()

	call.RequestID = "req_3"
	require.NoError(t, svc.ReportFinished(ctx, call, orchestration.Outcome{
		Result: orchestration.Result{Summary: "Verdict: incorrect\nHead: " + head +
			"\nEvidence: test-verified\n\n## Findings\n\n- P1 `load.go:1` It prints " + gitlabToken + ".\n",
			Exit: orchestration.Exit{Kind: "exited", Code: new(int)}},
	}))

	d, err = svc.GetDispatch(ctx, d.ID)
	require.NoError(t, err)

	task, err := svc.GetTask(ctx, d.TaskID)
	require.NoError(t, err)
	assert.Contains(t, task.Result, "It prints ***.")

	var posted []string

	require.NoError(t, svc.PostGitLabNotes(ctx, orchestration.ReviewStatusHost{
		Read: func(context.Context, githost.Kind, githost.Request) (githost.RequestState, error) {
			return githost.RequestState{Status: githost.RequestOpen, Head: head, Base: orchestration.DefaultBase}, nil
		},
		Note: func(_ context.Context, note githost.ReviewNote) error {
			text, err := note.Text(map[string]githost.ThreadNote{})
			posted = append(posted, text)

			for _, thread := range note.Open {
				posted = append(posted, thread.Body)
			}

			return err
		},
	}))
	require.NotEmpty(t, posted)
	assert.Contains(t, strings.Join(posted, ""), "It prints ***.")
	assert.NotContains(t, strings.Join(posted, ""), gitlabToken)

	for _, name := range []string{path, path + "-wal"} {
		raw, err := os.ReadFile(name) //nolint:gosec // the test's own database
		require.NoError(t, err)
		assert.NotContains(t, string(raw), gitlabToken, "the database never holds the token in the clear")
	}
}
