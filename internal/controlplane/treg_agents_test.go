package controlplane

import (
	"log/slog"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/treg"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// Scenario (issue #3073): a Bot, and a worker on each runtime, get the treg-research skill and the "Treg" line of
// their "Tools" block when treg_call is switched on for them and the vault holds a key, and neither otherwise. One
// without them has the block and the skills of a control plane with no treg at all.
func TestAnAgentIsToldOfTregOnlyWhenItMayCallIt(t *testing.T) {
	t.Parallel()

	const line = "\n- Treg: "

	for name, tc := range map[string]struct {
		on, key bool
	}{
		"on, key set":  {on: true, key: true},
		"off, key set": {key: true},
		"on, no key":   {on: true},
		"off, no key":  {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			want := tc.on && tc.key
			off := []string{}
			if !tc.on {
				off = []string{agenttool.ToolTregCall} // the catalog and the balance stay on
			}

			with := newTregAgents(t, true, tc.key)
			without := newTregAgents(t, false, tc.key)

			check := func(who string, guide, plain string, skills, plainSkills []nodeproto.Skill) {
				t.Helper()

				hasSkill := slices.ContainsFunc(skills, func(s nodeproto.Skill) bool { return s.Name == "treg-research" })
				assert.Equal(t, want, hasSkill, "%s: the treg-research skill", who)

				if want {
					assert.Contains(t, guide, line, who)

					return
				}

				assert.Equal(t, plain, guide, "%s: the block is byte-identical without treg", who)
				assert.Equal(t, plainSkills, skills, "%s: the skills are the same without treg", who)
			}

			guide, skills := with.bot(t, off)
			plain, plainSkills := without.bot(t, off)
			check("a Bot", guide, plain, skills, plainSkills)

			for _, runtime := range []string{"claude", "codex", "omp", "opencode"} {
				guide, skills := with.worker(t, runtime, off)
				plain, plainSkills := without.worker(t, runtime, off)
				check("a "+runtime+" worker", guide, plain, skills, plainSkills)
			}
		})
	}
}

type tregAgents struct {
	svc    *orchestration.Service
	agents *agentapi.Server
}

// newTregAgents is the orchestration, the vault and the agent API over one file database, with the read pool serve
// gives them; wired gives them treg's client as serve does, and key keeps treg's key in the vault.
func newTregAgents(t *testing.T, wired, key bool) tregAgents {
	t.Helper()

	path := sqlitetest.Migrated(t, orchestration.Migrate)
	pool, err := sqlite.OpenDB(t.Context(), sqlite.Config{Path: path})
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Close() })

	logger := slog.New(slog.DiscardHandler)
	svc := orchestration.New(pool.WriteDB(), platform.SystemClock{}, platform.NewID,
		orchestration.WithReadDB(pool.ReadDB()))
	keyring, err := vault.ParseKeyring(keygen(t, "test"), "test")
	require.NoError(t, err)

	secrets := vault.New(pool.WriteDB(), platform.SystemClock{}, platform.NewID, keyring, nil).WithReadDB(pool.ReadDB())

	if key {
		_, err = secrets.Create(t.Context(), vault.NewSecret{
			Name: treg.KeySecret, Kind: vault.KindGeneric, Payload: map[string]string{vault.KeyValue: "not-a-real-key"},
		})
		require.NoError(t, err)
	}

	publishBuiltinSkills(t.Context(), svc, nil, logger)

	agents := agentapi.New(svc, nil, logger)
	if wired {
		WireTreg(svc, agents, treg.New(treg.Config{Secrets: secrets, Logger: logger}))
	}

	return tregAgents{svc: svc, agents: agents}
}

func (a tregAgents) bot(t *testing.T, off []string) (string, []nodeproto.Skill) {
	t.Helper()

	bot, err := a.svc.PutBot(t.Context(), orchestration.Bot{
		Name: "scout", AgentSpec: orchestration.AgentSpec{ToolsOff: off},
	})
	require.NoError(t, err)

	skills, err := a.svc.BotSkills(t.Context(), bot.ID)
	require.NoError(t, err)

	return agenttool.ToolGuide(a.agents.BotTools(t.Context(), bot)), skills
}

// worker dispatches a Task of a profile of runtime to a node that has it, and returns what the offer carries: the
// block the node writes from the offer's tools, and the skills.
func (a tregAgents) worker(t *testing.T, runtime string, off []string) (string, []nodeproto.Skill) {
	t.Helper()

	ctx := t.Context()
	_, err := a.svc.Profiles().ApplyProvider(ctx, "", "name: gateway\nkind: model_gateway\nmodels: [claude-opus-5-5]\n")
	require.NoError(t, err)

	profile := "name: " + runtime + "-worker\ndescription: d\nruntime: " + runtime +
		"\nmodel: {provider: gateway, name: claude-opus-5-5}\n"
	if len(off) > 0 {
		profile += "tools_off: [" + off[0] + "]\n"
	}

	_, _, err = a.svc.Profiles().ApplyProfile(ctx, "", profile)
	require.NoError(t, err)

	node, _, err := a.svc.AddNode(ctx, runtime+"-node", 1)
	require.NoError(t, err)
	require.NoError(t, a.svc.NodeHello(ctx, node.ID, orchestration.Hello{WorktreeRoot: "/srv/wt",
		Runtimes: []orchestration.RuntimeInfo{{Runtime: runtime, Path: "/usr/local/bin/" + runtime, Version: "1.0.0"}}}))
	require.NoError(t, a.svc.NodeHeartbeat(ctx, node.ID))

	run, err := a.svc.CreateRun(ctx, orchestration.NewRun{Objective: "research", CreatedBy: "owner"})
	require.NoError(t, err)
	_, err = a.svc.CreateTasks(ctx, run.ID, []orchestration.NewTask{
		{Ref: "a", Profile: runtime + "-worker", Spec: "research"},
	})
	require.NoError(t, err)
	_, err = a.svc.Schedule(ctx)
	require.NoError(t, err)

	pending, err := a.svc.NodePending(ctx, node.ID)
	require.NoError(t, err)
	require.Len(t, pending.Offers, 1)

	offer := pending.Offers[0]
	key, err := a.svc.AddAgentSession(ctx, offer.DispatchID, offer.Uses)
	require.NoError(t, err)

	return agenttool.ToolGuide(a.agents.WorkerTools(ctx, offer.DispatchID, key)), offer.Skills
}
