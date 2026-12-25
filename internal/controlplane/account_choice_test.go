package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/subscription"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// choiceWorld is one store with three Antigravity accounts (ag-1 to ag-3), which agy workers run under and the gateway
// serves too, and three Claude accounts (cl-1 to cl-3), which only the gateway serves: the vendors' stand-in keeps the
// token of each request it was sent, and refuses the accounts in limited with a 429.
type choiceWorld struct {
	t       *testing.T
	clock   *restartClock
	orch    *orchestration.Service
	secrets *vault.Service
	mux     *http.ServeMux
	key     string
	node    orchestration.Node
	run     orchestration.Run
	ids     map[string]string
	calls   int

	mu      sync.Mutex
	sent    []string
	limited map[string]bool
}

func newChoiceWorld(t *testing.T) *choiceWorld {
	t.Helper()

	ctx := t.Context()
	db, err := sqlitetest.Open(ctx, sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	clock := &restartClock{now: time.Now().UTC().Truncate(time.Second)}

	var nextID atomic.Int64

	newID := func(prefix string) string { return fmt.Sprintf("%s_%03d", prefix, nextID.Add(1)) }
	keyring, err := vault.ParseKeyring(keygen(t, "test"), "test")
	require.NoError(t, err)

	w := &choiceWorld{t: t, clock: clock, orch: orchestration.New(db, clock, newID), ids: map[string]string{},
		secrets: vault.New(db, clock, newID, keyring, nil), limited: map[string]bool{}}

	for _, name := range []string{"ag-1", "ag-2", "ag-3", "cl-1", "cl-2", "cl-3"} {
		runtime := "claude"
		if strings.HasPrefix(name, "ag-") {
			runtime = "antigravity"
		}

		account, err := w.orch.SaveAccountLogin(ctx, orchestration.AccountLogin{
			Runtime: runtime, ExternalID: name, Label: name, Project: "bright-wave-1234",
		}, func(string) string { return vault.Ref(name) })
		require.NoError(t, err)

		_, err = w.secrets.Create(ctx, vault.NewSecret{
			Name: name, Kind: vault.KindOAuthTokenSet,
			Payload: vault.Payload{vault.KeyAccessToken: name, vault.KeyRefreshToken: "renewal"},
		})
		require.NoError(t, err)

		w.ids[name] = account.ID
	}

	w.node, _, err = w.orch.AddNode(ctx, "node_agy", 12)
	require.NoError(t, err)
	require.NoError(t, w.orch.NodeHello(ctx, w.node.ID, orchestration.Hello{WorktreeRoot: "/srv/wt",
		Runtimes: []orchestration.RuntimeInfo{{Runtime: "agy", Path: "/usr/local/bin/agy", Version: "1.0.0"}}}))
	_, err = w.orch.Profiles().ApplyProvider(ctx, "",
		"name: ag\nkind: antigravity_subscription\nmodels: ["+antigravityFlash+"]\n")
	require.NoError(t, err)

	// Every role runs agy first: only a Task of a chain remembers the accounts it tried.
	var routing strings.Builder

	for _, role := range profilestore.Roles {
		_, _, err := w.orch.Profiles().ApplyProfile(ctx, role, "name: "+role+"\ndescription: d\n")
		require.NoError(t, err)

		routing.WriteString(role + ":\n")

		for _, kind := range []string{"broad", "narrow", "quick"} {
			routing.WriteString("  " + kind + ": [{runtime: agy, provider: ag, model: " + antigravityFlash + "}, " +
				"{runtime: claude, provider: claude-subscription, model: claude-opus-5-5}]\n")
		}
	}

	require.NoError(t, w.orch.Profiles().ApplyRoleRouting(ctx, routing.String()))
	w.run, err = w.orch.CreateRun(ctx, orchestration.NewRun{Objective: "choose", CreatedBy: "owner"})
	require.NoError(t, err)

	backend := httptest.NewServer(http.HandlerFunc(w.serve))
	t.Cleanup(backend.Close)

	logger := slog.New(slog.DiscardHandler)
	subs := subscription.New(w.orch, w.secrets, clock, logger, &refusalVendor{runtime: "claude"},
		subscription.NewAntigravity(subscription.AntigravityOptions{
			TokenURL: backend.URL + "/token", UserInfoURL: backend.URL + "/userinfo",
			CodeAssistHosts: []string{backend.URL}, ManifestURL: backend.URL + "/manifest",
		}, clock))
	gateway := modelgateway.New(db, clock, newID, gatewayProviders(w.orch),
		func(context.Context, string) (string, error) { return "", nil })
	_, w.key, err = gateway.AddKey(ctx, "test", []string{"*"}, nil)
	require.NoError(t, err)

	w.mux = http.NewServeMux()
	modelgateway.NewServer(gateway, logger, modelgateway.Config{
		Subscriptions: gatewayAccounts{subs: subs}, ClaudeBaseURL: backend.URL, AntigravityBaseURL: backend.URL,
		AntigravityManifestURL: backend.URL + "/manifest",
	}).Register(w.mux)

	return w
}

func (w *choiceWorld) serve(rw http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/manifest":
		_, _ = io.WriteString(rw, "version: 2.41.4\n")

		return
	case "/v1internal:fetchAvailableModels":
		_, _ = io.WriteString(rw, `{"models":{"`+antigravityFlash+`":{"maxTokens":1048576,"maxOutputTokens":65536}}}`)

		return
	case "/v1internal:retrieveUserQuotaSummary":
		_, _ = io.WriteString(rw, `{"quotaSummary":{"groups":[]}}`)

		return
	}

	account := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")

	w.mu.Lock()
	w.sent = append(w.sent, account)
	limited := w.limited[account]
	w.mu.Unlock()

	rw.Header().Set("Content-Type", "application/json")

	if limited {
		rw.Header().Set("Retry-After", "120")
		rw.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(rw, `{"type":"error","error":{"type":"rate_limit_error","message":"rate limited"}}`)

		return
	}

	if strings.HasPrefix(r.URL.Path, "/v1internal") {
		rw.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(rw, `data: {"response":{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]},`+
			`"finishReason":"STOP"}]}}`+"\n\n")

		return
	}

	_, _ = io.WriteString(rw, `{}`)
}

// ask sends a request for a model through the gateway and returns the accounts it was sent under, in order.
func (w *choiceWorld) ask(route, model string) string {
	w.t.Helper()

	w.mu.Lock()
	w.sent = nil
	w.mu.Unlock()

	req := httptest.NewRequestWithContext(w.t.Context(), http.MethodPost, route,
		strings.NewReader(`{"model":"`+model+`","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer "+w.key)
	w.mux.ServeHTTP(httptest.NewRecorder(), req)

	w.mu.Lock()
	defer w.mu.Unlock()

	return strings.Join(w.sent, " ")
}

func (w *choiceWorld) task(ref string) string {
	w.t.Helper()

	made, err := w.orch.CreateTasks(w.t.Context(), w.run.ID,
		[]orchestration.NewTask{{Ref: ref, Kind: "narrow", Spec: ref}})
	require.NoError(w.t, err)

	return made[0].ID
}

// pass makes one pass of the scheduler and returns the one Dispatch it creates, and the account that runs under.
func (w *choiceWorld) pass() (orchestration.Dispatch, string) {
	w.t.Helper()

	require.NoError(w.t, w.orch.NodeHeartbeat(w.t.Context(), w.node.ID))
	out, err := w.orch.Schedule(w.t.Context())
	require.NoError(w.t, err)
	require.Len(w.t, out.Created, 1)
	d, err := w.orch.GetDispatch(w.t.Context(), out.Created[0])
	require.NoError(w.t, err)
	conv, err := w.orch.GetConversation(w.t.Context(), d.ConversationID)
	require.NoError(w.t, err)

	for name, id := range w.ids {
		if id == conv.AccountRef {
			return d, name
		}
	}

	require.FailNow(w.t, "the Dispatch runs under none of the accounts", conv.AccountRef)

	return d, ""
}

// refused ends a Dispatch before its worker began, as agy ends one whose account met its rate limit.
func (w *choiceWorld) refused(d orchestration.Dispatch) {
	w.t.Helper()

	w.calls++
	call := orchestration.NodeCall{NodeID: d.NodeID, DispatchID: d.ID, RequestID: fmt.Sprintf("req_%d", w.calls)}
	accepted, err := w.orch.AcceptDispatch(w.t.Context(), call)
	require.NoError(w.t, err)

	w.calls++
	call.Epoch, call.RequestID = accepted.Epoch, fmt.Sprintf("req_%d", w.calls)
	require.NoError(w.t, w.orch.ReportFinished(w.t.Context(), call, orchestration.Outcome{
		Class:  orchestration.FailureRateLimited,
		Result: orchestration.Result{Summary: "agy: rate limited", CoolingCode: orchestration.CoolingRateLimit},
	}))
}

// takes is what CreateDispatch says of each Antigravity account, given it by name.
func (w *choiceWorld) takes() string {
	w.t.Helper()

	var out []string

	for _, name := range []string{"ag-1", "ag-2", "ag-3"} {
		require.NoError(w.t, w.orch.NodeHeartbeat(w.t.Context(), w.node.ID))
		_, err := w.orch.CreateDispatch(w.t.Context(), w.task("direct-"+name), orchestration.DispatchSpec{
			NodeID: w.node.ID, Worktree: "/srv/wt/" + name, Runtime: "agy", AccountRef: w.ids[name],
		})

		switch {
		case err == nil:
			out = append(out, "takes")
		case errors.Is(err, orchestration.ErrCoolingDown):
			out = append(out, "cools")
		case errors.Is(err, orchestration.ErrUnavailable):
			out = append(out, "unavailable")
		default:
			require.NoError(w.t, err)
		}
	}

	return strings.Join(out, " ")
}

// Scenario (issue #2921): which account a worker and a request get, in each state the first account can be in. The
// scheduler takes the first that can, CreateDispatch takes or refuses the one it is given, and the gateway goes
// through its accounts in turn, for a model the vendor lists by account (TokenFor) and for one it does not (Token).
func TestTheSameAccountIsChosenInEveryWorld(t *testing.T) {
	t.Parallel()

	// The request for any model names a conversation, whose home among the Claude accounts is cl-2.
	each := func(set func(w *choiceWorld, runtime, name string)) func(*choiceWorld) {
		return func(w *choiceWorld) {
			set(w, "antigravity", "ag-1")
			set(w, "claude", "cl-2")
		}
	}
	first := func(w *choiceWorld) orchestration.Dispatch {
		w.task("first")
		d, account := w.pass()
		require.Equal(w.t, "ag-1", account)

		return d
	}

	for name, tc := range map[string]struct {
		set func(w *choiceWorld)
		// waits says the Task of set waits for the pass that is checked; else a new one does.
		waits     bool
		scheduled string
		created   string
		// listed and any are the accounts two requests, one after the other, were sent under.
		listed, any [2]string
	}{
		"free": {
			set:       func(*choiceWorld) {},
			scheduled: "ag-1", created: "takes takes takes",
			listed: [2]string{"ag-1", "ag-2"}, any: [2]string{"cl-2", "cl-2"},
		},
		"the first rests": {
			set: each(func(w *choiceWorld, runtime, name string) {
				require.NoError(w.t, w.orch.CoolAccount(w.t.Context(), runtime, w.ids[name],
					w.clock.Now().Add(time.Hour), orchestration.CoolingUsageLimit, "used"))
			}),
			scheduled: "ag-2", created: "cools takes takes",
			listed: [2]string{"ag-2", "ag-2"}, any: [2]string{"cl-3", "cl-3"},
		},
		"the first's group rests": {
			set:   func(w *choiceWorld) { w.refused(first(w)) },
			waits: true, scheduled: "ag-2", created: "cools takes takes",
			listed: [2]string{"ag-2", "ag-2"}, any: [2]string{"cl-2", "cl-2"},
		},
		"the first needs a login": {
			set: each(func(w *choiceWorld, _, name string) {
				require.NoError(w.t, w.secrets.MarkLoginRequired(w.t.Context(), name, 1))
			}),
			scheduled: "ag-2", created: "unavailable takes takes",
			listed: [2]string{"ag-2", "ag-3"}, any: [2]string{"cl-3", "cl-3"},
		},
		"the first runs three workers": {
			set: func(w *choiceWorld) {
				first(w)

				for _, ref := range []string{"second", "third"} {
					w.task(ref)
					_, account := w.pass()
					require.Equal(w.t, "ag-1", account)
				}
			},
			scheduled: "ag-2", created: "cools takes takes",
			listed: [2]string{"ag-1", "ag-2"}, any: [2]string{"cl-2", "cl-2"},
		},
		"the first two were tried": {
			set: func(w *choiceWorld) {
				w.refused(first(w))
				d, account := w.pass()
				require.Equal(w.t, "ag-2", account)
				w.clock.advance(orchestration.AntigravityRateLimitCooldown + time.Second)
				w.refused(d)

				w.limited["ag-1"], w.limited["cl-2"] = true, true
			},
			waits: true, scheduled: "ag-3", created: "takes cools takes",
			listed: [2]string{"ag-1 ag-3", "ag-3"}, any: [2]string{"cl-2 cl-3", "cl-3"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newChoiceWorld(t)
			tc.set(w)

			if !tc.waits {
				w.task("next")
			}

			_, account := w.pass()
			assert.Equal(t, tc.scheduled, account)
			assert.Equal(t, tc.created, w.takes())

			for i := range 2 {
				assert.Equal(t, tc.listed[i], w.ask("/v1/chat/completions", "ag/"+antigravityFlash), "listed, request %d", i+1)
				assert.Equal(t, tc.any[i], w.ask("/v1/messages", routedClaudeModel), "any, request %d", i+1)
			}
		})
	}
}
