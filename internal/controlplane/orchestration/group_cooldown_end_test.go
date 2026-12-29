package orchestration

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agyquota"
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
