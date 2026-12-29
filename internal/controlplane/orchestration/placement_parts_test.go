package orchestration

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agyquota"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

// Issue #2921, item 3: each reader of the placement reads only what it uses, and gives what it gave when every one of
// them read everything. Which account a Dispatch or a request gets is TestTheSameAccountIsChosenInEveryWorld in
// internal/controlplane, where the subscriptions are.

// restGroup rests an account for the Gemini models only.
func (w *world) restGroup(accountID string, until time.Time) {
	w.t.Helper()
	_, err := w.db.ExecContext(w.t.Context(), `INSERT INTO account_group_cooldowns
		(runtime, account_ref, quota_group, until, code, reason) VALUES ('antigravity', ?, ?, ?, ?, 'group')`,
		accountID, string(agyquota.Gemini), until.UnixMilli(), CoolingUsageLimit)
	require.NoError(w.t, err)
}

// Scenario: one Antigravity account in each state an account can be in. The accounts, the nodes and the profile's
// availability read as they did.
func TestEachReaderOfThePlacementGivesWhatItGave(t *testing.T) {
	t.Parallel()

	reset := t0.Add(5 * time.Hour)
	needsLogin := func(w *world, accounts []Account) {
		markAccountLoginRequired(w.t, seedAccountSecrets(w.t, w, accounts), accounts[0])
	}
	rests := func(w *world, accounts []Account) {
		require.NoError(w.t, w.s.CoolAccount(w.t.Context(), "antigravity", accounts[0].ID, reset, CoolingUsageLimit, "used"))
	}

	for name, tc := range map[string]struct {
		set       func(w *world, accounts []Account)
		until     *time.Time
		code      string
		reason    string
		groups    map[agyquota.Group]GroupRest
		available profilestore.Availability
		running   int
	}{
		"free": {set: func(*world, []Account) {}, available: profilestore.Availability{Available: true}},
		"resting": {set: rests, until: &reset, code: CoolingUsageLimit, reason: "used",
			available: profilestore.Availability{Reason: ReasonAccountsCooling, At: &reset}},
		"its rest is over": {set: func(w *world, accounts []Account) {
			require.NoError(w.t, w.s.CoolAccount(w.t.Context(), "antigravity", accounts[0].ID, t0, CoolingUsageLimit, "used"))
			w.restGroup(accounts[0].ID, t0)
		}, available: profilestore.Availability{Available: true}},
		"group resting": {set: func(w *world, accounts []Account) { w.restGroup(accounts[0].ID, reset) },
			groups: map[agyquota.Group]GroupRest{
				agyquota.Gemini: {Until: reset, Code: CoolingUsageLimit, Reason: "group", Revision: 1},
			},
			available: profilestore.Availability{Reason: ReasonAccountsCooling, At: &reset}},
		"login needed": {set: needsLogin, available: profilestore.Availability{Reason: ReasonLoginRequired}},
		"login needed and resting": {set: func(w *world, accounts []Account) {
			needsLogin(w, accounts)
			rests(w, accounts)
		}, until: &reset, code: CoolingUsageLimit, reason: "used",
			available: profilestore.Availability{Reason: ReasonLoginRequired}},
		"three workers held": {set: func(w *world, _ []Account) {
			var tasks []NewTask
			for i := range agyWorkersPerAccount {
				tasks = append(tasks, NewTask{Ref: fmt.Sprint("t", i), Profile: "agy-worker", Spec: "work"})
			}
			w.tasks(tasks...)
			require.Len(w.t, w.schedule().Created, agyWorkersPerAccount)
		}, available: profilestore.Availability{Reason: ReasonAccountsCooling}, running: agyWorkersPerAccount},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			w, accounts := newAgyWorld(t, 1)
			tc.set(w, accounts)

			listed, err := w.s.ListAccounts(ctx)
			require.NoError(t, err)
			require.Len(t, listed, 1)
			want := accounts[0]
			want.CoolingUntil, want.CoolingCode, want.CoolingReason, want.GroupCooling = tc.until, tc.code, tc.reason, tc.groups
			assert.Equal(t, want, listed[0])

			nodes, err := w.s.ListNodes(ctx)
			require.NoError(t, err)
			require.Equal(t, []string{"node_a", "node_agy"}, []string{nodes[0].Name, nodes[1].Name})
			assert.Zero(t, nodes[0].Active)
			assert.Equal(t, tc.running, nodes[1].Active)
			assert.Equal(t, Resources{CPUMillis: int64(tc.running) * VPAMinCPUMillis,
				MemoryBytes: int64(tc.running) * VPAMinMemoryBytes}, nodes[1].Requested)
			assert.True(t, nodes[1].Connected)

			for _, n := range nodes {
				one, err := w.s.GetNode(ctx, n.ID)
				require.NoError(t, err)
				assert.Equal(t, n, one)
			}
			_, err = w.s.GetNode(ctx, "nod_none")
			require.ErrorIs(t, err, ErrNotFound)

			rows, err := store.New(w.db).ListNodes(ctx)
			require.NoError(t, err)
			machines, err := w.s.nodesOf(ctx, rows)
			require.NoError(t, err)
			assert.Equal(t, nodes, machines)

			agy, err := w.s.Profiles().GetProfile(ctx, "agy-worker")
			require.NoError(t, err)
			assert.Equal(t, &tc.available, agy.Availability)

			require.NoError(t, w.s.DrainNode(ctx, nodes[1].ID))
			agy, err = w.s.Profiles().GetProfile(ctx, "agy-worker")
			require.NoError(t, err)
			assert.Equal(t, &profilestore.Availability{Reason: ReasonNoNode}, agy.Availability)
		})
	}
}

// Scenario: an agy worker's login is refused, and the one other account of its entry is in each state. The Task goes
// on while that account will serve again without the owner, and is blocked when it will not.
func TestARefusedLoginLeavesTheTaskWhatItLeft(t *testing.T) {
	t.Parallel()

	cool := func(code string) func(*world, []Account) {
		return func(w *world, accounts []Account) {
			require.NoError(w.t, w.s.CoolAccount(w.t.Context(), "antigravity", accounts[1].ID, t0.Add(time.Hour), code, "used"))
		}
	}

	for name, tc := range map[string]struct {
		set  func(w *world, accounts []Account)
		want string
	}{
		"free":          {set: func(*world, []Account) {}, want: "ready:"},
		"resting":       {set: cool(CoolingUsageLimit), want: "ready:"},
		"refused":       {set: cool(CoolingAuth), want: "blocked:needs_auth"},
		"group resting": {set: func(w *world, a []Account) { w.restGroup(a[1].ID, t0.Add(time.Hour)) }, want: "ready:"},
		"login needed": {set: func(w *world, accounts []Account) {
			markAccountLoginRequired(w.t, seedAccountSecrets(w.t, w, accounts), accounts[1])
		}, want: "blocked:needs_auth"},
		"disabled": {set: func(w *world, accounts []Account) {
			require.NoError(w.t, w.s.DisableAccount(w.t.Context(), accounts[1].ID))
		}, want: "blocked:needs_auth"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w, accounts := newAgyWorld(t, 2)
			w.tasks(NewTask{Ref: "a", Profile: "agy-worker", Spec: "work"})
			created := w.schedule().Created
			require.Len(t, created, 1)
			require.Equal(t, accounts[0].ID, w.conversation(w.dispatchOf(created[0]).ConversationID).AccountRef)
			c := w.begin(created[0])

			tc.set(w, accounts)
			w.endsNeedsAuth(c)
			assert.Equal(t, tc.want, w.statuses()["work"])
		})
	}
}

// queryNames keeps the names of the store's queries a pool ran, in order. A test reads it between calls only.
type queryNames struct{ names []string }

func (l *queryNames) add(query string) {
	if rest, ok := strings.CutPrefix(query, "-- name: "); ok {
		name, _, _ := strings.Cut(rest, " ")
		l.names = append(l.names, name)
	}
}

// take is what ran since the last take.
func (l *queryNames) take() []string {
	names := l.names
	l.names = nil

	return names
}

// observedPools gives the world a service whose writer and read pool each log their statements, over the same database.
func (w *world) observedPools(opts ...sqlitetest.ObserveOption) (writer, reader *queryNames) {
	w.t.Helper()

	var path string
	require.NoError(w.t, w.db.QueryRowContext(w.t.Context(),
		"SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&path))

	open := func() (*sql.DB, *queryNames) {
		log := &queryNames{}
		db, err := sqlitetest.OpenObserved(w.t.Context(), sqlite.Config{Path: path}, log.add, opts...)
		require.NoError(w.t, err)
		w.t.Cleanup(func() { _ = db.Close() })

		return db, log
	}
	write, writer := open()
	read, reader := open()

	w.s = New(write, w.clock, w.s.newID, WithReadDB(read))
	w.s.random = func() float64 { return 0.5 }

	return writer, reader
}

// Scenario: the readers outside a pass, each with the statements it needs. The accounts are read on every pick of the
// gateway: no login, no worker and no finished Dispatch is read there.
func TestReadersOutsideAPassReadOnlyWhatTheyUse(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	w, _ := newAgyWorld(t, 1)
	_, reader := w.observedPools()

	nodes := []string{"ListNodes", "CountActiveDispatchesPerNode"}

	_, err := w.s.ListAccounts(ctx)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"ListAccounts", "ListActiveCooldowns", "ListActiveGroupCooldowns"}, reader.take())

	_, err = w.s.ListNodes(ctx)
	require.NoError(t, err)
	assert.ElementsMatch(t, nodes, reader.take())

	_, err = w.s.GetNode(ctx, w.node.ID)
	require.NoError(t, err)
	assert.ElementsMatch(t, nodes, reader.take())

	_, err = w.s.nodesOf(ctx, nil)
	require.NoError(t, err)
	assert.ElementsMatch(t, nodes, reader.take())

	require.NoError(t, profilePlacement{w.s}.SetAvailability(ctx, nil))
	assert.ElementsMatch(t, append(slices.Clone(nodes), "ListAccounts", "ListActiveCooldowns", "ListActiveGroupCooldowns",
		"ListLoginRequiredAccounts", "ListAccountsInWorkers"), reader.take())
}

// placementStatements are what a pass and a CreateDispatch read of the placement, each once, while the gateway has a
// wait stored for a model and no Task's place depends on when a model last answered (issue #2972).
var placementStatements = []string{
	"ListNodes", "CountActiveDispatchesPerNode", "ListAccounts", "CountActiveDispatchesPerBot",
	"ListLoginRequiredAccounts", "ListActiveCooldowns", "ListActiveGroupCooldowns", "ListGatewayModelCooling",
	"ListUnansweredGatewayDispatches", "ListRecentWorkerErrorEntries", "ListRecentActiveDispatches",
	"GetResourceSampleVersion", "ListAccountsInWorkers",
}

// vpaRead is what reads the VPA samples ahead of the writer.
var vpaRead = []string{"GetResourceSampleVersion", "ListRecentDispatchResourceSamples"}

// Scenario: a pass and a CreateDispatch decide on one view: every fact is read in their write transaction, except the
// VPA samples (issue #2921): those are read on the read pool before it, and with nothing changed in between the
// transaction reads only their version.
func TestAPassReadsEveryFactInItsWriteTransaction(t *testing.T) {
	t.Parallel()

	w, _ := newAgyWorld(t, 1)
	w.gatewayCooling("/v1/responses", "codex-subscription/gpt-6.2-sol", t0.Add(time.Hour))
	tasks := w.tasks(specs(2)...)
	writer, reader := w.observedPools()

	require.Len(t, w.schedule().Created, 2)
	names := writer.take()
	at := slices.Index(names, "ListSchedulableTasks")
	require.Positive(t, at)
	assert.ElementsMatch(t, placementStatements, names[:at])
	for _, name := range names[at:] {
		assert.NotContains(t, placementStatements, name, "read once a pass")
	}
	assert.Equal(t, append([]string{"ListSchedulableTasks"}, vpaRead...), reader.take())

	require.NoError(t, w.finish(w.begin(w.dispatchFor(tasks[0].ID)), success("done")))
	next := w.tasks(NewTask{Ref: "next", Profile: "implementer", Spec: "next"})[0]
	w.alive(w.node)
	writer.take()
	reader.take()

	_, err := w.s.CreateDispatch(t.Context(), next.ID, w.spec())
	require.NoError(t, err)
	var read []string
	for _, name := range writer.take() {
		assert.NotEqual(t, "ListRecentDispatchResourceSamples", name)
		if slices.Contains(placementStatements, name) {
			read = append(read, name)
		}
	}
	assert.ElementsMatch(t, placementStatements, read)
	var ahead []string
	for _, name := range reader.take() {
		if slices.Contains(placementStatements, name) || slices.Contains(vpaRead, name) {
			ahead = append(ahead, name)
		}
	}
	assert.Equal(t, vpaRead, ahead)
}

// dispatchFor is the id of the Task's last Dispatch.
func (w *world) dispatchFor(taskID string) string {
	w.t.Helper()
	d, err := store.New(w.db).LastDispatchOfTask(w.t.Context(), taskID)
	require.NoError(w.t, err)

	return d.ID
}

// Scenario: a stale wait of Codex's model holds a Task while another's request has no answer. The gateway's answer is
// committed right before a pass: that pass reads it and places the Task, though Claude's model still cools and a
// Dispatch of another model has no answer.
func TestAnAnswerCommittedBeforeAPassEndsTheWaitInThatPass(t *testing.T) {
	t.Parallel()

	const claude = "claude-subscription/claude-opus-5-5"
	w := roleWorld(t)
	w.tasks(NewTask{Ref: "other", Runtime: "claude", Model: claude, Spec: "other"})
	other := w.next()
	require.Equal(t, claude, other.Model)
	w.gatewayCooling("/v1/messages", claude, t0.Add(3*time.Hour))

	w.codexWaits(t0.Add(2 * time.Hour))
	w.tasks(NewTask{Ref: "asks", Kind: "narrow", Runtime: "codex", Spec: "asks"},
		NewTask{Ref: "waits", Kind: "narrow", Runtime: "codex", Spec: "waits"})
	w.advance(time.Minute)
	w.signIn("codex", "new")
	probe := w.next()
	require.Equal(t, codexModel, probe.Model)
	w.advance(time.Second)
	w.alive(w.node)
	require.Empty(t, w.schedule().Created, "no answer yet")

	w.answered(probe.ID, "ok", 40)
	placed := w.next()
	assert.Equal(t, codexModel, placed.Model)
	assert.NotEqual(t, probe.TaskID, placed.TaskID)

	held := w.tasks(NewTask{Ref: "held", Runtime: "claude", Model: claude, Spec: "held"})[0]
	for _, id := range w.schedule().Created {
		if d := w.dispatchOf(id); d.TaskID == held.ID {
			assert.NotEqual(t, claude, d.Model, "its own wait holds")
		}
	}
}

// answeredModelsBefore is ListAnsweredGatewayModels as it was before issue #2921: it read every request of each key.
const answeredModelsBefore = `
SELECT d.model, CAST(max(u.created_at) AS INTEGER) AS answered_at
FROM dispatches d CROSS JOIN gateway_keys k ON k.dispatch_id = d.id CROSS JOIN gateway_usage u ON u.key_id = k.id
WHERE d.created_at >= ?1 AND u.outcome = 'ok' AND u.source = 'gateway' AND d.model IS NOT NULL
GROUP BY d.model ORDER BY d.model`

// answeredRows writes made-up Dispatches with their keys and requests.
type answeredRows struct {
	t  *testing.T
	db *sql.DB
	n  int
}

func (a *answeredRows) exec(query string, args ...any) {
	a.t.Helper()
	_, err := a.db.ExecContext(a.t.Context(), query, args...)
	require.NoError(a.t, err)
}

func newAnsweredRows(t *testing.T) *answeredRows {
	t.Helper()
	a := &answeredRows{t: t, db: openMigrated(t)}
	a.exec(`INSERT INTO nodes (id, name, status, created_at, updated_at) VALUES ('nod', 'nod', 'active', 1, 1);
		INSERT INTO runs (id, objective, status, created_by, created_at, updated_at)
			VALUES ('run', 'o', 'open', 'owner', 1, 1)`)

	return a
}

// dispatch is a Dispatch for a model, nil for none, made at a time.
func (a *answeredRows) dispatch(model any, at int64) string {
	a.t.Helper()
	a.n++
	id := fmt.Sprintf("%04d", a.n)
	a.exec(`INSERT INTO tasks (id, run_id, position, profile, spec, status, created_at, updated_at)
		VALUES (?1, 'run', ?2, 'p', 's', 'succeeded', 1, 1);
		INSERT INTO conversations (id, task_id, node_id, worktree, runtime, account_ref, status, close_reason, created_at,
			updated_at) VALUES (?1, ?1, 'nod', 'w', 'claude', 'gateway', 'closed', 'interrupted', 1, 1);
		INSERT INTO dispatches (id, task_id, conversation_id, node_id, status, epoch, model, created_at, updated_at,
			settled_at) VALUES (?1, ?1, ?1, 'nod', 'succeeded', 1, ?3, ?4, 1, 1)`, id, a.n, model, at)

	return id
}

func (a *answeredRows) key(dispatch string, revoked any) string {
	a.t.Helper()
	a.n++
	id := fmt.Sprintf("key_%04d", a.n)
	a.exec(`INSERT INTO gateway_keys (id, name, key_hash, models, created_at, dispatch_id, revoked_at)
		VALUES (?1, ?1, ?1, '["*"]', 1, ?2, ?3)`, id, dispatch, revoked)

	return id
}

func (a *answeredRows) request(key, outcome, source string, at int64) {
	a.t.Helper()
	a.n++
	a.exec(`INSERT INTO gateway_usage (id, key_id, model, provider, upstream_model, stream, attempts, outcome, status,
		duration_ms, source, created_at) VALUES (?, ?, 'm', 'p', 'm', 1, 1, ?, 200, 1, ?, ?)`,
		fmt.Sprintf("use_%04d", a.n), key, outcome, source, at)
}

// same asserts that the query gives the rows it gave before for the named models, and returns them.
func (a *answeredRows) same(since int64, models ...string) map[string]int64 {
	a.t.Helper()

	before, err := a.db.QueryContext(a.t.Context(), answeredModelsBefore, since)
	require.NoError(a.t, err)
	defer func() { _ = before.Close() }()

	want := map[string]int64{}
	for before.Next() {
		var (
			model string
			at    int64
		)
		require.NoError(a.t, before.Scan(&model, &at))
		if slices.Contains(models, model) {
			want[model] = at
		}
	}
	require.NoError(a.t, before.Err())
	require.NoError(a.t, before.Close())

	ms := make([]sql.NullString, len(models))
	for i, m := range models {
		ms[i] = sql.NullString{String: m, Valid: true}
	}
	rows, err := store.New(a.db).ListAnsweredGatewayModels(a.t.Context(), store.ListAnsweredGatewayModelsParams{
		Since: since, Models: ms,
	})
	require.NoError(a.t, err)
	got := map[string]int64{}
	for _, row := range rows {
		require.True(a.t, row.Model.Valid)
		got[row.Model.String] = row.AnsweredAt
	}
	require.Len(a.t, rows, len(got), "a row a model")
	assert.Equal(a.t, want, got)

	return got
}

func TestAnsweredModelsAreTheOnesReadBefore(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		set  func(a *answeredRows)
		want map[string]int64
	}{
		"no Dispatch": {set: func(*answeredRows) {}, want: map[string]int64{}},
		"no answer": {set: func(a *answeredRows) {
			a.dispatch("m", 10)
			a.key(a.dispatch("m", 10), nil)
		}, want: map[string]int64{}},
		"a refusal only": {set: func(a *answeredRows) {
			a.request(a.key(a.dispatch("m", 10), nil), "upstream_error", "gateway", 20)
		}, want: map[string]int64{}},
		"a refusal after an answer": {set: func(a *answeredRows) {
			key := a.key(a.dispatch("m", 10), nil)
			a.request(key, "ok", "gateway", 20)
			a.request(key, "upstream_error", "gateway", 30)
		}, want: map[string]int64{"m": 20}},
		"a worker's own row": {set: func(a *answeredRows) {
			a.request(a.key(a.dispatch("own", 10), nil), "ok", "worker", 20)
			key := a.key(a.dispatch("m", 10), nil)
			a.request(key, "ok", "gateway", 20)
			a.request(key, "ok", "worker", 30)
		}, want: map[string]int64{"m": 20}},
		"two keys of one Dispatch": {set: func(a *answeredRows) {
			d := a.dispatch("m", 10)
			a.request(a.key(d, nil), "ok", "gateway", 40)
			a.request(a.key(d, nil), "ok", "gateway", 20)
		}, want: map[string]int64{"m": 40}},
		"two Dispatches of one model": {set: func(a *answeredRows) {
			a.request(a.key(a.dispatch("m", 10), nil), "ok", "gateway", 20)
			a.request(a.key(a.dispatch("m", 11), nil), "ok", "gateway", 30)
			a.key(a.dispatch("m", 12), nil)
		}, want: map[string]int64{"m": 30}},
		"equal times": {set: func(a *answeredRows) {
			key := a.key(a.dispatch("m", 10), nil)
			a.request(key, "upstream_error", "gateway", 20)
			a.request(key, "ok", "gateway", 20)
			a.request(key, "ok", "worker", 20)
			a.request(key, "ok", "gateway", 20)
		}, want: map[string]int64{"m": 20}},
		"a revoked key": {set: func(a *answeredRows) {
			a.request(a.key(a.dispatch("m", 10), int64(25)), "ok", "gateway", 20)
		}, want: map[string]int64{"m": 20}},
		"no model": {set: func(a *answeredRows) {
			a.request(a.key(a.dispatch(nil, 10), nil), "ok", "gateway", 20)
		}, want: map[string]int64{}},
		"made before, answered since": {set: func(a *answeredRows) {
			a.request(a.key(a.dispatch("m", 9), nil), "ok", "gateway", 20)
		}, want: map[string]int64{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			a := newAnsweredRows(t)
			tc.set(a)
			assert.Equal(t, tc.want, a.same(10, "m", "own"))
		})
	}

	t.Run("made-up rows", func(t *testing.T) {
		t.Parallel()

		a := newAnsweredRows(t)
		rng := rand.New(rand.NewPCG(2921, 3)) //nolint:gosec // made-up data from a fixed seed, so that a failure repeats
		pick := func(options ...string) string { return options[rng.IntN(len(options))] }
		for range 60 {
			var model, revoked any = pick("a", "b", "c", "d"), nil
			if rng.IntN(6) == 0 {
				model = nil
			}
			if rng.IntN(3) == 0 {
				revoked = int64(5)
			}
			d := a.dispatch(model, rng.Int64N(20))
			for range rng.IntN(3) {
				key := a.key(d, revoked)
				for range rng.IntN(6) {
					a.request(key, pick("ok", "upstream_error", "client_gone"), pick("gateway", "gateway", "worker"), rng.Int64N(30))
				}
			}
		}
		for since := range int64(21) {
			a.same(since, "a", "b", "c", "d")
			a.same(since, "a", "c")
		}
	})
}

// Scenario: the two reads of a pass that grew with history. The entries that failed lately are found by when they
// settled, not among every Dispatch that ever failed, and the answered models take one request from the end of each
// key's, not all of them.
func TestReadsOfAPassThatGrewWithHistoryUseTheirIndexes(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db := openMigrated(t)
	plan := func(run func(ctx context.Context, q *store.Queries) error) string {
		rec := &queryRecorder{DB: db}
		require.NoError(t, run(ctx, store.New(rec)))

		return queryPlan(ctx, t, db, rec.query, rec.args...)
	}

	failed := plan(func(ctx context.Context, q *store.Queries) error {
		_, err := q.ListRecentWorkerErrorEntries(ctx, sql.NullInt64{Int64: 1, Valid: true})
		return err
	})
	assert.Contains(t, failed, "SEARCH d USING INDEX dispatches_settled (settled_at>?)", failed)

	answered := plan(func(ctx context.Context, q *store.Queries) error {
		_, err := q.ListAnsweredGatewayModels(ctx, store.ListAnsweredGatewayModelsParams{
			Since: 1, Models: []sql.NullString{{String: "m", Valid: true}},
		})
		return err
	})
	assert.Contains(t, answered, "CORRELATED SCALAR SUBQUERY", answered)
	assert.Contains(t, answered, "SEARCH u USING INDEX gateway_usage_key (key_id=?)", answered)
	assert.NotContains(t, answered, "TEMP B-TREE FOR ORDER BY", answered)
}
