package orchestration

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

var (
	claudeTarget = modelgateway.Target{Provider: "claude-subscription", UpstreamModel: "claude-opus-5-5"}
	gptTarget    = modelgateway.Target{Provider: "codex-subscription", UpstreamModel: "gpt-6.2-sol"}
	dsTarget     = modelgateway.Target{Provider: "opencode-go", UpstreamModel: "deepseek-v4.1-flash"}
)

// vendorCombos is a role world whose gateway's table holds a combo per name, and whose reviewer's chain is Claude, GPT
// and DeepSeek in that order.
func vendorCombos(t *testing.T, combos map[string][]modelgateway.Target) (*world, *modelgateway.Service) {
	t.Helper()
	w := roleWorld(t)
	service, _ := w.comboGateway(refusedFree, goAnswers)
	for name, targets := range combos {
		_, err := service.SetTargets(t.Context(), name, targets)
		require.NoError(t, err)
	}
	require.NoError(t, w.s.Profiles().ApplyRoleRouting(t.Context(), comboRouting(t, "reviewer", "narrow",
		entry("claude", "claude-subscription", "claude-opus-5-5"), entry("codex", "codex-subscription", "gpt-6.2-sol"),
		entry("omp", "opencode-go", "deepseek-v4.1-flash"))))
	return w, service
}

// authorOn runs an implementer Task to success on a combo, the gateway answering its requests from each of answered.
func (w *world) authorOn(combo string, answered ...modelgateway.Target) Task {
	w.t.Helper()
	require.NoError(w.t, w.s.Profiles().ApplyRoleRouting(w.t.Context(), w.implementerOn(combo)))
	author := w.tasks(NewTask{Ref: "author", Kind: "narrow", Spec: "work"})[0]
	d := w.next()
	require.Equal(w.t, combo, d.Model)
	call := w.begin(d.ID)
	for i, target := range answered {
		w.answeredBy(d.ID, i, combo, target)
	}
	require.NoError(w.t, w.finish(call, success("done")))
	return author
}

// implementerOn is the routing as it is with the implementer's narrow chain on the combo.
func (w *world) implementerOn(combo string) string {
	w.t.Helper()
	routing := comboRouting(w.t, "implementer", "narrow", entry("omp", "model-gateway", combo))
	return withReviewerChain(w.t, routing,
		entry("claude", "claude-subscription", "claude-opus-5-5"), entry("codex", "codex-subscription", "gpt-6.2-sol"),
		entry("omp", "opencode-go", "deepseek-v4.1-flash"))
}

// answeredBy records that a target answered a request of the Dispatch's key for the combo.
func (w *world) answeredBy(dispatchID string, n int, combo string, target modelgateway.Target) {
	w.t.Helper()
	key := "key_" + dispatchID + "_" + strconv.Itoa(n)
	_, err := w.db.ExecContext(w.t.Context(), `
		INSERT INTO gateway_keys (id, name, key_hash, models, created_at, dispatch_id)
		VALUES (?1, ?1, ?1, '["*"]', ?2, ?3);
		INSERT INTO gateway_usage (id, key_id, model, provider, upstream_model, stream, attempts, outcome, status,
		    completion_tokens, duration_ms, created_at)
		VALUES (?1, ?1, ?4, ?5, ?6, 1, 1, 'ok', 200, 1, 10, ?2);`,
		key, w.clock.Now().UnixMilli(), dispatchID, combo, target.Provider, target.UpstreamModel)
	require.NoError(w.t, err)
}

func (w *world) reviewOf(author Task, model string) (Task, error) {
	w.t.Helper()
	made, err := w.s.CreateTasks(w.t.Context(), w.run.ID, []NewTask{
		{Ref: "review", Profile: "reviewer", Kind: "narrow", ReviewOf: author.ID, Model: model, Spec: "review"},
	})
	if err != nil {
		return Task{}, err
	}
	return made[0], nil
}

// Scenario (issue #2917): an author Task ran on a combo, whose name says nothing of its models or names another
// vendor. Its vendor is the model's that answered, else its targets': one when they share it, else mixed. The review
// goes to another vendor than that.
func TestAComboAuthorsVendorIsNotReadFromItsName(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		combo    string
		targets  []modelgateway.Target
		answered []modelgateway.Target
		vendor   string
		reviewer string
	}{
		"named like another vendor": {
			combo: "gpt-fast", targets: []modelgateway.Target{claudeTarget},
			vendor: "anthropic", reviewer: "gpt-6.2-sol",
		},
		"a name of no vendor": {
			combo: "fast", targets: []modelgateway.Target{claudeTarget},
			vendor: "anthropic", reviewer: "gpt-6.2-sol",
		},
		"the model that answered": {
			combo: "gpt-quick", targets: []modelgateway.Target{dsTarget, claudeTarget},
			answered: []modelgateway.Target{claudeTarget}, vendor: "anthropic", reviewer: "gpt-6.2-sol",
		},
		"several vendors, none recorded": {
			combo: "gpt-any", targets: []modelgateway.Target{gptTarget, claudeTarget},
			vendor: "mixed", reviewer: "claude-opus-5-5",
		},
		"several vendors answered": {
			combo: "any", targets: []modelgateway.Target{gptTarget, claudeTarget},
			answered: []modelgateway.Target{gptTarget, claudeTarget}, vendor: "mixed", reviewer: "claude-opus-5-5",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, _ := vendorCombos(t, map[string][]modelgateway.Target{tc.combo: tc.targets})
			author := w.authorOn(tc.combo, tc.answered...)

			review, err := w.reviewOf(author, "")
			require.NoError(t, err)
			row, err := w.s.read().GetTask(t.Context(), review.ID)
			require.NoError(t, err)
			assert.Equal(t, tc.vendor, row.AuthorVendor)
			assert.Contains(t, w.next().Model, tc.reviewer)
		})
	}
}

// Scenario (issue #2917): a reviewer Task names a combo. The combo's targets say its vendor, not its name, and a combo
// of several vendors is refused, as a reviewer's chain refuses it.
func TestAReviewersNamedComboHasItsTargetsVendor(t *testing.T) {
	t.Parallel()
	w, _ := vendorCombos(t, map[string][]modelgateway.Target{
		"claude-fast": {dsTarget},
		"gpt-writer":  {claudeTarget},
		"gpt-check":   {claudeTarget},
		"checker":     {gptTarget},
		"deepseek-x":  {dsTarget, gptTarget},
	})
	author := w.authorOn("gpt-writer")

	_, err := w.reviewOf(author, "model-gateway/gpt-check")
	require.ErrorIs(t, err, ErrInvalid, "it serves the author's vendor")
	require.ErrorContains(t, err, "another vendor")

	_, err = w.reviewOf(author, "model-gateway/deepseek-x")
	require.ErrorIs(t, err, ErrInvalid)
	require.ErrorContains(t, err, "falls across vendors")

	_, err = w.reviewOf(author, "model-gateway/checker")
	require.NoError(t, err)
	assert.Equal(t, "checker", w.next().Model)
}

// Scenario (issue #2917): a Dispatch of a profile's own combo records no chain. Its vendor is still the combo's
// targets'.
func TestADispatchOfAProfilesComboHasItsTargetsVendor(t *testing.T) {
	t.Parallel()
	w, _ := vendorCombos(t, map[string][]modelgateway.Target{"gpt-fast": {claudeTarget}})
	_, _, err := w.s.Profiles().ApplyProfile(t.Context(), "", "name: coder\ndescription: d\nruntime: omp\n"+
		"model: {provider: model-gateway, name: gpt-fast}\n")
	require.NoError(t, err)
	w.tasks(NewTask{Ref: "c", Profile: "coder", Spec: "work"})
	d := w.next()
	require.Equal(t, "gpt-fast", d.Model)
	row, err := w.s.read().GetDispatch(t.Context(), d.ID)
	require.NoError(t, err)
	require.Empty(t, row.RoleChain)

	vendor, err := dispatchVendor(t.Context(), w.s.read(), row)
	require.NoError(t, err)
	assert.Equal(t, "anthropic", vendor)
}

// Scenario (issue #2917): the author's combo is deleted before its review. What answered the Dispatch still says who
// wrote it, not the vendor its chain recorded for the first target.
func TestADeletedCombosAuthorVendorIsTheAnsweredTargets(t *testing.T) {
	t.Parallel()
	w, service := vendorCombos(t, map[string][]modelgateway.Target{"hybrid": {gptTarget, claudeTarget}})
	author := w.authorOn("hybrid", claudeTarget)
	require.NoError(t, service.DeleteModel(t.Context(), "hybrid"))

	review, err := w.reviewOf(author, "")
	require.NoError(t, err)
	row, err := w.s.read().GetTask(t.Context(), review.ID)
	require.NoError(t, err)
	assert.Equal(t, "anthropic", row.AuthorVendor)
	assert.Contains(t, w.next().Model, "gpt-6.2-sol")
}
