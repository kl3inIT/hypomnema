package orchestration

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agyquota"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

func TestEndGroupUsageCooldownOnlyReleasesItsGatewayTasks(t *testing.T) {
	t.Parallel()

	w, accounts := newAgyWorld(t, 1)
	ctx := t.Context()
	id := accounts[0].ID
	const gemini = "gemini-4-neon-high"
	const claude = "claude-opus-4-6"
	const route = "/v1/chat/completions"
	const provider = "agy-direct"

	_, err := w.s.Profiles().ApplyProvider(ctx, "",
		"name: "+provider+"\nkind: antigravity_subscription\nmodels: ["+gemini+", "+claude+"]\n")
	require.NoError(t, err)
	w.addNode("node_omp", 8, "omp")

	for ref, model := range map[string]string{"gemini-worker": gemini, "claude-worker": claude} {
		_, _, err := w.s.Profiles().ApplyProfile(ctx, "", "name: "+ref+"\ndescription: work\nruntime: omp\n"+
			"model: {provider: "+provider+", name: "+model+"}\n")
		require.NoError(t, err)
	}

	until := t0.Add(3 * time.Hour)
	gTask := w.waitOnTheGateway(NewTask{Ref: "gemini", Profile: "gemini-worker", Spec: "work"},
		route, provider+"/"+gemini, until)
	cTask := w.waitOnTheGateway(NewTask{Ref: "claude", Profile: "claude-worker", Spec: "work"},
		route, provider+"/"+claude, until)
	for _, group := range []agyquota.Group{agyquota.Gemini, agyquota.ThirdParty} {
		require.NoError(t, w.s.CoolAntigravityGroup(ctx, id, group, until, "quota exhausted"))
	}
	require.NotNil(t, gTask.NotBefore)
	require.NotNil(t, cTask.NotBefore)

	seen := GroupCooldown{Runtime: "antigravity", AccountRef: id, QuotaGroup: agyquota.Gemini,
		GroupRest: w.account(id).GroupCooling[agyquota.Gemini]}
	w.advance(time.Second)
	ended, err := w.s.EndGroupUsageCooldown(ctx, seen, func(string) bool { return true })
	require.NoError(t, err)
	assert.Equal(t, EndedCooldown{Models: []string{provider + "/" + gemini}, Tasks: []string{gTask.ID}}, ended)
	assert.Nil(t, w.task(gTask.ID).NotBefore)
	assert.Equal(t, cTask.NotBefore, w.task(cTask.ID).NotBefore)
	assert.Equal(t, map[string]int64{route + " " + provider + "/" + claude: until.UnixMilli()}, w.coolingRows())

	w.advance(time.Second)
	ended, err = w.s.AccountUsableAgain(ctx, "antigravity", id, w.clock.Now(), func(string) bool { return true })
	require.NoError(t, err)
	assert.Empty(t, ended.Models)
	assert.Empty(t, ended.Tasks)
	assert.Contains(t, w.coolingRows(), route+" "+provider+"/"+claude)

	created := w.schedule().Created
	require.Len(t, created, 1)
	assert.Equal(t, gTask.ID, w.dispatchOf(created[0]).TaskID)
}

func TestEndGroupUsageCooldownReleasesApprovedWriteWorkerHold(t *testing.T) {
	t.Parallel()

	w, accounts := newAgyWorld(t, 1)
	ctx := t.Context()
	id := accounts[0].ID
	const gemini = "gemini-4-neon-high"
	const claude = "claude-opus-4-6"

	_, err := w.s.Profiles().ApplyProvider(ctx, "",
		"name: ag\nkind: antigravity_subscription\nmodels: ["+gemini+", "+claude+"]\n")
	require.NoError(t, err)
	_, _, err = w.s.Profiles().ApplyProfile(ctx, "",
		"name: agy-claude\ndescription: d\nruntime: agy\nmodel: {provider: ag, name: "+claude+"}\n")
	require.NoError(t, err)

	until := t0.Add(3 * time.Hour)
	runAgyRateLimited := func(ref, profile string, resetsAt *time.Time) Task {
		task := w.tasks(NewTask{Ref: ref, Profile: profile, Spec: "work"})[0]
		out := w.schedule().Created
		require.Len(t, out, 1)
		d := w.dispatchOf(out[0])
		call := w.begin(d.ID)
		w.approveRequestOf(task.ID, d.ID, w.run.ID)
		require.NoError(t, w.finish(call, Outcome{
			Class:    FailureRateLimited,
			Result:   Result{CoolingCode: CoolingUsageLimit, Summary: "quota exhausted"},
			ResetsAt: resetsAt,
		}))
		return w.task(task.ID)
	}

	gTask := runAgyRateLimited("gemini-worker", "agy-worker", &until)
	cTask := runAgyRateLimited("claude-worker", "agy-claude", &until)
	require.NotNil(t, gTask.NotBefore)
	require.NotNil(t, cTask.NotBefore)
	assert.Equal(t, until, *gTask.NotBefore)
	assert.Equal(t, until, *cTask.NotBefore)
	require.Empty(t, w.schedule().Created)

	seen := GroupCooldown{Runtime: "antigravity", AccountRef: id, QuotaGroup: agyquota.Gemini,
		GroupRest: w.account(id).GroupCooling[agyquota.Gemini]}
	w.advance(time.Second)
	ended, err := w.s.EndGroupUsageCooldown(ctx, seen, func(string) bool { return false })
	require.NoError(t, err)
	assert.Equal(t, EndedCooldown{Tasks: []string{gTask.ID}}, ended)
	assert.Nil(t, w.task(gTask.ID).NotBefore)
	assert.Equal(t, until, *w.task(cTask.ID).NotBefore)

	created := w.schedule().Created
	require.Len(t, created, 1)
	assert.Equal(t, gTask.ID, w.dispatchOf(created[0]).TaskID)
	assert.Equal(t, gemini, w.dispatchOf(created[0]).Model)

	// Without an explicit reset time, dispatches.resets_at is NULL while tasks.not_before holds UsageLimitCooldown.
	call := w.begin(created[0])
	require.NoError(t, w.finish(call, Outcome{
		Class:  FailureRateLimited,
		Result: Result{CoolingCode: CoolingUsageLimit, Summary: "quota exhausted"},
	}))
	require.NotNil(t, w.task(gTask.ID).NotBefore)
	seen = GroupCooldown{Runtime: "antigravity", AccountRef: id, QuotaGroup: agyquota.Gemini,
		GroupRest: w.account(id).GroupCooling[agyquota.Gemini]}
	w.advance(time.Second)
	ended, err = w.s.EndGroupUsageCooldown(ctx, seen, func(string) bool { return true })
	require.NoError(t, err)
	assert.Equal(t, EndedCooldown{Tasks: []string{gTask.ID}}, ended)
	assert.Nil(t, w.task(gTask.ID).NotBefore)
	assert.Equal(t, until, *w.task(cTask.ID).NotBefore)
}

// The group's rest keeps the latest reset, so a worker hold set by an earlier refusal names another time.
func TestEndGroupUsageCooldownReleasesWorkerHoldsWithOtherResets(t *testing.T) {
	t.Parallel()

	w, accounts := newAgyWorld(t, 1)
	ctx := t.Context()
	id := accounts[0].ID
	const claude = "claude-opus-4-6"

	_, err := w.s.Profiles().ApplyProvider(ctx, "",
		"name: ag\nkind: antigravity_subscription\nmodels: [gemini-4-neon-high, "+claude+"]\n")
	require.NoError(t, err)
	_, _, err = w.s.Profiles().ApplyProfile(ctx, "",
		"name: agy-claude\ndescription: d\nruntime: agy\nmodel: {provider: ag, name: "+claude+"}\n")
	require.NoError(t, err)

	until := t0.Add(3 * time.Hour)
	hold := func(ref, profile string) Task {
		task := w.tasks(NewTask{Ref: ref, Profile: profile, Spec: "work"})[0]
		out := w.schedule().Created
		require.Len(t, out, 1)
		call := w.begin(out[0])
		w.approveRequestOf(task.ID, out[0], w.run.ID)
		require.NoError(t, w.finish(call, Outcome{
			Class:    FailureRateLimited,
			Result:   Result{CoolingCode: CoolingUsageLimit, Summary: "quota exhausted"},
			ResetsAt: &until,
		}))
		return w.task(task.ID)
	}
	gTask, cTask := hold("gemini-worker", "agy-worker"), hold("claude-worker", "agy-claude")
	require.Equal(t, until, *gTask.NotBefore)
	require.Equal(t, until, *cTask.NotBefore)

	later := until.Add(time.Minute)
	for _, group := range []agyquota.Group{agyquota.Gemini, agyquota.ThirdParty} {
		require.NoError(t, w.s.CoolAntigravityGroup(ctx, id, group, later, "quota exhausted"))
	}
	seen := GroupCooldown{Runtime: "antigravity", AccountRef: id, QuotaGroup: agyquota.Gemini,
		GroupRest: w.account(id).GroupCooling[agyquota.Gemini]}
	require.Equal(t, later, seen.Until)

	w.advance(time.Second)
	ended, err := w.s.EndGroupUsageCooldown(ctx, seen, func(string) bool { return true })
	require.NoError(t, err)
	assert.Equal(t, EndedCooldown{Tasks: []string{gTask.ID}}, ended)
	assert.Nil(t, w.task(gTask.ID).NotBefore)
	assert.Equal(t, until, *w.task(cTask.ID).NotBefore)

	created := w.schedule().Created
	require.Len(t, created, 1)
	assert.Equal(t, gTask.ID, w.dispatchOf(created[0]).TaskID)
}

func TestAntigravityComboFreedSinceRespectsQuotaGroup(t *testing.T) {
	t.Parallel()

	w, accounts := newAgyWorld(t, 1)
	ctx := t.Context()
	id := accounts[0].ID
	const gemini = "gemini-4-neon-high"
	const claude = "claude-opus-4-6"
	const provider = "agy-direct"
	const combo = "agy-claude-combo"
	const route = "/v1/chat/completions"

	_, err := w.s.Profiles().ApplyProvider(ctx, "",
		"name: "+provider+"\nkind: antigravity_subscription\nmodels: ["+gemini+", "+claude+"]\n")
	require.NoError(t, err)
	_, err = w.s.Profiles().ApplyProvider(ctx, "", "name: model-gateway\nkind: model_gateway\n")
	require.NoError(t, err)
	gw := modelgateway.New(w.db, w.clock, platform.NewID,
		func(ctx context.Context, name string) (modelgateway.ProviderInfo, error) {
			p, err := w.s.Profiles().GetProvider(ctx, name)
			return modelgateway.ProviderInfo{Name: p.Name, Kind: p.Kind, Models: p.Models,
				BaseURL: p.BaseURL, APIKeyRef: p.APIKeyRef}, err
		}, func(context.Context, string) (string, error) { return "test-api-key", nil })
	_, err = gw.ApplyModel(ctx, "name: "+combo+"\ntargets:\n  - {provider: "+provider+", model: "+claude+"}\n")
	require.NoError(t, err)

	w.addNode("node_omp", 8, "omp")
	_, _, err = w.s.Profiles().ApplyProfile(ctx, "", "name: combo-worker\ndescription: work\nruntime: omp\n"+
		"model: {provider: model-gateway, name: "+combo+"}\n")
	require.NoError(t, err)

	waitUntil := t0.Add(2 * time.Hour)
	groupUntil := t0.Add(3 * time.Hour)
	task := w.waitOnTheGateway(NewTask{Ref: "combo", Profile: "combo-worker", Spec: "work"}, route, combo, waitUntil)
	for _, group := range []agyquota.Group{agyquota.Gemini, agyquota.ThirdParty} {
		require.NoError(t, w.s.CoolAntigravityGroup(ctx, id, group, groupUntil, "quota exhausted"))
	}
	require.NotNil(t, task.NotBefore)
	require.Empty(t, w.schedule().Created)

	// Releasing Gemini while ThirdParty still rests must NOT wake a Claude-only combo.
	w.advance(time.Second)
	seenGemini := GroupCooldown{Runtime: "antigravity", AccountRef: id, QuotaGroup: agyquota.Gemini,
		GroupRest: w.account(id).GroupCooling[agyquota.Gemini]}
	_, err = w.s.EndGroupUsageCooldown(ctx, seenGemini, func(string) bool { return true })
	require.NoError(t, err)
	assert.Empty(t, w.schedule().Created)

	// Re-cool Gemini, then release ThirdParty: freedSince must see the combo's Claude target is free.
	require.NoError(t, w.s.CoolAntigravityGroup(ctx, id, agyquota.Gemini, t0.Add(4*time.Hour), "quota exhausted"))
	w.advance(time.Second)
	seenThirdParty := GroupCooldown{Runtime: "antigravity", AccountRef: id, QuotaGroup: agyquota.ThirdParty,
		GroupRest: w.account(id).GroupCooling[agyquota.ThirdParty]}
	_, err = w.s.EndGroupUsageCooldown(ctx, seenThirdParty, func(string) bool { return true })
	require.NoError(t, err)

	created := w.schedule().Created
	require.Len(t, created, 1, "waiting=%q", w.task(task.ID).WaitingReason)
	assert.Equal(t, task.ID, w.dispatchOf(created[0]).TaskID)
}
