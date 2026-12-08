package routines_test

import (
	"context"
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/routines"
	"github.com/kl3inIT/hypomnema/internal/controlplane/secretmask"
)

// vault stands in for the control plane's wiring over the vault (agentSecrets): it records each read in the
// orchestration database, as the wiring does, before it gives the values; a secret it does not hold is not found.
type vault struct {
	svc    *orchestration.Service
	values map[string]map[string]string
}

func (v vault) Read(ctx context.Context, name string, by orchestration.SecretReadBy) (map[string]string, error) {
	values, ok := v.values[name]
	if !ok {
		return nil, fmt.Errorf("%w: no secret is named %s", orchestration.ErrNotFound, name)
	}

	if err := v.svc.RecordSecretRead(ctx, name, by); err != nil {
		return nil, err
	}

	return maps.Clone(values), nil
}

func secretsWorld(t *testing.T) *world {
	t.Helper()

	w := newWorld(t)
	w.vault = vault{svc: w.svc, values: map[string]map[string]string{
		"shop-admin": {"value": "sk-shop-1234"},
		"google":     {"access_token": "ya29.token", "refresh_token": "1//refresh"},
	}}
	w.runner = w.runnerWith("hypomnema-routine")

	return w
}

// holds puts a secret in the world's vault.
func (w *world) holds(name string, values map[string]string) {
	w.t.Helper()

	v, ok := w.vault.(vault)
	require.True(w.t, ok)
	v.values[name] = values
}

func (w *world) grant(r routinestore.Routine, names ...string) routinestore.Routine {
	w.t.Helper()

	r, err := w.svc.Routines().PutRoutine(w.t.Context(), routinestore.RoutineSpec{
		Bot: r.Bot, Name: r.Name, Kind: routinestore.RoutineScript, Script: "sync.sh",
		ScriptText: "#!/bin/sh\necho 3 rows written\n", EveryMinutes: 60, ChatID: r.ChatID, Announce: true,
		Secrets: &names,
	}, owner)
	require.NoError(w.t, err)

	return r
}

// Scenario (issue #2422, tests 1, 4 and 6): the owner grants a script Routine a generic secret and a secret of
// several values. At its run the script gets HYPOMNEMA_SECRET_<NAME> for the first and HYPOMNEMA_SECRET_<NAME>_<KEY>
// for each value of the second; each read is recorded with the Routine and the run, never the value; and a value the
// script prints is masked in the run's kept output and in what is told in the Routine's chat.
func TestTheOwnersGrantedSecretsReachTheScriptAndAreMasked(t *testing.T) {
	t.Parallel()

	w := secretsWorld(t)
	chat := w.chat()
	sync := w.grant(w.hourly("sync", chat), "shop-admin,google")
	assert.Equal(t, []string{"shop-admin", "google"}, sync.Secrets)

	w.script.then(exits("calling the shop with sk-shop-1234 and ya29.token\n", 0))

	run, err := w.runner.RunNow(t.Context(), sync.ID)
	require.NoError(t, err)

	ended := w.ended(sync.ID, 1, routinestore.RunSucceeded)
	assert.Equal(t, [][]routines.EnvSecret{{
		{Name: "HYPOMNEMA_SECRET_SHOP_ADMIN", Value: "sk-shop-1234"},
		{Name: "HYPOMNEMA_SECRET_GOOGLE_ACCESS_TOKEN", Value: "ya29.token"},
		{Name: "HYPOMNEMA_SECRET_GOOGLE_REFRESH_TOKEN", Value: "1//refresh"},
	}}, w.script.secrets)

	assert.Equal(t, "calling the shop with *** and ***\n", ended.Output, "the values are masked in the kept output")
	assert.Contains(t, w.said(chat, 1)[0], "calling the shop with *** and ***")

	reads, err := w.svc.SecretReads(t.Context(), "", 10)
	require.NoError(t, err)
	require.Len(t, reads, 2)

	for _, r := range reads {
		assert.Equal(t, orchestration.SecretReadByBot, r.Actor)
		assert.True(t, r.Tool, "its values are masked from then on")
		assert.Equal(t, orchestration.DefaultBotID, r.Bot)
		assert.Equal(t, sync.ID, r.RoutineID)
		assert.Equal(t, run.ID, r.RoutineRunID)
	}

	assert.ElementsMatch(t, []string{"shop-admin", "google"}, []string{reads[0].Secret, reads[1].Secret})
}

// Scenario (issue #2422, test 5): a secret granted to the Routine that the vault does not hold fails the run before
// its script starts, saying which.
func TestAMissingSecretFailsTheRunBeforeTheScript(t *testing.T) {
	t.Parallel()

	w := secretsWorld(t)
	sync := w.grant(w.hourly("sync", w.chat()), "shop-admin", "gone")

	_, err := w.runner.RunNow(t.Context(), sync.ID)
	require.NoError(t, err)

	failed := w.ended(sync.ID, 1, routinestore.RunFailed)
	assert.Contains(t, failed.Error, `secret "gone" granted to the routine could not be read, so the script did not run`)
	assert.Empty(t, w.script.ran(), "the script did not start")
	assert.Nil(t, failed.ExitCode)
}

// A control plane that gives no secrets fails a run of a Routine granted some, and one with none runs as before.
func TestAControlPlaneWithoutTheVaultFailsAGrantedRun(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.runner = w.runnerWith("hypomnema-routine")
	sync := w.grant(w.hourly("sync", w.chat()), "shop-admin")

	_, err := w.runner.RunNow(t.Context(), sync.ID)
	require.NoError(t, err)

	failed := w.ended(sync.ID, 1, routinestore.RunFailed)
	assert.Equal(t, "this control plane gives a routine's script no secrets", failed.Error)
	assert.Empty(t, w.script.ran())

	none := w.grant(w.routine(sync.ID), "none")
	assert.Empty(t, none.Secrets, "none takes the grant back")

	w.clock.add(time.Hour)
	_, err = w.runner.RunNow(t.Context(), sync.ID)
	require.NoError(t, err)
	w.ended(sync.ID, 2, routinestore.RunSucceeded)
}

// An output the launcher kept whole has no value cut at its start: its first bytes are the script's own even when
// they are the last bytes of a granted value ("n" ends ya29.token, "M" a key), so a MEDIA line stays one.
func TestAWholeOutputIsNotMaskedAtItsStart(t *testing.T) {
	t.Parallel()

	w := secretsWorld(t)
	w.holds("key-m", map[string]string{"value": "sk-shop-key-M"})
	chat := w.chat()
	sync := w.grant(w.hourly("sync", chat), "shop-admin,google,key-m")

	w.script.then(exits("new orders: 5\n", 0))
	w.script.then(exits("MEDIA:/out/report.pdf\nDaily summary\n", 0))

	_, err := w.runner.RunNow(t.Context(), sync.ID)
	require.NoError(t, err)
	assert.Equal(t, "new orders: 5\n", w.ended(sync.ID, 1, routinestore.RunSucceeded).Output)

	_, err = w.runner.RunNow(t.Context(), sync.ID)
	require.NoError(t, err)
	assert.Equal(t, "MEDIA:/out/report.pdf\nDaily summary\n", w.ended(sync.ID, 2, routinestore.RunSucceeded).Output)
}

// An output the launcher cut keeps only its end, which may start with the end of a granted value: that part is
// masked too.
func TestACutOutputIsMaskedAtItsStart(t *testing.T) {
	t.Parallel()

	w := secretsWorld(t)
	sync := w.grant(w.hourly("sync", w.chat()), "shop-admin")

	w.script.mu.Lock()
	w.script.cut = true
	w.script.mu.Unlock()
	w.script.then(exits("p-1234 then sk-shop-1234\n", 0))

	_, err := w.runner.RunNow(t.Context(), sync.ID)
	require.NoError(t, err)
	assert.Equal(t, "*** then ***\n", w.ended(sync.ID, 1, routinestore.RunSucceeded).Output)
}

// A token set's scope is not secret (vault.KeyScope): the script gets it, and it is not masked in what it prints.
func TestATokenSetsScopeIsNotMasked(t *testing.T) {
	t.Parallel()

	w := secretsWorld(t)
	w.holds("mail", map[string]string{"access_token": "ya29.mail", "scope": "email"})
	sync := w.grant(w.hourly("sync", w.chat()), "mail")

	w.script.then(exits("sent email report with ya29.mail\n", 0))

	_, err := w.runner.RunNow(t.Context(), sync.ID)
	require.NoError(t, err)
	assert.Equal(t, "sent email report with ***\n", w.ended(sync.ID, 1, routinestore.RunSucceeded).Output)
	assert.Contains(t, w.script.secrets[0], routines.EnvSecret{Name: "HYPOMNEMA_SECRET_MAIL_SCOPE", Value: "email"})
}

// A Runner wired with the control plane's shared masker masks values already registered by other readers (even for a
// Routine with no granted secrets) and adds newly granted Routine secrets to that shared masker.
func TestRunnerSharesMaskerAcrossRunsAndOtherReaders(t *testing.T) {
	t.Parallel()

	w := secretsWorld(t)
	shared := secretmask.New()
	shared.Add("sk-bot-already-read")

	w.runner = routines.New(w.svc, w.svc.Routines(), routines.Config{
		Command: []string{"hypomnema-routine"}, Coordinator: w.pi, Owner: w.lark, Now: w.clock.Now,
		Exec: w.script.exec, Tokens: w.tokens, Secrets: w.vault, Mask: shared,
	})

	plain := w.hourly("plain", w.chat())
	w.script.then(exits("leaked sk-bot-already-read\n", 0))
	_, err := w.runner.RunNow(t.Context(), plain.ID)
	require.NoError(t, err)
	assert.Equal(t, "leaked ***\n", w.ended(plain.ID, 1, routinestore.RunSucceeded).Output)

	granted := w.grant(w.hourly("granted", w.chat()), "shop-admin")
	w.script.then(exits("ok sk-shop-1234\n", 0))
	_, err = w.runner.RunNow(t.Context(), granted.ID)
	require.NoError(t, err)
	assert.Equal(t, "ok ***\n", w.ended(granted.ID, 1, routinestore.RunSucceeded).Output)
	assert.Equal(t, "***", shared.String("sk-shop-1234"), "granted secret is registered on the shared masker")
}
