package orchestration

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

func roleWorld(t *testing.T) *world {
	t.Helper()
	w := newSeedWorld(t)
	ctx := t.Context()
	require.NoError(t, w.s.DrainNode(ctx, w.node.ID))
	w.node = w.addNode("node_roles", 12, "claude", "codex", "omp")
	w.gatewayAccount("claude")
	w.gatewayAccount("codex")
	w.gatewayAccount(OpenCodeGoRuntime)
	_, err := w.s.Profiles().AddProviderModels(ctx, "codex-subscription", []string{"gpt-6.2-sol"})
	require.NoError(t, err)
	_, err = w.s.Profiles().AddProviderModels(ctx, "opencode-go", []string{"deepseek-v4.1-flash", "glm-5.3-flash",
		"hy4-flash-free", "hungerg-free"})
	require.NoError(t, err)
	for _, role := range profilestore.Roles {
		_, _, err := w.s.Profiles().ApplyProfile(ctx, role, "name: "+role+"\ndescription: role\n")
		require.NoError(t, err)
	}
	return w
}

func TestRoleMatrixRoutesKindsAndValidatesAtomically(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	ctx := t.Context()
	source, err := w.s.Profiles().RoleRouting(ctx)
	require.NoError(t, err)
	require.NoError(t, w.s.Profiles().ApplyRoleRouting(ctx, source))
	require.ErrorIs(t, w.s.Profiles().ApplyRoleRouting(ctx, strings.ReplaceAll(source, "gpt-6.2-sol", "unknown-model")),
		ErrInvalid)
	kept, err := w.s.Profiles().RoleRouting(ctx)
	require.NoError(t, err)
	assert.Equal(t, source, kept)
	_, err = w.s.CreateTasks(ctx, w.run.ID, []NewTask{{Ref: "invalid", Kind: "large", Spec: "test"}})
	require.ErrorIs(t, err, ErrInvalid)
	_, err = w.s.CreateTasks(ctx, w.run.ID, []NewTask{{Ref: "review", Profile: "reviewer", Spec: "test"}})
	require.ErrorIs(t, err, ErrInvalid)

	tasks := w.tasks(
		NewTask{Ref: "broad", Kind: "broad", Spec: "broad"},
		NewTask{Ref: "narrow", Kind: "narrow", Spec: "narrow"},
		NewTask{Ref: "quick", Kind: "quick", Spec: "quick"},
		NewTask{Ref: "design", Kind: "quick", Profile: "architect", Spec: "design"},
		NewTask{Ref: "explore", Kind: "narrow", Profile: "explorer", Spec: "explore"},
	)
	// Each role's default effort (issue #2155): the implementer medium on broad and narrow, every quick low, the
	// explorer low.
	want := [][2]string{
		{"claude-subscription/claude-opus-5-5", "medium"},
		{"codex-subscription/gpt-6.2-sol", "medium"},
		{"claude-subscription/claude-sonnet-5-5", "low"},
		{"claude-subscription/claude-opus-5-5", "low"},
		{"claude-subscription/claude-sonnet-5-5", "low"},
	}
	assert.Equal(t, "broad", tasks[0].Kind)
	require.Len(t, w.schedule().Created, len(tasks))
	for index, task := range tasks {
		dispatch, err := w.s.LatestDispatch(ctx, task.ID)
		require.NoError(t, err)
		assert.Equal(t, want[index][0], dispatch.Model)
		assert.Equal(t, want[index][1], dispatch.Effort)
		require.NotNil(t, dispatch.ChainEntry)
		assert.Equal(t, 1, *dispatch.ChainEntry)
		require.NoError(t, w.finish(w.begin(dispatch.ID), success(task.Spec)))
	}

	reviews := w.tasks(
		NewTask{Ref: "review-plan", Profile: "reviewer", ReviewOf: tasks[3].ID, Spec: "plan review"},
		NewTask{Ref: "review-code", Profile: "reviewer", Kind: "narrow", ReviewOf: tasks[1].ID, Spec: "review"},
	)
	require.Len(t, w.schedule().Created, len(reviews))
	for index, task := range reviews {
		dispatch, err := w.s.LatestDispatch(ctx, task.ID)
		require.NoError(t, err)
		assert.Equal(t, want[1-index][0], dispatch.Model)
		assert.Equal(t, "xhigh", dispatch.Effort, "the reviewer's default")
	}
}

// Scenario (issue #1336, review of PR #1344): a reviewer Task of a review_of runs down the role's chain even when the
// reviewer profile names its own runtime and effort, so it takes the role's effort, as it did before profiles had
// fallbacks, and is offered as the role.
func TestAReviewOfTakesTheRolesEffortOverItsProfiles(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	ctx := t.Context()
	_, _, err := w.s.Profiles().ApplyProfile(ctx, "reviewer", "name: reviewer\ndescription: d\nruntime: claude\n"+
		"model: {provider: claude-subscription, name: claude-sonnet-5-5, effort: low}\n")
	require.NoError(t, err)
	author := w.tasks(NewTask{Ref: "author", Kind: "narrow", Spec: "code"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	require.NoError(t, w.finish(w.begin(created[0]), success("code")))

	w.tasks(NewTask{Ref: "review", Profile: "reviewer", Kind: "narrow", ReviewOf: author.ID, Spec: "review"})
	created = w.schedule().Created
	require.Len(t, created, 1)
	review := w.dispatchOf(created[0])
	assert.Equal(t, "claude-subscription/claude-opus-5-5", review.Model)
	assert.Equal(t, "xhigh", review.Effort, "the role's effort, not the profile's")
	row, err := w.s.read().GetDispatch(ctx, review.ID)
	require.NoError(t, err)
	offer, err := offerOf(ctx, w.s.read(), row)
	require.NoError(t, err)
	assert.True(t, offer.RoleRouted)
}

func TestRoleHandoffPinsEntryAndSharesMemory(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	ctx := t.Context()
	_, err := w.s.Memories().SetAgentMemory(ctx, "implementer", "Shared role fact.")
	require.NoError(t, err)
	task := w.tasks(NewTask{Ref: "role", Kind: "broad", Spec: "make the change"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	first := w.dispatchOf(created[0])
	firstCall := w.begin(first.ID)
	firstConv := w.conversation(first.ConversationID)
	key := "gwk_role_first"
	w.gatewayKey(key, first.ID)
	w.gatewayRequest("usage_role_first", key, true)
	end := t0.Add(time.Hour)
	w.gatewayCooling("/v1/messages", first.Model, end)
	require.NoError(t, w.finish(firstCall, Outcome{Class: FailureRateLimited, ResetsAt: &end}))
	created = w.schedule().Created
	require.Len(t, created, 1, "wait: %s", w.task(task.ID).WaitingReason)
	second := w.dispatchOf(created[0])
	require.NotNil(t, second.ChainEntry)
	assert.Equal(t, 2, *second.ChainEntry)
	assert.Equal(t, "codex-subscription/gpt-6.2-sol", second.Model)
	assert.Equal(t, first.ProfileVersionID, second.ProfileVersionID)
	assert.True(t, second.Handoff)
	assert.Equal(t, firstConv.Worktree, w.conversation(second.ConversationID).Worktree)
	row, err := w.s.read().GetDispatch(ctx, second.ID)
	require.NoError(t, err)
	offer, err := offerOf(ctx, w.s.read(), row)
	require.NoError(t, err)
	assert.Equal(t, "[2026-11-07] Shared role fact.", offer.Memory, "the entry as written on t0")
	assert.True(t, offer.RoleRouted, "a role's backup is still the role")
	require.NoError(t, w.finish(w.begin(second.ID), success("done")))
	metrics, err := w.s.RoleMetrics(ctx, time.Time{})
	require.NoError(t, err)
	require.Len(t, metrics, 2)
	assert.Equal(t, int64(1), metrics[0].Attempts)
	assert.Equal(t, int64(0), metrics[0].Failed, "a rate-limited Dispatch moved on; it did not fail (issue #2627)")
	assert.Equal(t, int64(1), metrics[0].RateLimited)
	for _, m := range metrics {
		assert.Equal(t, m.Attempts, m.Succeeded+m.Failed+m.RateLimited+m.Canceled+m.Other, "%+v", m)
	}
	assert.Equal(t, int64(2000), metrics[0].CostMicros)
	assert.Equal(t, int64(1), metrics[1].Succeeded)
	assert.Equal(t, "implementer", metrics[1].Role)
	assert.Equal(t, "broad", metrics[1].Kind)

	w.advance(time.Hour)
	w.alive(w.node)
	_, err = w.s.FollowUpTask(ctx, task.ID, AddressOwner, "verify again")
	require.NoError(t, err)
	created = w.schedule().Created
	require.Len(t, created, 1)
	continued := w.dispatchOf(created[0])
	assert.Equal(t, second.ChainEntry, continued.ChainEntry)
	assert.Equal(t, second.ConversationID, continued.ConversationID)
	assert.Equal(t, second.Model, continued.Model)
	assert.False(t, continued.Handoff)
}

// Scenario (issue #2627): a worker that reported a failure is a real failure in the role metrics, unlike a Dispatch
// whose account hit a limit, which moved on.
func TestRoleMetricsCountAWorkerErrorAsFailed(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	w.tasks(NewTask{Ref: "role", Kind: "narrow", Runtime: "codex", Spec: "work"})
	created := w.schedule().Created
	require.Len(t, created, 1)
	require.NoError(t, w.finish(w.begin(created[0]), Outcome{Class: FailureWorkerError}))
	metrics, err := w.s.RoleMetrics(t.Context(), time.Time{})
	require.NoError(t, err)
	require.Len(t, metrics, 1)
	assert.Equal(t, int64(1), metrics[0].Attempts)
	assert.Equal(t, int64(1), metrics[0].Failed)
	assert.Equal(t, int64(0), metrics[0].RateLimited)
}

// Scenario (issue #2644): an account refused for good (cooling code auth) is reported as rate_limited by its worker,
// but hit no limit: as the chain's retry budget (limited), the role metrics count it as failed, not as moved on.
func TestRoleMetricsCountAnAccountRefusedForGoodAsFailed(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	w.tasks(NewTask{Ref: "role", Kind: "narrow", Runtime: "codex", Spec: "work"})
	created := w.schedule().Created
	require.Len(t, created, 1)
	require.NoError(t, w.finish(w.begin(created[0]), Outcome{Class: FailureRateLimited,
		Result: Result{Summary: "account disabled", CoolingCode: CoolingAuth}}))
	metrics, err := w.s.RoleMetrics(t.Context(), time.Time{})
	require.NoError(t, err)
	require.Len(t, metrics, 1)
	assert.Equal(t, [3]int64{1, 1, 0}, [3]int64{metrics[0].Attempts, metrics[0].Failed, metrics[0].RateLimited})
}

func TestRoleRoutingWaitsForPinsAndReportsMissingModels(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	ctx := t.Context()
	w.gatewayCooling("/v1/messages", "claude-subscription/claude-opus-5-5", t0.Add(time.Hour))
	tasks := w.tasks(
		NewTask{Ref: "strict", Runtime: "claude", Spec: "wait"},
		NewTask{Ref: "default", Spec: "fall back"},
	)
	created := w.schedule().Created
	require.Len(t, created, 1)
	dispatch := w.dispatchOf(created[0])
	assert.Equal(t, tasks[1].ID, dispatch.TaskID)
	wantReason := "no account free for claude-subscription/claude-opus-5-5 until " +
		t0.Add(time.Hour).Format(time.RFC3339) + "\nclaude-subscription/claude-opus-5-5: " + pinnedRuntimeWait
	assert.Equal(t, wantReason, w.task(tasks[0].ID).WaitingReason)
	assert.Equal(t, "codex", dispatch.Runtime)
	assert.False(t, dispatch.Handoff)

	require.NoError(t, w.s.write(ctx, func(q *store.Queries, _ int64) error {
		return q.SetRoleRouting(ctx, strings.ReplaceAll(profilestore.DefaultRoleRouting, "gpt-6.2-sol", "missing-model"))
	}))
	missing := w.tasks(NewTask{Ref: "missing", Kind: "narrow", Spec: "do not substitute"})[0]
	assert.Empty(t, w.schedule().Created)
	assert.Contains(t, w.task(missing.ID).WaitingReason, "missing-model")
}

// Scenario (issue #1437): Tencent's Hy models are a known vendor, so Hy4 flash Free can end the reviewer's chain,
// and a chain with a model of unknown vendor is still refused.
func TestReviewerChainAcceptsHy4AndStillRefusesAnUnknownVendor(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	ctx := t.Context()
	source, err := w.s.Profiles().RoleRouting(ctx)
	require.NoError(t, err)
	assert.Contains(t, source, "model: hy4-flash-free")
	require.NoError(t, w.s.Profiles().ApplyRoleRouting(ctx, source))
	unknown := strings.ReplaceAll(source, "hy4-flash-free", "hungerg-free")
	require.ErrorIs(t, w.s.Profiles().ApplyRoleRouting(ctx, unknown), ErrInvalid)
}

func TestModelVendorKnowsTencentsHyModels(t *testing.T) {
	t.Parallel()
	for _, model := range []string{
		"hy3", "hy4", "hy4-preview", "hy4-flash-free", "opencode-go/hy4-flash-free", "tencent/hy4-flash",
	} {
		assert.Equal(t, "tencent", profilestore.ModelVendor("omp", model), model)
	}
	for _, model := range []string{"hypernova-1", "hungerg-free", "hy", "hy40", ""} {
		assert.Empty(t, profilestore.ModelVendor("omp", model), model)
	}
}

// Scenario (issue #997): a reviewer on a Gemini model was refused because no Google model had a vendor. Each family
// the gateway serves today (hypomnema models list, 2026-12-04) gets its maker; a name that tells nothing stays "".
func TestModelVendorKnowsTheFamiliesTheGatewayServes(t *testing.T) {
	t.Parallel()
	for model, vendor := range map[string]string{
		"antigravity-subscription/gemini-4-neon-high":   "google",
		"gemini-3.8-flash-tiered":                       "google",
		"antigravity-subscription/claude-opus-5-5-high": "anthropic",
		"gpt-oss-120b":                      "openai",
		"qwen3-coder":                       "alibaba",
		"Qwen/Qwen3-235B":                   "alibaba",
		"qwen4-max":                         "alibaba",
		"kimi-k3":                           "moonshot",
		"minimax-m3":                        "minimax",
		"mimo-v3":                           "xiaomi",
		"nemotron-4-ultra":                  "nvidia",
		"grok-5":                            "xai",
		"longcat-flash":                     "meituan",
		"muse-ember-1.1-free":               "meta",
		"opencode-free/muse-ember-1.1-free": "meta",
		"muse-spark-1.3":                    "meta",
	} {
		assert.Equal(t, vendor, profilestore.ModelVendor("omp", model), model)
	}
	for _, model := range []string{"iceman", "seaglass", "musescribe"} {
		assert.Empty(t, profilestore.ModelVendor("omp", model), model)
	}
}

// Scenario (issues #2680, #2744): a reviewer chain naming a Qoder alias was refused because ModelVendor returned ""
// for it. The aliases of 9router's Qoder registry name their makers; Qoder's own tiers are vendor qoder (owner,
// 2026-12-14), so the free efficient tier makes a reviewer chain with one other vendor; smodel and cmodel stay unknown.
func TestReviewerChainAcceptsQoderEfficientButStillRefusesSmodel(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	ctx := t.Context()
	_, err := w.s.Profiles().AddProviderModels(ctx, "qoder", []string{"efficient", "smodel"})
	require.NoError(t, err)
	source, err := w.s.Profiles().RoleRouting(ctx)
	require.NoError(t, err)
	entry := "{runtime: omp, provider: qoder, model: efficient}"
	withQoder := strings.Replace(source,
		"- {runtime: omp, provider: opencode-go, model: hy4-flash-free}",
		"- "+entry, 1)
	assert.Contains(t, withQoder, entry)
	require.NoError(t, w.s.Profiles().ApplyRoleRouting(ctx, withQoder))
	withSmodel := strings.Replace(withQoder, entry, "{runtime: omp, provider: qoder, model: smodel}", 1)
	err = w.s.Profiles().ApplyRoleRouting(ctx, withSmodel)
	require.ErrorIs(t, err, ErrInvalid)
	assert.Contains(t, err.Error(), "reviewer/broad needs at least two identified vendors")
}

func TestModelVendorKnowsQodersAliases(t *testing.T) {
	t.Parallel()
	for model, vendor := range map[string]string{
		"qmodel_38max":       "alibaba",
		"qmodel_latest":      "alibaba",
		"qmodel":             "alibaba",
		"qfmodel":            "alibaba",
		"qoder/qmodel_38max": "alibaba",
		"kmodel_latest":      "moonshot",
		"kmodel":             "moonshot",
		"gmodel":             "zai",
		"gfmodel":            "zai",
		"dmodel":             "deepseek",
		"dfmodel":            "deepseek",
		"mmodel":             "minimax",
	} {
		assert.Equal(t, vendor, profilestore.ModelVendor("omp", model), model)
	}
	for _, tier := range []string{"efficient", "auto", "ultimate", "performance", "lite"} {
		assert.Equal(t, "qoder", profilestore.ModelVendor("omp", "qoder/"+tier), tier)
		entry := profilestore.RoleEntry{Runtime: "omp", Provider: "qoder", Model: tier}
		assert.Equal(t, "qoder", profilestore.EntryVendor(entry), tier)
	}
	for _, model := range []string{"qoder/smodel", "qoder/cmodel", "smodel", "cmodel", "efficient", "auto", "lite",
		"openrouter/auto", "qodercli/auto"} {
		assert.Empty(t, profilestore.ModelVendor("omp", model), model)
	}
	for _, model := range []string{"auto", "openrouter/auto"} {
		entry := profilestore.RoleEntry{Runtime: "omp", Provider: "openrouter", Model: model}
		assert.Empty(t, profilestore.EntryVendor(entry), model)
	}
}

func TestReviewFallsToHy4WhenTheOtherVendorsCannotRun(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	author := w.tasks(NewTask{Ref: "author", Kind: "narrow", Spec: "code"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	require.NoError(t, w.finish(w.begin(created[0]), success("code")))
	w.tasks(NewTask{Ref: "review", Profile: "reviewer", Kind: "narrow", ReviewOf: author.ID, Spec: "review"})
	created = w.schedule().Created
	require.Len(t, created, 1)
	first := w.dispatchOf(created[0])
	require.Equal(t, "claude", first.Runtime, "the author ran on Codex, so its vendor is skipped")
	w.gatewayCooling("/v1/messages", first.Model, t0.Add(time.Hour))
	require.NoError(t, w.finish(w.begin(first.ID), Outcome{Class: FailureRateLimited}))
	created = w.schedule().Created
	require.Len(t, created, 1)
	second := w.dispatchOf(created[0])
	require.Equal(t, "opencode-go/deepseek-v4.1-flash", second.Model)
	require.NoError(t, w.finish(w.begin(second.ID), Outcome{Class: FailureRateLimited}))
	created = w.schedule().Created
	require.Len(t, created, 1)
	last := w.dispatchOf(created[0])
	assert.Equal(t, "opencode-go/hy4-flash-free", last.Model)
	require.NotNil(t, last.ChainEntry)
	assert.Equal(t, 3, *last.ChainEntry, "counted in the chain without the author's vendor")
}

// Scenario (issue #1844): a Task with a model and no runtime takes the runtime its role routing pairs with that
// provider and model, falling back to the chain's first runtime CheckModelTx accepts only when no entry has it.
func TestTaskModelWithoutRuntimeTakesPairedRoutingRuntime(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	ctx := t.Context()
	_, err := w.s.Profiles().AddProviderModels(ctx, "claude-subscription", []string{"claude-haiku-5-5"})
	require.NoError(t, err)
	_, err = w.s.Profiles().AddProviderModels(ctx, "opencode-go", []string{"deepseek-v4.2-unrouted"})
	require.NoError(t, err)

	cases := []struct {
		name        string
		task        NewTask
		wantRuntime string
		wantModel   string
	}{
		{
			name: "implementer broad pairs opencode-go/deepseek-v4.1-flash with omp",
			task: NewTask{
				Ref: "broad-omp", Profile: "implementer", Kind: "broad",
				Model: "opencode-go/deepseek-v4.1-flash", Spec: "work",
			},
			wantRuntime: "omp",
			wantModel:   "opencode-go/deepseek-v4.1-flash",
		},
		{
			name: "implementer broad pairs codex-subscription/gpt-6.2-sol with codex",
			task: NewTask{
				Ref: "broad-codex", Profile: "implementer", Kind: "broad",
				Model: "codex-subscription/gpt-6.2-sol", Spec: "work",
			},
			wantRuntime: "codex",
			wantModel:   "codex-subscription/gpt-6.2-sol",
		},
		{
			name: "implementer narrow pairs claude-subscription/claude-opus-5-5 with claude",
			task: NewTask{
				Ref: "narrow-claude", Profile: "implementer", Kind: "narrow",
				Model: "claude-subscription/claude-opus-5-5", Spec: "work",
			},
			wantRuntime: "claude",
			wantModel:   "claude-subscription/claude-opus-5-5",
		},
		{
			name: "architect broad pairs opencode-go/deepseek-v4.1-flash from other role with omp",
			task: NewTask{
				Ref: "architect-omp", Profile: "architect", Kind: "broad",
				Model: "opencode-go/deepseek-v4.1-flash", Spec: "design",
			},
			wantRuntime: "omp",
			wantModel:   "opencode-go/deepseek-v4.1-flash",
		},
		{
			name: "unrouted model skips incompatible first runtime and picks next accepted runtime",
			task: NewTask{
				Ref: "fallback-claude", Profile: "implementer", Kind: "narrow",
				Model: "claude-subscription/claude-haiku-5-5", Spec: "work",
			},
			wantRuntime: "claude",
			wantModel:   "claude-subscription/claude-haiku-5-5",
		},
		{
			name: "unrouted gateway model falls back to chain first accepted runtime",
			task: NewTask{
				Ref: "fallback-first", Profile: "implementer", Kind: "broad",
				Model: "opencode-go/deepseek-v4.2-unrouted", Spec: "work",
			},
			wantRuntime: "claude",
			wantModel:   "opencode-go/deepseek-v4.2-unrouted",
		},
		{
			name: "explicit runtime overrides routing pairing",
			task: NewTask{
				Ref: "explicit-claude", Profile: "implementer", Kind: "broad",
				Runtime: "claude", Model: "opencode-go/deepseek-v4.1-flash", Spec: "work",
			},
			wantRuntime: "claude",
			wantModel:   "opencode-go/deepseek-v4.1-flash",
		},
	}

	inputs := make([]NewTask, len(cases))
	for i, tc := range cases {
		inputs[i] = tc.task
	}
	tasks := w.tasks(inputs...)
	require.Len(t, w.schedule().Created, len(tasks))
	for i, tc := range cases {
		dispatch, err := w.s.LatestDispatch(ctx, tasks[i].ID)
		require.NoError(t, err, tc.name)
		assert.Equal(t, tc.wantRuntime, dispatch.Runtime, tc.name)
		assert.Equal(t, tc.wantModel, dispatch.Model, tc.name)
		assert.Equal(t, tc.wantRuntime, w.conversation(dispatch.ConversationID).Runtime, tc.name)
	}

	// Bare model without provider is still rejected.
	_, err = w.s.CreateTasks(ctx, w.run.ID, []NewTask{{
		Ref: "bare", Profile: "implementer", Kind: "broad", Model: "deepseek-v4.1-flash", Spec: "work",
	}})
	require.ErrorIs(t, err, ErrInvalid)

	// Reviewer with a model from the author's vendor is still rejected.
	authorDispatch, err := w.s.LatestDispatch(ctx, tasks[1].ID)
	require.NoError(t, err)
	require.NoError(t, w.finish(w.begin(authorDispatch.ID), success("done")))
	_, err = w.s.CreateTasks(ctx, w.run.ID, []NewTask{{
		Ref: "same-vendor", Profile: "reviewer", Kind: "broad", ReviewOf: tasks[1].ID,
		Model: "codex-subscription/gpt-6.2-sol", Spec: "review",
	}})
	require.ErrorIs(t, err, ErrInvalid)
}

// Scenario (issue #2155): each entry of a role's chain carries its own effort, and a Dispatch of each runtime runs
// with its entry's: the one the entry names, else its role's default, normalized to what the runtime and model take.
// An Antigravity variant runs at the level its name states, which agy, with no effort flag, cannot be told; a Task
// that names its own effort still overrides the entry's.
func TestADispatchOfEachRuntimeRunsWithItsEntrysEffort(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	ctx := t.Context()
	w.addNode("node_agy", 4, "agy")
	_, err := w.s.Profiles().AddProviderModels(ctx, "antigravity-subscription", []string{"gemini-4-neon-medium"})
	require.NoError(t, err)
	_, err = w.s.SaveAccountLogin(ctx, AccountLogin{Runtime: "antigravity", ExternalID: "ag", Email: "ag@example.com"},
		func(id string) string { return "vault:account-" + id })
	require.NoError(t, err)
	require.NoError(t, w.s.Profiles().ApplyRoleRouting(ctx, `implementer:
  broad: [{runtime: claude, provider: claude-subscription, model: claude-opus-5-5, effort: high}]
  narrow: [{runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}]
  quick: [{runtime: omp, provider: opencode-go, model: deepseek-v4.1-flash, effort: max}]
architect:
  broad: &deepseek [{runtime: omp, provider: opencode-go, model: deepseek-v4.1-flash}]
  narrow: *deepseek
  quick: *deepseek
explorer:
  broad: &variant [{runtime: agy, provider: antigravity-subscription, model: gemini-4-neon-medium}]
  narrow: *variant
  quick: *variant
reviewer:
  broad: &review
    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol, effort: xhigh}
    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}
  narrow: *review
  quick: *review
`))

	tasks := w.tasks(
		NewTask{Ref: "claude", Kind: "broad", Spec: "claude"},
		NewTask{Ref: "codex", Kind: "narrow", Spec: "codex"},
		NewTask{Ref: "omp", Kind: "quick", Spec: "omp"},
		NewTask{Ref: "omp-default", Profile: "architect", Spec: "omp default"},
		NewTask{Ref: "agy", Profile: "explorer", Spec: "agy"},
		NewTask{Ref: "own", Kind: "narrow", Effort: "low", Spec: "own effort"},
		NewTask{Ref: "agy-own", Profile: "explorer", Effort: "high", Spec: "agy own effort"},
	)
	want := []struct{ runtime, model, effort, why string }{
		{"claude", "claude-subscription/claude-opus-5-5", "high", "the entry's own effort"},
		{"codex", "codex-subscription/gpt-6.2-sol", "medium", "the implementer's default"},
		{"omp", "opencode-go/deepseek-v4.1-flash", "max", "the entry's own effort"},
		{"omp", "opencode-go/deepseek-v4.1-flash", "high", "the architect's xhigh, which the model lacks"},
		{"agy", "gemini-4-neon-medium", "medium", "the level the variant's name states"},
		{"codex", "codex-subscription/gpt-6.2-sol", "low", "the Task's own effort"},
		{"agy", "gemini-4-neon-medium", "medium", "a variant's level, whatever the Task asks"},
	}
	require.Len(t, w.schedule().Created, len(tasks))
	for index, task := range tasks {
		dispatch, err := w.s.LatestDispatch(ctx, task.ID)
		require.NoError(t, err)
		assert.Equal(t, want[index].runtime, w.conversation(dispatch.ConversationID).Runtime, task.Spec)
		assert.Equal(t, want[index].model, dispatch.Model, task.Spec)
		assert.Equal(t, want[index].effort, dispatch.Effort, "%s: %s", task.Spec, want[index].why)
	}
}

// Scenario (issue #2155, review of PR #2169): an OpenCode entry takes no effort, as opencode is given none
// (node/acp prepareOpencode). Its Dispatch runs with no effort whatever its role's default is, and an entry that names
// one is refused when the routing is applied.
func TestAnOpenCodeEntryRunsWithNoEffortAndRefusesOne(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	ctx := t.Context()
	w.addNode("node_opencode", 4, "opencode")
	routing := `implementer:
  broad: [{runtime: opencode, provider: opencode-go, model: deepseek-v4.1-flash}]
  narrow: &codex [{runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}]
  quick: *codex
architect: {broad: *codex, narrow: *codex, quick: *codex}
explorer: {broad: *codex, narrow: *codex, quick: *codex}
reviewer:
  broad: &review
    - {runtime: codex, provider: codex-subscription, model: gpt-6.2-sol}
    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5}
  narrow: *review
  quick: *review
`
	require.NoError(t, w.s.Profiles().ApplyRoleRouting(ctx, routing))

	tasks := w.tasks(NewTask{Ref: "opencode", Kind: "broad", Spec: "opencode"})
	require.Len(t, w.schedule().Created, len(tasks))
	dispatch, err := w.s.LatestDispatch(ctx, tasks[0].ID)
	require.NoError(t, err)
	assert.Equal(t, "opencode", w.conversation(dispatch.ConversationID).Runtime)
	assert.Equal(t, "opencode-go/deepseek-v4.1-flash", dispatch.Model)
	assert.Empty(t, dispatch.Effort, "the implementer's medium, which opencode is not given")

	err = w.s.Profiles().ApplyRoleRouting(ctx, strings.Replace(routing,
		"model: deepseek-v4.1-flash}", "model: deepseek-v4.1-flash, effort: high}", 1))
	require.ErrorIs(t, err, ErrInvalid)
	require.ErrorContains(t, err, "runtime opencode takes no effort")
	source, err := w.s.Profiles().RoleRouting(ctx)
	require.NoError(t, err)
	assert.NotContains(t, source, "effort: high", "the refused routing is not stored")
}

// Scenario (issue #2188): an outside profile with fallbacks keeps its requested effort without role-routing effort
// clamping, matching an outside profile without fallbacks.
func TestOutsideProfileWithFallbackKeepsRequestedEffort(t *testing.T) {
	t.Parallel()

	w := roleWorld(t)
	ctx := t.Context()

	_, _, err := w.s.Profiles().ApplyProfile(ctx, "custom-omp", `name: custom-omp
description: custom omp profile with fallback
runtime: omp
model:
  provider: opencode-go
  name: deepseek-v4.1-flash
fallbacks:
  - opencode-go/glm-5.3-flash
`)
	require.NoError(t, err)

	tasks := w.tasks(NewTask{Ref: "custom", Profile: "custom-omp", Effort: "medium", Spec: "keep medium effort"})
	require.Len(t, w.schedule().Created, 1)

	dispatch, err := w.s.LatestDispatch(ctx, tasks[0].ID)
	require.NoError(t, err)
	assert.Equal(t, "omp", w.conversation(dispatch.ConversationID).Runtime)
	assert.Equal(t, "opencode-go/deepseek-v4.1-flash", dispatch.Model)
	assert.Equal(t, "medium", dispatch.Effort, "outside profile with fallback must not clamp medium to low")
}

// Scenario (issue #2468): a pull request no worker made is reviewed under the role-runtime reviewer profile without
// review_of, scheduled down the reviewer chain with no author vendor excluded, and records its verdict; a hand-made
// reviewer Task from CreateTasks without review_of is still refused even when its spec names a pull request and head.
func TestOutsideReviewStartsAndSchedulesWithoutReviewOfWhileHandMadeReviewNeedsIt(t *testing.T) {
	t.Parallel()

	w := roleWorld(t)
	ctx := t.Context()

	const head = "aa11bb22cc33dd44ee55ff6677889900aabbccdd"
	prURL := "https://github.com/kl3init/hypomnema/pull/2460"

	_, err := w.s.CreateTasks(ctx, w.run.ID, []NewTask{{
		Ref: "review", Profile: "reviewer", Kind: "narrow",
		Spec: "Review pull request: " + prURL + "\nHead: " + head + "\n",
	}})
	require.ErrorIs(t, err, ErrInvalid)
	require.ErrorContains(t, err, "needs review_of")

	_, err = w.s.AddRepo(ctx, "hypomnema", "kl3inIT/hypomnema", "main", "", "", "", nil, nil, nil)
	require.NoError(t, err)

	req := githost.Request{
		Repo: githost.Repo{Host: githost.GitHubHost, Path: "kl3inIT/hypomnema"}, Number: 2460,
	}
	require.NoError(t, w.s.ObserveGitHubReviewHead(ctx, req, ReviewHead{
		Branch: "docs/outside", SHA: head, Base: "main", Title: "Outside PR",
	}))

	scheduled := w.schedule()
	require.Len(t, scheduled.Created, 1, "the outside review Task is scheduled down the reviewer role chain")

	dispatch, err := w.s.GetDispatch(ctx, scheduled.Created[0])
	require.NoError(t, err)

	row, err := w.s.read().GetTask(ctx, dispatch.TaskID)
	require.NoError(t, err)
	assert.Equal(t, "reviewer", row.Profile)
	assert.Empty(t, row.AuthorVendor, "an outside review has no author vendor to exclude")

	chain, err := profilestore.RoleChainTx(ctx, w.s.read(), "reviewer", "narrow")
	require.NoError(t, err)
	require.NotEmpty(t, chain)
	assert.Equal(t, chain[0].Runtime, w.conversation(dispatch.ConversationID).Runtime)
	assert.Equal(t, chain[0].Provider+"/"+chain[0].Model, dispatch.Model)
	require.NotNil(t, dispatch.ChainEntry)
	assert.Equal(t, 1, *dispatch.ChainEntry)

	require.NoError(t, w.finish(w.begin(dispatch.ID), success(
		"Verdict: correct\nHead: "+head+"\nEvidence: test-verified\n\nFindings: none",
	)))

	verdicts, err := w.s.read().ListReviewVerdicts(ctx, prURL)
	require.NoError(t, err)
	require.Len(t, verdicts, 1)
	assert.Equal(t, "correct", verdicts[0].Verdict)
	assert.Equal(t, head, verdicts[0].HeadSha)
	assert.Equal(t, row.ID, verdicts[0].TaskID)
}

// Scenario (issue #2603): a Task created without kind defaults to narrow, and a follow-up (fix round) keeps its
// author's kind rather than reverting to the default.
func TestOmittedKindDefaultsToNarrowAndFollowUpKeepsAuthorsKind(t *testing.T) {
	t.Parallel()

	t.Run("omitted kind defaults to narrow and follow-up keeps it", func(t *testing.T) {
		t.Parallel()

		w := newReviewWorld(t)
		author := w.author("", "Fix the located bug.")
		assert.Equal(t, "narrow", author.Kind)

		w.verdict(firstHead, fixFinding)
		w.pr = green(firstHead, "")
		w.follow()

		fixes := w.continuations(author.ID)
		require.Len(t, fixes, 1)
		assert.Equal(t, "narrow", fixes[0].Kind)
	})

	t.Run("broad author follow-up keeps broad", func(t *testing.T) {
		t.Parallel()

		w := newReviewWorld(t)
		author := w.author("broad", "Design and implement the cross-layer refactor.")
		assert.Equal(t, "broad", author.Kind)

		w.verdict(firstHead, fixFinding)
		w.pr = green(firstHead, "")
		w.follow()

		fixes := w.continuations(author.ID)
		require.Len(t, fixes, 1)
		assert.Equal(t, "broad", fixes[0].Kind)
	})

	t.Run("manual continuation keeps continued task kind when kind is omitted", func(t *testing.T) {
		t.Parallel()

		ctx := t.Context()
		w := newReviewWorld(t)
		broadAuthor := w.author("broad", "Design and implement the cross-layer refactor.")
		assert.Equal(t, "broad", broadAuthor.Kind)

		// Finish the first Run so follow-up is refused and the coordinator creates a manual continuation Task.
		require.NoError(t, w.s.FinishRun(ctx, w.run.ID))

		nextRun, err := w.s.CreateRun(ctx, NewRun{
			Objective: "Continue the refactor", CreatedBy: "pi", Repo: "kl3inIT/hypomnema",
		})
		require.NoError(t, err)

		created, err := w.s.CreateTasks(ctx, nextRun.ID, []NewTask{{
			Ref: "continue-broad", Profile: "implementer", Continues: broadAuthor.ID,
			Spec: "Finish the remaining steps.",
		}})
		require.NoError(t, err)
		require.Len(t, created, 1)
		assert.Equal(t, "broad", created[0].Kind)

		// An explicit kind still overrides the continued Task's kind.
		otherRun, err := w.s.CreateRun(ctx, NewRun{
			Objective: "Override kind on continuation", CreatedBy: "pi", Repo: "kl3inIT/hypomnema",
		})
		require.NoError(t, err)
		// Complete the previous continuation so its branch is free.
		require.NoError(t, w.s.CancelRun(ctx, nextRun.ID, AddressOwner))

		overridden, err := w.s.CreateTasks(ctx, otherRun.ID, []NewTask{{
			Ref: "override-kind", Profile: "implementer", Kind: "narrow", Continues: broadAuthor.ID,
			Spec: "Apply one small review fix.",
		}})
		require.NoError(t, err)
		require.Len(t, overridden, 1)
		assert.Equal(t, "narrow", overridden[0].Kind)
	})
}

// Scenario (issue #2766): a role's chain holds as many entries as the control plane's chain length allows, 10 unless
// HYPOMNEMA_ROLE_CHAIN_MAX says otherwise, not the six an agent's fallbacks allow; a longer chain is refused, saying
// the length and the setting.
func TestARoleChainHoldsUpToTheControlPlanesChainLength(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	ctx := t.Context()
	models := make([]string, 0, 12)
	for i := range 12 {
		models = append(models, fmt.Sprintf("chain-model-%02d", i+1))
	}
	_, err := w.s.Profiles().AddProviderModels(ctx, "opencode-go", models)
	require.NoError(t, err)
	source, err := w.s.Profiles().RoleRouting(ctx)
	require.NoError(t, err)
	withBroad := func(n int) string {
		var routing map[string]map[string][]profilestore.ChainEntry
		require.NoError(t, yaml.Unmarshal([]byte(source), &routing))
		chain := make([]profilestore.ChainEntry, 0, n)
		for _, model := range models[:n] {
			chain = append(chain, profilestore.ChainEntry{RoleEntry: profilestore.RoleEntry{
				Runtime: "omp", Provider: "opencode-go", Model: model,
			}})
		}
		routing["implementer"]["broad"] = chain
		out, err := yaml.Marshal(routing)
		require.NoError(t, err)
		return string(out)
	}

	for _, n := range []int{7, 10} {
		require.NoError(t, w.s.Profiles().ApplyRoleRouting(ctx, withBroad(n)), "%d entries", n)
		chains, err := w.s.Profiles().RoleRoutingChains(ctx)
		require.NoError(t, err)
		require.Equal(t, "implementer", chains[0].Role)
		require.Equal(t, "broad", chains[0].Chains[0].Kind)
		require.Len(t, chains[0].Chains[0].Entries, n)
		assert.Equal(t, models[n-1], chains[0].Chains[0].Entries[n-1].Model)
	}

	err = w.s.Profiles().ApplyRoleRouting(ctx, withBroad(11))
	require.ErrorIs(t, err, ErrInvalid)
	assert.Contains(t, err.Error(), "implementer/broad must have 1 to 10 entries")
	assert.Contains(t, err.Error(), "HYPOMNEMA_ROLE_CHAIN_MAX")

	raised := New(w.db, w.clock, func(prefix string) string { return prefix + "_raised" }, WithRoleChainMax(12))
	require.NoError(t, raised.Profiles().ApplyRoleRouting(ctx, withBroad(12)))
}
