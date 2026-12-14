package nodeapi

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Scenario: an agy worker's Dispatch (issue #1956). Its offer names the Antigravity account it runs under and carries
// that account's token pair, read as it is sent: agy signs in from the node (its gateway key, which every offer gets,
// is internal/e2e's TestAnAgyWorkerReachesTheGatewayWithItsDispatchKey). Its worker meets a
// ban and reports it rate_limited with the code auth: the account cools under its own runtime for the gateway's day.
func TestAnAgyOfferCarriesItsAccountsTokenPair(t *testing.T) {
	t.Parallel()

	p := newPlane(t)
	p.runtimes = []nodeproto.RuntimeInfo{{Runtime: "agy", Path: "/usr/local/bin/agy", Version: "1.5.23"}}

	asked := make(chan string, 4)
	p.api.WithAgyCredentials(func(_ context.Context, accountID string) (nodeproto.AgyCredentials, error) {
		asked <- accountID

		return nodeproto.AgyCredentials{AccessToken: "ya29.worker", RefreshToken: "1//refresh"}, nil
	})

	_, err := p.svc.Profiles().ApplyProvider(t.Context(), "",
		"name: ag\nkind: antigravity_subscription\nmodels: [gemini-4-neon-high]\n")
	require.NoError(t, err)
	_, _, err = p.svc.Profiles().ApplyProfile(t.Context(), "",
		"name: implementer\ndescription: d\nruntime: agy\nmodel: {provider: ag, name: gemini-4-neon-high}\n")
	require.NoError(t, err)

	account, err := p.svc.SaveAccountLogin(t.Context(), orchestration.AccountLogin{
		Runtime: "antigravity", ExternalID: "g-1", Email: "me@example.com",
	}, func(id string) string { return "vault:account-" + id })
	require.NoError(t, err)

	conn := p.connect()
	task := p.task()

	var offer nodeproto.Offer
	require.NoError(t, json.Unmarshal(p.next(conn, nodeproto.TypeOffer).Payload, &offer))
	assert.Equal(t, task.ID, offer.TaskID)
	assert.Equal(t, "agy", offer.Runtime)
	assert.Equal(t, account.ID, offer.AccountRef)
	assert.Equal(t, "gemini-4-neon-high", offer.Model)
	require.NotNil(t, offer.AgyCredentials)
	assert.Equal(t, "ya29.worker", offer.AgyCredentials.AccessToken)
	assert.Equal(t, account.ID, <-asked)

	ack := p.report(conn, nodeproto.Report{ReportID: "rep_a", Kind: nodeproto.ReportAccept, DispatchID: offer.DispatchID})
	require.Equal(t, nodeproto.AckCommitted, ack.Status, ack.Error)

	ack = p.report(conn, nodeproto.Report{
		Kind: nodeproto.ReportStarted, DispatchID: offer.DispatchID, Epoch: 1,
		Payload: payload(t, nodeproto.Started{ProcessRef: "pid:42@1", CLISessionRef: "s-1"}),
	})
	require.Equal(t, nodeproto.AckCommitted, ack.Status, ack.Error)

	before := time.Now()
	ack = p.report(conn, nodeproto.Report{
		Kind: nodeproto.ReportFinished, DispatchID: offer.DispatchID, Epoch: 1,
		Payload: payload(t, nodeproto.Finished{
			Class: "rate_limited", CoolingCode: "auth", Summary: "agy: disabled in this account for violation of ToS",
			Exit: nodeproto.Exit{Kind: "exited"},
		}),
	})
	require.Equal(t, nodeproto.AckCommitted, ack.Status, ack.Error)

	accounts, err := p.svc.ListAccounts(t.Context())
	require.NoError(t, err)
	require.Len(t, accounts, 1)
	assert.Equal(t, "auth", accounts[0].CoolingCode)
	require.NotNil(t, accounts[0].CoolingUntil)
	assert.WithinDuration(t, before.Add(orchestration.SuspendedCooldown), *accounts[0].CoolingUntil, time.Minute)
}

// Scenario (issue #2724): when building an agy offer cannot get a token pair, nodeapi must not send a doomed offer
// without credentials. Instead the Dispatch returns to placement with no failure counted so another account of the
// same provider takes the Task, or else the Task falls to the next chain entry.
func TestAgyOfferWithoutTokenPairReturnsToPlacement(t *testing.T) {
	t.Parallel()

	t.Run("moves to another account", func(t *testing.T) {
		t.Parallel()

		p := newPlane(t)
		p.runtimes = []nodeproto.RuntimeInfo{{Runtime: "agy", Path: "/usr/local/bin/agy", Version: "1.5.23"}}

		_, err := p.svc.Profiles().ApplyProvider(t.Context(), "",
			"name: ag\nkind: antigravity_subscription\nmodels: [gemini-4-neon-high]\n")
		require.NoError(t, err)
		_, _, err = p.svc.Profiles().ApplyProfile(t.Context(), "",
			"name: implementer\ndescription: d\nruntime: agy\nmodel: {provider: ag, name: gemini-4-neon-high}\n")
		require.NoError(t, err)

		first, err := p.svc.SaveAccountLogin(t.Context(), orchestration.AccountLogin{
			Runtime: "antigravity", ExternalID: "g-1", Email: "a@example.com",
		}, func(id string) string { return "vault:account-" + id })
		require.NoError(t, err)
		second, err := p.svc.SaveAccountLogin(t.Context(), orchestration.AccountLogin{
			Runtime: "antigravity", ExternalID: "g-2", Email: "b@example.com",
		}, func(id string) string { return "vault:account-" + id })
		require.NoError(t, err)

		failedFirst := make(chan struct{}, 4)
		p.api.WithAgyCredentials(func(_ context.Context, accountID string) (nodeproto.AgyCredentials, error) {
			if accountID == first.ID {
				failedFirst <- struct{}{}
				return nodeproto.AgyCredentials{}, errors.New("the login is no longer accepted; log in again: invalid_grant")
			}
			return nodeproto.AgyCredentials{AccessToken: "ya29.second", RefreshToken: "1//second"}, nil
		})

		conn := p.connect()
		task := p.task()

		// Wait for nodeapi to attempt credentials for the first account and release the offer back to placement.
		select {
		case <-failedFirst:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for agyCredentials call on first account")
		}

		require.Eventually(t, func() bool {
			got, err := p.svc.GetTask(t.Context(), task.ID)
			return err == nil && got.Status == orchestration.TaskReady
		}, 5*time.Second, 20*time.Millisecond, "task must return to ready without a doomed offer")

		got, err := p.svc.GetTask(t.Context(), task.ID)
		require.NoError(t, err)
		assert.Zero(t, got.FailureCount, "must not count a start failure")

		sch, err := p.svc.Schedule(t.Context())
		require.NoError(t, err)
		require.Len(t, sch.Created, 1)

		var offer nodeproto.Offer
		require.NoError(t, json.Unmarshal(p.next(conn, nodeproto.TypeOffer).Payload, &offer))
		assert.Equal(t, task.ID, offer.TaskID)
		assert.Equal(t, second.ID, offer.AccountRef, "must skip the broken account and offer the second")
		require.NotNil(t, offer.AgyCredentials)
		assert.Equal(t, "ya29.second", offer.AgyCredentials.AccessToken)
	})

	t.Run("falls to next chain entry", func(t *testing.T) {
		t.Parallel()

		p := newPlane(t)
		p.runtimes = []nodeproto.RuntimeInfo{
			{Runtime: "agy", Path: "/usr/local/bin/agy", Version: "1.5.23"},
			{Runtime: "claude", Path: "/usr/local/bin/claude", Version: "2.1.0"},
		}

		_, err := p.svc.Profiles().ApplyProvider(t.Context(), "",
			"name: antigravity-subscription\nkind: antigravity_subscription\nmodels: [gemini-4-neon-high, gemini-4-neon-medium]\n")
		require.NoError(t, err)
		_, err = p.svc.SaveAccountLogin(t.Context(), orchestration.AccountLogin{
			Runtime: "claude", ExternalID: "org-1", Email: "c@example.com",
		}, func(id string) string { return "vault:account-" + id })
		require.NoError(t, err)

		narrow := "  narrow:\n" +
			"    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}\n" +
			"    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}\n"
		require.NoError(t, p.svc.Profiles().ApplyRoleRouting(t.Context(), strings.Replace(profilestore.DefaultRoleRouting,
			narrow, "  narrow:\n"+
				"    - {runtime: agy, provider: antigravity-subscription, model: gemini-4-neon-high}\n"+
				"    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}\n", 1)))

		only, err := p.svc.SaveAccountLogin(t.Context(), orchestration.AccountLogin{
			Runtime: "antigravity", ExternalID: "g-1", Email: "a@example.com",
		}, func(id string) string { return "vault:account-" + id })
		require.NoError(t, err)

		failedOnly := make(chan struct{}, 4)
		p.api.WithAgyCredentials(func(_ context.Context, accountID string) (nodeproto.AgyCredentials, error) {
			if accountID == only.ID {
				failedOnly <- struct{}{}
				return nodeproto.AgyCredentials{}, errors.New("the login is no longer accepted; log in again: invalid_grant")
			}
			return nodeproto.AgyCredentials{}, errors.New("unexpected account")
		})

		conn := p.connect()
		run, err := p.svc.CreateRun(t.Context(), orchestration.NewRun{Objective: "review", CreatedBy: "owner"})
		require.NoError(t, err)
		tasks, err := p.svc.CreateTasks(t.Context(), run.ID, []orchestration.NewTask{{
			Ref: "review", Kind: "narrow", Spec: "work",
		}})
		require.NoError(t, err)
		task := tasks[0]
		sch, err := p.svc.Schedule(t.Context())
		require.NoError(t, err)
		require.Len(t, sch.Created, 1)

		select {
		case <-failedOnly:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for agyCredentials call")
		}

		require.Eventually(t, func() bool {
			got, err := p.svc.GetTask(t.Context(), task.ID)
			return err == nil && got.Status == orchestration.TaskReady
		}, 5*time.Second, 20*time.Millisecond, "task must return to ready without a doomed offer")

		got, err := p.svc.GetTask(t.Context(), task.ID)
		require.NoError(t, err)
		assert.Zero(t, got.FailureCount, "must not count a start failure")

		sch, err = p.svc.Schedule(t.Context())
		require.NoError(t, err)
		require.Len(t, sch.Created, 1)

		var offer nodeproto.Offer
		require.NoError(t, json.Unmarshal(p.next(conn, nodeproto.TypeOffer).Payload, &offer))
		assert.Equal(t, task.ID, offer.TaskID)
		assert.Equal(t, "claude", offer.Runtime)
		assert.Equal(t, "claude-subscription/claude-opus-5-5", offer.Model, "must fall to the next chain entry")
	})
}
