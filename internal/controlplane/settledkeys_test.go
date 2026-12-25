package controlplane

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// keysWorld is a control plane with one node and a worker served by the model gateway. Its sweep never runs by
// itself, so what refuses a key here is the Dispatch's end alone.
type keysWorld struct {
	t       *testing.T
	svc     *orchestration.Service
	gateway *modelgateway.Service
	keys    dispatchKeys
	mux     *http.ServeMux
	node    string
	run     orchestration.Run
}

func newKeysWorld(t *testing.T) *keysWorld {
	t.Helper()

	ctx := t.Context()
	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	logger := slog.New(slog.DiscardHandler)
	svc := orchestration.New(db, stillClock{}, platform.NewID)
	gateway := modelgateway.New(db, stillClock{}, platform.NewID, gatewayProviders(svc),
		func(context.Context, string) (string, error) { return "", nil })
	w := &keysWorld{
		t: t, svc: svc, gateway: gateway, keys: dispatchKeys{gateway: gateway, svc: svc, logger: logger},
		mux: http.NewServeMux(),
	}

	modelgateway.NewServer(gateway, logger, modelgateway.Config{}).Register(w.mux)
	agentapi.New(svc, func(context.Context, string, string) (agentapi.Token, error) {
		return agentapi.Token{}, nil
	}, logger).Register(w.mux)

	_, err = svc.Profiles().ApplyProvider(ctx, "", "name: gateway\nkind: model_gateway\nmodels: [gpt-sol]\n")
	require.NoError(t, err)
	_, err = gateway.ApplyModel(ctx, "name: gpt-sol\ntargets: [{provider: codex-subscription, model: gpt-6.1-sol}]\n")
	require.NoError(t, err)
	_, _, err = svc.Profiles().ApplyProfile(ctx, "",
		"name: codex-worker\ndescription: d\nruntime: codex\nmodel: {provider: gateway, name: gpt-sol}\n")
	require.NoError(t, err)

	n, _, err := svc.AddNode(ctx, "node_a", 4)
	require.NoError(t, err)
	require.NoError(t, svc.NodeHello(ctx, n.ID, orchestration.Hello{WorktreeRoot: "/srv/wt",
		Runtimes: []orchestration.RuntimeInfo{{Runtime: "codex", Path: "/usr/local/bin/codex", Version: "0.159.0"}}}))
	w.node = n.ID

	w.run, err = svc.CreateRun(ctx, orchestration.NewRun{Objective: "o", CreatedBy: "owner"})
	require.NoError(t, err)

	return w
}

func (w *keysWorld) task(ref string) orchestration.Task {
	w.t.Helper()

	tasks, err := w.svc.CreateTasks(w.t.Context(), w.run.ID, []orchestration.NewTask{
		{Ref: ref, Profile: "codex-worker", Spec: ref},
	})
	require.NoError(w.t, err)

	return tasks[0]
}

// offered schedules the one ready Task and returns the offer its node reads.
func (w *keysWorld) offered() orchestration.Offer {
	w.t.Helper()

	sch, err := w.svc.Schedule(w.t.Context())
	require.NoError(w.t, err)
	require.Len(w.t, sch.Created, 1)

	pending, err := w.svc.NodePending(w.t.Context(), w.node)
	require.NoError(w.t, err)
	require.Len(w.t, pending.Offers, 1)

	return pending.Offers[0]
}

// workerKeys are what an offer carries.
type workerKeys struct{ model, agent string }

func (w *keysWorld) keysFor(o orchestration.Offer) workerKeys {
	w.t.Helper()

	model, ok := w.keys.Key(w.t.Context(), o.DispatchID, o.Model)
	require.True(w.t, ok)
	agent, ok := w.keys.AgentKey(w.t.Context(), o.DispatchID, o.Uses)
	require.True(w.t, ok)

	return workerKeys{model: model, agent: agent}
}

// started takes the offer and starts its worker.
func (w *keysWorld) started(o orchestration.Offer) orchestration.NodeCall {
	w.t.Helper()

	c := orchestration.NodeCall{NodeID: w.node, DispatchID: o.DispatchID, RequestID: platform.NewID("req")}
	acc, err := w.svc.AcceptDispatch(w.t.Context(), c)
	require.NoError(w.t, err)

	c.Epoch, c.RequestID = acc.Epoch, platform.NewID("req")
	require.NoError(w.t, w.svc.ReportStarted(w.t.Context(), c, "pid:42@1", "sess_1"))

	return c
}

func (w *keysWorld) finish(c orchestration.NodeCall, o orchestration.Outcome) {
	w.t.Helper()

	c.RequestID = platform.NewID("req")
	require.NoError(w.t, w.svc.ReportFinished(w.t.Context(), c, o))
}

func (w *keysWorld) get(path, key string) int {
	w.t.Helper()

	req := httptest.NewRequestWithContext(w.t.Context(), http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer "+key)

	rec := httptest.NewRecorder()
	w.mux.ServeHTTP(rec, req)

	return rec.Code
}

func (w *keysWorld) answers(want int, k workerKeys, why string) {
	w.t.Helper()

	assert.Equal(w.t, want, w.get("/v1/models", k.model), "a model request: "+why)
	assert.Equal(w.t, want, w.get(agenttool.PathConnections, k.agent), "an agent API request: "+why)
}

// Scenario (issue #2929): a worker's Dispatch settles. From that commit its keys authenticate no new request, before
// any sweep; keys that belong to another Dispatch, a chat or the owner go on. The Task's next Dispatch, after a
// follow-up or a Gate's answer, gets keys of its own that work, and the sweep still records the revocation.
func TestASettledDispatchsKeysAreRefusedBeforeTheSweep(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name string
		end  orchestration.Outcome
		next func(w *keysWorld, taskID string)
	}{
		{name: "a success, then a follow-up", end: orchestration.Outcome{Result: orchestration.Result{Summary: "done"}},
			next: func(w *keysWorld, taskID string) {
				_, err := w.svc.FollowUpTask(w.t.Context(), taskID, orchestration.AddressOwner, "add a test")
				require.NoError(w.t, err)
			}},
		{name: "a gate, then its answer", end: orchestration.Outcome{
			Gate: &orchestration.Ask{
				Text: "Merge it?", Options: []orchestration.Option{{Label: "yes"}, {Label: "no"}},
				To: orchestration.AddressOwner,
			},
			Result: orchestration.Result{Summary: "ready"},
		}, next: func(w *keysWorld, _ string) {
			open, err := w.svc.ListQuestions(w.t.Context(), orchestration.QuestionFilter{Status: orchestration.QuestionOpen})
			require.NoError(w.t, err)
			require.Len(w.t, open, 1)

			_, err = w.svc.AnswerQuestion(w.t.Context(), open[0].ID, orchestration.AddressOwner,
				orchestration.Answer{Option: new(0)})
			require.NoError(w.t, err)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			w := newKeysWorld(t)
			ctx := t.Context()

			w.task("other")
			other := w.offered()
			others := w.keysFor(other)
			w.started(other)

			task := w.task("work")
			offer := w.offered()
			old := w.keysFor(offer)
			call := w.started(offer)
			w.answers(http.StatusOK, old, "its Dispatch runs")

			_, owner, err := w.gateway.AddKey(ctx, "pi", nil, nil)
			require.NoError(t, err)
			chat, err := w.svc.CreateChat(ctx, "", "")
			require.NoError(t, err)
			_, chatKey, err := w.gateway.AddChatKey(ctx, chat.ID, "", "")
			require.NoError(t, err)

			w.finish(call, tt.end)

			w.answers(http.StatusUnauthorized, old, "its Dispatch settled")
			w.answers(http.StatusOK, others, "another Dispatch still runs")
			assert.Equal(t, http.StatusOK, w.get("/v1/models", owner), "the owner's key")
			assert.Equal(t, http.StatusOK, w.get("/v1/models", chatKey), "a chat's key")

			_, ok := w.keys.Key(ctx, offer.DispatchID, offer.Model)
			assert.False(t, ok, "no new gateway key")
			_, ok = w.keys.AgentKey(ctx, offer.DispatchID, offer.Uses)
			assert.False(t, ok, "no new agent key")

			tt.next(w, task.ID)

			next := w.offered()
			require.Equal(t, task.ID, next.TaskID)
			require.NotEqual(t, offer.DispatchID, next.DispatchID)
			fresh := w.keysFor(next)
			w.started(next)
			w.answers(http.StatusOK, fresh, "the Task's next Dispatch runs")
			w.answers(http.StatusUnauthorized, old, "the Task's next Dispatch has keys of its own")

			with, err := w.gateway.DispatchesWithKeys(ctx)
			require.NoError(t, err)
			assert.Contains(t, with, offer.DispatchID, "nothing recorded the revocation yet")

			w.keys.sweep(ctx)

			with, err = w.gateway.DispatchesWithKeys(ctx)
			require.NoError(t, err)
			assert.ElementsMatch(t, []string{other.DispatchID, next.DispatchID}, with)
			sessions, err := w.svc.DispatchesWithAgentSessions(ctx)
			require.NoError(t, err)
			assert.ElementsMatch(t, []string{other.DispatchID, next.DispatchID}, sessions)
		})
	}
}

// Scenario (issue #2929): the offer was read, then its Dispatch settled before its keys were made. It gets none.
func TestAnOfferReadBeforeTheSettleGetsNoKeys(t *testing.T) {
	t.Parallel()

	w := newKeysWorld(t)
	ctx := t.Context()

	task := w.task("work")
	offer := w.offered()
	require.NoError(t, w.svc.CancelTask(ctx, task.ID, orchestration.AddressOwner))

	_, ok := w.keys.Key(ctx, offer.DispatchID, offer.Model)
	assert.False(t, ok, "no gateway key")
	_, ok = w.keys.AgentKey(ctx, offer.DispatchID, offer.Uses)
	assert.False(t, ok, "no agent key")
}
