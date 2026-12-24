package orchestration

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// Issue #2868: a chain entry names a gateway combo, {runtime: omp, provider: model-gateway, model: <combo>}, a
// gateway-table model with a bare name whose targets are OpenCode Free and then OpenCode Go. The gateway moves between
// its targets inside one request; the chain moves to its next entry only when every target is exhausted.

const (
	// dsCombo's name says no vendor: its vendor and effort are its first target's.
	dsCombo = "ds-flash"
	// mixedCombo falls from DeepSeek to GLM, two vendors.
	mixedCombo = "ds-then-glm"
)

// comboGateway is the gateway of the world serving OpenCode Free through a stand-in for its relay and OpenCode Go
// through a stand-in for Go, with the combos dsCombo and mixedCombo in its table. No provider declares them under
// models:.
func (w *world) comboGateway(free, goAPI http.HandlerFunc) (*modelgateway.Service, *http.ServeMux) {
	w.t.Helper()
	ctx := w.t.Context()
	_, err := w.s.Profiles().AddProviderModels(ctx, "opencode-free", []string{"deepseek-v4.1-flash-free"})
	require.NoError(w.t, err)
	_, err = w.s.Profiles().ApplyProvider(ctx, "", "name: model-gateway\nkind: model_gateway\n")
	require.NoError(w.t, err)
	service := modelgateway.New(w.db, w.clock, platform.NewID,
		func(ctx context.Context, name string) (modelgateway.ProviderInfo, error) {
			provider, err := w.s.Profiles().GetProvider(ctx, name)
			return modelgateway.ProviderInfo{Name: provider.Name, Kind: provider.Kind, Models: provider.Models,
				BaseURL: provider.BaseURL, APIKeyRef: provider.APIKeyRef}, err
		}, func(context.Context, string) (string, error) { return "test-api-key", nil })
	for _, combo := range []string{
		"name: " + dsCombo + "\ntargets:\n  - {provider: opencode-free, model: deepseek-v4.1-flash-free}\n" +
			"  - {provider: opencode-go, model: deepseek-v4.1-flash}\n",
		"name: " + mixedCombo + "\ntargets:\n  - {provider: opencode-free, model: deepseek-v4.1-flash-free}\n" +
			"  - {provider: opencode-go, model: glm-5.3-flash}\n",
	} {
		_, err = service.ApplyModel(ctx, combo)
		require.NoError(w.t, err)
	}
	relay, goServer := httptest.NewServer(free), httptest.NewServer(goAPI)
	w.t.Cleanup(relay.Close)
	w.t.Cleanup(goServer.Close)
	mux := http.NewServeMux()
	modelgateway.NewServer(service, platform.NewLogger(w.t.Output(), platform.LogConfig{}, "test"), modelgateway.Config{
		Subscriptions: &roleGatewayAccounts{clock: w.clock}, OpenCodeFreeRelayURL: relay.URL,
		OpenCodeGoBaseURL: goServer.URL,
	}).Register(mux)
	return service, mux
}

// comboRouting is the default routing with one role's chain of one kind replaced.
func comboRouting(t *testing.T, role, kind string, chain ...profilestore.ChainEntry) string {
	t.Helper()
	var routing map[string]map[string][]profilestore.ChainEntry
	require.NoError(t, yaml.Unmarshal([]byte(profilestore.DefaultRoleRouting), &routing))
	routing[role][kind] = chain
	out, err := yaml.Marshal(routing)
	require.NoError(t, err)
	return string(out)
}

// withReviewerChain is a routing with the reviewer's narrow chain replaced.
func withReviewerChain(t *testing.T, source string, chain ...profilestore.ChainEntry) string {
	t.Helper()
	var routing map[string]map[string][]profilestore.ChainEntry
	require.NoError(t, yaml.Unmarshal([]byte(source), &routing))
	routing["reviewer"]["narrow"] = chain
	out, err := yaml.Marshal(routing)
	require.NoError(t, err)
	return string(out)
}

func entry(runtime, provider, model string) profilestore.ChainEntry {
	return profilestore.ChainEntry{RoleEntry: profilestore.RoleEntry{Runtime: runtime, Provider: provider, Model: model}}
}

func refusedFree(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusTooManyRequests)
	_, _ = w.Write([]byte(`{"type":"error","error":{"type":"FreeUsageLimitError","message":"Rate limit exceeded."}}`))
}

func goAnswers(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = w.Write([]byte("data: " +
		`{"id":"c1","choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"))
}

// Scenario (#2868, test b): a chain entry names a combo with no models: line under the gateway's provider, and the
// routing applies. Its vendor is its first target's, so a reviewer's chain counts it as DeepSeek; a combo of two
// vendors is refused in a reviewer's chain, where it would stand for one, and kept in an implementer's.
func TestARoleChainNamesAComboWithoutDeclaringIt(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	ctx := t.Context()
	w.comboGateway(refusedFree, goAnswers)

	require.NoError(t, w.s.Profiles().ApplyRoleRouting(ctx, comboRouting(t, "implementer", "narrow",
		entry("omp", "model-gateway", dsCombo), entry("omp", "model-gateway", mixedCombo))))
	require.NoError(t, w.s.Profiles().ApplyRoleRouting(ctx, comboRouting(t, "reviewer", "narrow",
		entry("omp", "model-gateway", dsCombo), entry("codex", "codex-subscription", "gpt-6.2-sol"))),
		"the combo's vendor is its first target's, DeepSeek, beside OpenAI")

	err := w.s.Profiles().ApplyRoleRouting(ctx, comboRouting(t, "reviewer", "narrow",
		entry("omp", "model-gateway", mixedCombo), entry("codex", "codex-subscription", "gpt-6.2-sol")))
	require.ErrorIs(t, err, ErrInvalid)
	require.ErrorContains(t, err, "deepseek, zai")

	err = w.s.Profiles().ApplyRoleRouting(ctx, comboRouting(t, "implementer", "narrow",
		entry("omp", "model-gateway", "no-such-combo")))
	require.ErrorIs(t, err, ErrInvalid, "a name in no table is still refused")
}

// Scenario (#2868, test b): a Task runs on a combo entry. Free refuses its request; Go serves it in the same request,
// so the Dispatch ends well and the Task never fails rate_limited. A second Task finds every target exhausted: the
// gateway's 429 writes the combo's wait and the Dispatch fails rate_limited; only then does the Task move to the next
// entry.
func TestATaskOnAComboMovesOnlyWhenTheWholeComboIsExhausted(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	ctx := t.Context()
	service, mux := w.comboGateway(refusedFree, goAnswers)
	require.NoError(t, w.s.Profiles().ApplyRoleRouting(ctx, comboRouting(t, "implementer", "narrow",
		entry("omp", "model-gateway", dsCombo), entry("omp", "opencode-go", "glm-5.3-flash"))))

	task := w.tasks(NewTask{Ref: "served", Kind: "narrow", Spec: "work"})[0]
	created := w.schedule().Created
	require.Len(t, created, 1)
	first := w.dispatchOf(created[0])
	assert.Equal(t, dsCombo, first.Model)
	assert.Equal(t, "medium", first.Effort, "an effort its first target's model takes")
	call := w.begin(first.ID)
	response := w.askGateway(service, mux, first, "/v1/chat/completions",
		`{"model":%q,"messages":[{"role":"user","content":"work"}],"stream":true}`)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	requests, _, err := service.UsageRequests(ctx, "24h", modelgateway.UsageRequestsFilter{}, 5, 0)
	require.NoError(t, err)
	require.Len(t, requests, 1)
	assert.Equal(t, 2, requests[0].Attempts)
	assert.Equal(t, "opencode-go", requests[0].Provider)
	require.NoError(t, w.finish(call, success("done")))
	assert.Equal(t, TaskSucceeded, w.task(task.ID).Status)
	assert.Equal(t, 1, w.dispatchCount(task.ID))

	exhausted := w.tasks(NewTask{Ref: "exhausted", Kind: "narrow", Spec: "work"})[0]
	created = w.schedule().Created
	require.Len(t, created, 1)
	second := w.dispatchOf(created[0])
	require.Equal(t, dsCombo, second.Model)
	call = w.begin(second.ID)
	w.gatewayCooling("/v1/chat/completions", dsCombo, t0.Add(time.Hour))
	require.NoError(t, w.finish(call, Outcome{Class: FailureRateLimited}))
	created = w.schedule().Created
	require.Len(t, created, 1)
	next := w.dispatchOf(created[0])
	assert.Equal(t, exhausted.ID, next.TaskID)
	assert.Equal(t, "opencode-go/glm-5.3-flash", next.Model)
	require.NotNil(t, next.ChainEntry)
	assert.Equal(t, 2, *next.ChainEntry)
}

// Scenario (#2868, D2): every target of a combo is exhausted and the gateway wrote its wait. The combo names no
// account runtime of its own, but its Go target does: a Go account signed in after the wait was written makes it
// stale, and the held Task is placed at once, as for a subscription's model (#1424).
func TestACooledComboWakesWhenATargetsRuntimeFreesAnAccount(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	ctx := t.Context()
	w.comboGateway(refusedFree, goAnswers)
	require.NoError(t, w.s.Profiles().ApplyRoleRouting(ctx, comboRouting(t, "implementer", "narrow",
		entry("omp", "model-gateway", dsCombo))))

	w.advance(time.Second)
	w.gatewayCooling("/v1/chat/completions", dsCombo, t0.Add(2*time.Hour))
	task := w.tasks(NewTask{Ref: "held", Kind: "narrow", Spec: "work"})[0]
	require.Empty(t, w.schedule().Created)
	w.advance(time.Minute)
	w.alive(w.node)
	require.Empty(t, w.schedule().Created, "nothing changed since the wait was written")

	w.signIn("codex", "another runtime")
	w.alive(w.node)
	require.Empty(t, w.schedule().Created, "an account of no target's runtime changes nothing")

	w.signIn(OpenCodeGoRuntime, "new")
	w.alive(w.node)
	created := w.schedule().Created
	require.Len(t, created, 1)
	assert.Equal(t, task.ID, w.dispatchOf(created[0]).TaskID)
	assert.Equal(t, dsCombo, w.dispatchOf(created[0]).Model)
}

// Scenario (#2872): a combo a reviewer's chain names is edited. The edit is held to what the routing was checked for
// when it was applied: the combo's targets stay of one vendor, and the chain of two. A combo no reviewer's chain names
// may fall across vendors.
func TestAComboAReviewersChainNamesStaysOfOneVendor(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	ctx := t.Context()
	service, _ := w.comboGateway(refusedFree, goAnswers)
	target := func(model string) modelgateway.Target {
		return modelgateway.Target{Provider: "opencode-go", UpstreamModel: model}
	}
	deepseek, glm := target("deepseek-v4.1-flash"), target("glm-5.3-flash")

	_, err := service.SetTargets(ctx, dsCombo, []modelgateway.Target{deepseek, glm})
	require.NoError(t, err, "no reviewer's chain names it yet")
	_, err = service.SetTargets(ctx, dsCombo, []modelgateway.Target{deepseek})
	require.NoError(t, err)

	require.NoError(t, w.s.Profiles().ApplyRoleRouting(ctx, comboRouting(t, "reviewer", "narrow",
		entry("omp", "model-gateway", dsCombo), entry("omp", "opencode-go", "glm-5.3-flash"))))

	_, err = service.SetTargets(ctx, dsCombo, []modelgateway.Target{deepseek, glm})
	require.ErrorIs(t, err, modelgateway.ErrInvalid)
	require.ErrorContains(t, err, "deepseek, zai")
	require.ErrorContains(t, err, "reviewer/narrow")

	_, err = service.ApplyModel(ctx, "name: "+dsCombo+"\ntargets:\n"+
		"  - {provider: opencode-go, model: deepseek-v4.1-flash}\n  - {provider: opencode-go, model: glm-5.3-flash}\n")
	require.ErrorIs(t, err, modelgateway.ErrInvalid, "gateway models apply is held to it too")

	_, err = service.SetTargets(ctx, dsCombo, []modelgateway.Target{glm})
	require.ErrorIs(t, err, modelgateway.ErrInvalid, "the chain would be of one vendor")

	m, err := service.GetModel(ctx, dsCombo)
	require.NoError(t, err)
	assert.Equal(t, []modelgateway.Target{deepseek}, m.Targets, "a refused edit changes nothing")

	_, err = service.SetTargets(ctx, dsCombo, []modelgateway.Target{
		{Provider: "opencode-free", UpstreamModel: "deepseek-v4.1-flash-free"}, deepseek})
	require.NoError(t, err, "one vendor through two providers")
	_, err = service.SetTargets(ctx, mixedCombo, []modelgateway.Target{glm, deepseek})
	require.NoError(t, err, "a combo no reviewer's chain names")
}

// Scenario (#2872): DeepSeek refuses a Task's request on a combo for its policy, and the owner then points the combo
// at GLM. The Task's refusal stays DeepSeek's: it goes on to GLM, and not to the chain's other DeepSeek entry.
func TestARefusalStaysItsVendorsWhenTheComboIsEdited(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	ctx := t.Context()
	service, _ := w.comboGateway(refusedFree, goAnswers)
	require.NoError(t, w.s.Profiles().ApplyRoleRouting(ctx, comboRouting(t, "implementer", "narrow",
		entry("omp", "model-gateway", dsCombo), entry("omp", "opencode-go", "glm-5.3-flash"),
		entry("omp", "opencode-go", "deepseek-v4.1-flash"))))

	w.tasks(NewTask{Ref: "refused", Kind: "narrow", Spec: "work"})
	created := w.schedule().Created
	require.Len(t, created, 1)
	require.Equal(t, dsCombo, w.dispatchOf(created[0]).Model)
	require.NoError(t, w.finish(w.begin(created[0]),
		Outcome{Class: FailurePolicyRefusal, Result: Result{Summary: refusalMessage}}))

	_, err := service.SetTargets(ctx, dsCombo,
		[]modelgateway.Target{{Provider: "opencode-go", UpstreamModel: "glm-5.3-flash"}})
	require.NoError(t, err)

	created = w.schedule().Created
	require.Len(t, created, 1)
	assert.Equal(t, "opencode-go/glm-5.3-flash", w.dispatchOf(created[0]).Model)
}

// Scenario (issue #2923): two clients create a combo of one name at the same time. One makes it; the other is refused,
// and its targets replace nothing.
func TestOfTwoCreatesOfOneComboOneIsRefused(t *testing.T) {
	t.Parallel()
	w := roleWorld(t)
	ctx := t.Context()
	service, _ := w.comboGateway(refusedFree, goAnswers)

	targets := []modelgateway.Target{
		{Provider: "opencode-go", UpstreamModel: "deepseek-v4.1-flash"},
		{Provider: "opencode-go", UpstreamModel: "glm-5.3-flash"},
	}
	for i := range 10 {
		name := "raced-" + strconv.Itoa(i)
		start := make(chan struct{})
		errs := make([]error, len(targets))
		made := make([]modelgateway.Model, len(targets))
		var done sync.WaitGroup
		for j, target := range targets {
			done.Go(func() {
				<-start
				made[j], errs[j] = service.CreateTargets(ctx, name, []modelgateway.Target{target})
			})
		}
		close(start)
		done.Wait()

		winner := slices.Index(errs, nil)
		require.GreaterOrEqual(t, winner, 0, errs)
		require.ErrorIs(t, errs[1-winner], modelgateway.ErrConflict)
		kept, err := service.GetModel(ctx, name)
		require.NoError(t, err)
		assert.Equal(t, made[winner].Targets, kept.Targets)
	}
}
