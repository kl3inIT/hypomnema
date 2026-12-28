package webpush_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/profilestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/webpush"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// The scenarios of issue #3023, part 1: the owner's phone is told once when work is blocked, or finished and waiting,
// through the real outbox and sender, a fake push service and a clock the scenario moves.

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type blockedWorld struct {
	*world

	clock *testClock
	phone browser
	node  orchestration.Node
	// off is a node that no longer sends heartbeats.
	off  bool
	disk int64
	reqs int
	run1 orchestration.Run
	// prs are the pull requests at the host by number; verdict answers a reviewer's Task, "" leaves it waiting.
	prs     map[int]*githost.RequestState
	verdict func(pr int) string
}

const repoURL = "https://github.com/kl3inIT/hypomnema/pull/"

// newBlockedWorld is a world whose watcher has run once, so what follows is not older than it, with one node that has
// Claude Code, through the gateway, and Codex, and a Run of the chat's Bot.
func newBlockedWorld(t *testing.T) *blockedWorld {
	t.Helper()

	w := &blockedWorld{clock: &testClock{now: time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)}, disk: 100 << 30,
		prs: map[int]*githost.RequestState{}}
	w.world = newWorldAt(t, publicURL, w.clock)
	w.phone = w.subscribe("phone")

	ctx := t.Context()
	_, err := w.svc.Profiles().ApplyProvider(ctx, "",
		"name: model-gateway\nkind: model_gateway\nmodels: [claude-opus-5-5, gpt-6.2-sol]\n")
	require.NoError(t, err)
	w.profile("implementer", "claude\nmodel: {provider: model-gateway}")
	w.reviewers()

	w.node, _, err = w.svc.AddNode(ctx, "server", 4)
	require.NoError(t, err)
	require.NoError(t, w.svc.NodeHello(ctx, w.node.ID, orchestration.Hello{
		WorktreeRoot: "/srv/wt", TaskBranches: true, DiskPolicy: true, Runtimes: []orchestration.RuntimeInfo{
			{Runtime: "claude", Path: "/bin/claude", Version: "1"}, {Runtime: "codex", Path: "/bin/codex", Version: "1"},
		},
	}))
	w.run1, err = w.svc.CreateRun(ctx, orchestration.NewRun{
		Objective: "Ship the push", CreatedBy: "pi", ChatID: w.chat.ID, Bot: orchestration.DefaultBotID,
		Repo: "kl3inIT/hypomnema",
	})
	require.NoError(t, err)

	require.NoError(t, w.svc.TellBlocked(ctx))
	w.clock.advance(2 * time.Minute)
	w.beat()

	return w
}

// reviewers gives every review a model of another vendor than its author's, through the gateway.
func (w *blockedWorld) reviewers() {
	w.t.Helper()

	profiles, ctx := w.svc.Profiles(), w.t.Context()
	for provider, models := range map[string][]string{
		"codex-subscription": {"gpt-6.2-sol"}, "opencode-go": {"deepseek-v4.1-flash"},
		"antigravity-subscription": {"gemini-4-neon-medium", "gemini-4-neon-high"},
		"opencode-free":            {"deepseek-v4.1-flash-free", "muse-ember-1.1-free"},
	} {
		_, err := profiles.AddProviderModels(ctx, provider, models)
		require.NoError(w.t, err)
	}

	require.NoError(w.t, profiles.ApplyRoleRouting(ctx, strings.ReplaceAll(profilestore.DefaultRoleRouting,
		"{runtime: agy, provider: antigravity-subscription, model: gemini-4-neon-high}",
		"{runtime: claude, provider: model-gateway, model: gpt-6.2-sol}")))
}

func (w *blockedWorld) profile(name, runtime string) {
	w.t.Helper()

	_, _, err := w.svc.Profiles().ApplyProfile(w.t.Context(), name,
		"name: "+name+"\ndescription: d\nruntime: "+runtime+"\n")
	require.NoError(w.t, err)
}

// pass is one minute of the control plane: heartbeats, the scheduler, the reaper, the reads of the host, the watcher.
func (w *blockedWorld) pass() {
	w.t.Helper()

	ctx := w.t.Context()

	w.clock.advance(time.Minute)

	w.beat()

	if len(w.prs) > 0 {
		read := func(_ context.Context, f orchestration.FollowedRequest) (githost.Request, githost.RequestState, error) {
			if f.Hint == nil {
				return githost.Request{}, githost.RequestState{}, githost.ErrNoRequest
			}

			return *f.Hint, *w.prs[f.Hint.Number], nil
		}
		require.NoError(w.t, w.svc.FollowPullRequests(ctx, read, true))
		w.work()
	} else {
		_, err := w.svc.Schedule(ctx)
		require.NoError(w.t, err)
	}

	require.NoError(w.t, w.svc.TellBlocked(ctx))
}

// beat is a heartbeat of the node with its disk, unless it is off.
func (w *blockedWorld) beat() {
	w.t.Helper()

	if w.off {
		return
	}

	require.NoError(w.t, w.svc.NodeHeartbeat(w.t.Context(), w.node.ID))
	require.NoError(w.t, w.svc.NodeDisk(w.t.Context(), w.node.ID, nodeproto.DiskSpace{
		FreeBytes: &w.disk, FloorBytes: 5 << 30, TrimBytes: 15 << 30, SampleAt: w.clock.Now().UnixMilli(),
	}))
}

// after passes n minutes with the sender running.
func (w *blockedWorld) after(n int) {
	w.t.Helper()

	for range n {
		w.pass()
		w.sent()
	}
}

// told are the pushes the phone got, title and body.
func (w *blockedWorld) told() []push {
	w.t.Helper()

	var out []push
	for _, r := range w.push.got("phone") {
		out = append(out, w.phone.payload(w.t, r))
	}

	return out
}

// restarted is the control plane after a restart: a new service on the same database.
func (w *blockedWorld) restarted() {
	w.svc = w.restart()
	w.sender = webpush.New(webpush.Config{Store: w.svc, Keys: w.keys, PublicURL: publicURL, Client: w.push.srv.Client()})
}

func (w *blockedWorld) tasks(n int) []orchestration.Task {
	w.t.Helper()

	nts := make([]orchestration.NewTask, n)
	for i := range nts {
		nts[i] = orchestration.NewTask{Ref: fmt.Sprintf("t%d", i), Profile: "implementer", Kind: "narrow",
			Spec: fmt.Sprintf("Build part %d", i)}
	}

	tasks, err := w.svc.CreateTasks(w.t.Context(), w.run1.ID, nts)
	require.NoError(w.t, err)

	return tasks
}

func (w *blockedWorld) say(role orchestration.ChatRole, kind orchestration.ChatKind, text string) {
	w.t.Helper()

	_, err := w.svc.AddChatMessages(w.t.Context(), w.chat.ID, orchestration.NewChatMessage{
		Role: role, Kind: kind, Text: text,
	})
	require.NoError(w.t, err)
}

func (w *blockedWorld) failTurn() {
	w.say(orchestration.ChatSystem, orchestration.ChatFailed, "The model failed: 401")
}

func (w *blockedWorld) codexAccount() {
	w.t.Helper()

	_, err := w.svc.AddAccount(w.t.Context(), "codex", "mine")
	require.NoError(w.t, err)
	w.profile("implementer", "codex")
}

// restAccounts makes every Codex account rest until then.
func (w *blockedWorld) restAccounts(until time.Time) {
	w.t.Helper()

	w.exec(`INSERT INTO account_cooldowns (runtime, account_ref, until, reason)
		SELECT runtime, id, ?, 'usage limit reached' FROM accounts WHERE runtime = 'codex'
		ON CONFLICT DO UPDATE SET until = excluded.until`, until.UnixMilli())
}

func (w *blockedWorld) call(d orchestration.Dispatch, epoch int) orchestration.NodeCall {
	w.reqs++

	return orchestration.NodeCall{
		NodeID: d.NodeID, DispatchID: d.ID, Epoch: epoch, RequestID: fmt.Sprintf("req_%d", w.reqs),
	}
}

func (w *blockedWorld) start(task string) (orchestration.Dispatch, int) {
	w.t.Helper()

	ctx := w.t.Context()
	d, err := w.svc.CreateDispatch(ctx, task, orchestration.DispatchSpec{
		NodeID: w.node.ID, Worktree: "/srv/wt/" + task, Runtime: "claude", AccountRef: profilestore.GatewayAccountRef,
	})
	require.NoError(w.t, err)
	acc, err := w.svc.AcceptDispatch(ctx, w.call(d, 0))
	require.NoError(w.t, err)
	require.NoError(w.t, w.svc.ReportStarted(ctx, w.call(d, acc.Epoch), "pid:42@1", "sess_1"))

	return d, acc.Epoch
}

func (w *blockedWorld) finish(task, summary, pr string) {
	w.t.Helper()

	code := 0
	d, epoch := w.start(task)
	require.NoError(w.t, w.svc.ReportFinished(w.t.Context(), w.call(d, epoch), orchestration.Outcome{
		Result: orchestration.Result{Summary: summary, Exit: orchestration.Exit{Kind: "exited", Code: &code},
			Evidence: []orchestration.Evidence{{Kind: "pull_request", Ref: pr}}},
	}))
}

func head(pr, round int) string { return fmt.Sprintf("%08x%032x", pr*1000+round, 0xabc) }

// open makes n finished author Tasks, each with an open pull request whose checks pass.
func (w *blockedWorld) open(n int) {
	w.t.Helper()

	for i, task := range w.tasks(n) {
		pr := 100 + i
		w.prs[pr] = &githost.RequestState{Status: githost.RequestOpen, Head: head(pr, 0), Branch: "hyp/" + task.ID, Checks: 1,
			Completed: w.clock.Now().Format(time.RFC3339)}
		w.finish(task.ID, "Opened the pull request; a review comes first.", fmt.Sprint(repoURL, pr))
	}
}

// work runs what the control plane asks of workers: a review gives its verdict, a fix pushes a new head, and the
// follow-up to merge ends with the pull request held.
func (w *blockedWorld) work() {
	w.t.Helper()

	tasks, err := w.svc.ListTasks(w.t.Context(), w.run1.ID)
	require.NoError(w.t, err)

	for _, task := range tasks {
		if task.Status != orchestration.TaskReady {
			continue
		}

		var pr int

		for n := range w.prs {
			if strings.Contains(task.Spec, fmt.Sprint(repoURL, n)) || w.prs[n].Branch == "hyp/"+task.ID {
				pr = n
			}
		}

		require.NotZero(w.t, pr, task.Spec)
		url := fmt.Sprint(repoURL, pr)

		switch {
		case strings.HasPrefix(task.Profile, "reviewer"):
			if v := w.verdict(pr); v != "" {
				w.finish(task.ID, "Verdict: "+v+"\nHead: "+w.prs[pr].Head+"\nPull request: "+url+"\n[P1] a finding.", url)
			}
		case task.Continues != "":
			w.prs[pr].Head = head(pr, len(tasks))
			w.finish(task.ID, "Fixed.", url)
		default:
			w.finish(task.ID, "Held for the owner.", url)
		}
	}
}

func (w *blockedWorld) endPRs(status githost.RequestStatus) {
	for _, st := range w.prs {
		st.Status = status
	}
}

// Scenario: each kind of block of the issue's table reaches the phone once after its wait, however long it lasts, and
// one that ends between its queueing and its sending does not.
func TestABlockIsToldOnceAfterItsWait(t *testing.T) {
	t.Parallel()

	week := 7 * 24 * time.Hour

	for _, tc := range []struct {
		name string
		// begin starts the block; early minutes later nothing was said, late minutes later one push was.
		begin       func(w *blockedWorld)
		early, late int
		end         func(w *blockedWorld)
		title, body string
		path        func(w *blockedWorld) string
	}{
		{
			name:  "a turn ended in an error",
			begin: func(w *blockedWorld) { w.failTurn(); w.failTurn() },
			early: 9, late: 11,
			end:   func(w *blockedWorld) { w.say(orchestration.ChatCoordinator, "", "Back again.") },
			title: "stopped on an error", body: "401",
		},
		{
			name:  "no node can run the Tasks",
			begin: func(w *blockedWorld) { w.off = true; w.clock.advance(time.Hour); w.tasks(12) },
			early: 4, late: 6,
			end: func(w *blockedWorld) {
				w.off = false
				require.NoError(w.t, w.svc.NodeHeartbeat(w.t.Context(), w.node.ID))
				w.exec(`UPDATE tasks SET status = 'canceled'`)
			},
			title: "12 Tasks", body: "no connected node",
		},
		{
			name:  "no account can run the Tasks",
			begin: func(w *blockedWorld) { w.profile("implementer", "codex"); w.tasks(12) },
			early: 4, late: 6,
			end:   func(w *blockedWorld) { w.exec(`UPDATE tasks SET status = 'canceled'`) },
			title: "12 Tasks", body: "no account can run it",
		},
		{
			name:  "every node is low on disk",
			begin: func(w *blockedWorld) { w.disk = 0; w.tasks(1) },
			early: 4, late: 7,
			end:   func(w *blockedWorld) { w.exec(`UPDATE tasks SET status = 'canceled'`) },
			title: "a Task cannot start", body: "disk",
		},
		{
			name:  "every account rests",
			begin: func(w *blockedWorld) { w.codexAccount(); w.restAccounts(w.clock.Now().Add(week)); w.tasks(12) },
			early: 4, late: 7,
			end: func(w *blockedWorld) {
				w.exec(`DELETE FROM account_cooldowns`)
				_, err := w.svc.Schedule(w.t.Context())
				require.NoError(w.t, err)
				w.exec(`UPDATE tasks SET status = 'canceled'`)
			},
			title: "12 Tasks", body: "account",
		},
		{
			name: "a worker makes no progress",
			begin: func(w *blockedWorld) {
				w.start(w.tasks(1)[0].ID)
				w.exec(`UPDATE dispatches SET stalled_at = ?`, w.clock.Now().UnixMilli())
			},
			early: 59, late: 61,
			end:   func(w *blockedWorld) { w.exec(`UPDATE dispatches SET stalled_at = NULL`) },
			title: "no progress", body: "Build part 0",
		},
		{
			name: "the review rounds are used up",
			begin: func(w *blockedWorld) {
				w.verdict = func(int) string { return "incorrect" }
				w.open(1)
				for range 10 {
					w.pass()
				}
			},
			early: 45, late: 65,
			end:   func(w *blockedWorld) { w.endPRs(githost.RequestMerged); w.pass() },
			title: "needs your decision", body: "#100",
		},
		{
			name: "a finished pull request is held",
			begin: func(w *blockedWorld) {
				w.verdict = func(int) string { return "correct" }
				w.open(1)
			},
			early: 59, late: 70,
			end:   func(w *blockedWorld) { w.endPRs(githost.RequestMerged); w.pass() },
			title: "1 finished pull request", body: "#100",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			t.Run("told once", func(t *testing.T) {
				t.Parallel()

				w := newBlockedWorld(t)
				w.run()
				// The scenario's own to-do pushes are another kind.
				tc.begin(w)
				w.sent()
				before := len(w.told())
				w.after(tc.early)
				require.Len(t, w.told(), before)
				w.after(tc.late - tc.early)
				require.Len(t, w.told(), before+1)
				got := w.told()[before].Notification
				assert.Contains(t, got.Title, tc.title)
				assert.Contains(t, got.Body, tc.body)
				assert.Equal(t, publicURL+"/chats/"+w.chat.ID, got.Navigate)
				w.after(120)
				assert.Len(t, w.told(), before+1, "the same block says nothing more")
			})

			t.Run("ended before it is sent", func(t *testing.T) {
				t.Parallel()

				w := newBlockedWorld(t)
				tc.begin(w)
				for range tc.late {
					w.pass()
				}
				w.exec(`DELETE FROM push_outbox WHERE kind <> 'blocked'`)
				queued, err := w.svc.QueuedPushes(t.Context(), 50)
				require.NoError(t, err)
				require.Len(t, queued, 1)
				require.True(t, queued[0].Waiting)
				tc.end(w)
				w.run()
				w.after(3)
				assert.Empty(t, w.told())
			})
		})
	}
}

// Scenario: the Bot answers, then fails again: that is a new block. While a turn runs the chat is not blocked.
func TestATurnThatFailsAgainAfterAnAnswerIsToldAgain(t *testing.T) {
	t.Parallel()

	w := newBlockedWorld(t)
	w.run()
	w.failTurn()
	require.NoError(t, w.svc.MarkChatTurn(t.Context(), w.chat.ID, "pi1"))
	w.after(30)
	require.Empty(t, w.told(), "a turn runs")
	require.NoError(t, w.svc.SettleChatTurn(t.Context(), w.chat.ID, "pi1"))
	w.after(2)
	require.Len(t, w.told(), 1)

	w.say(orchestration.ChatCoordinator, "", "Back again.")
	w.after(20)
	w.failTurn()
	w.after(12)
	assert.Len(t, w.told(), 2)
}

// Scenario (the owner's, 2026-12-27): ten pull requests of one Bot get their correct verdicts over 2 h 40 min and are
// then held. He is told once, and never after they merge.
func TestTenFinishedPullRequestsAreOneNotice(t *testing.T) {
	t.Parallel()

	w := newBlockedWorld(t)
	from := w.clock.Now()
	w.verdict = func(pr int) string {
		if w.clock.Now().Sub(from) < time.Duration(pr-100)*17*time.Minute {
			return ""
		}

		return "correct"
	}
	w.open(10)
	w.run()
	w.after(5 * 60)
	require.Len(t, w.told(), 1)
	w.endPRs(githost.RequestMerged)
	w.after(70)
	assert.Len(t, w.told(), 1)
}

// Scenario: pull requests still held a day after their notice are told of again only when another one joined them.
func TestHeldPullRequestsAreToldAgainAfterADayWithANewOne(t *testing.T) {
	t.Parallel()

	w := newBlockedWorld(t)
	second := false
	w.verdict = func(pr int) string {
		if pr == 101 && !second {
			return ""
		}

		return "correct"
	}
	w.open(2)
	w.run()
	w.after(70)
	require.Len(t, w.told(), 1)
	w.clock.advance(24 * time.Hour)
	w.after(5)
	require.Len(t, w.told(), 1, "nothing new to tell")
	second = true
	w.after(70)
	require.Len(t, w.told(), 2)
	assert.Contains(t, w.told()[1].Notification.Title, "2 finished pull requests")
}

// Scenario: A is held since its first notice, B joined it in a second one a day later and is merged. C, finished next,
// waits for the day after the second notice, not the first.
func TestTheDayRunsFromTheLastNotice(t *testing.T) {
	t.Parallel()

	w := newBlockedWorld(t)
	correct := map[int]bool{100: true}
	w.verdict = func(pr int) string {
		if correct[pr] {
			return "correct"
		}

		return ""
	}
	w.open(3)
	w.run()
	w.after(70)
	require.Len(t, w.told(), 1)
	w.clock.advance(24 * time.Hour)

	correct[101] = true
	w.after(70)
	require.Len(t, w.told(), 2)

	w.prs[101].Status = githost.RequestMerged
	correct[102] = true
	w.after(70)
	require.Len(t, w.told(), 2, "an hour after the second notice")
	w.clock.advance(24 * time.Hour)
	w.after(5)
	require.Len(t, w.told(), 3)
	assert.Contains(t, w.told()[2].Notification.Title, "2 finished pull requests")
}

// Scenario: the pull request whose hour was over is merged before its notice is sent. One that was only counted with
// it is told of when its own hour is over.
func TestAFinishedNoticeIsDroppedWithThePullRequestItWasFor(t *testing.T) {
	t.Parallel()

	w := newBlockedWorld(t)
	second := false
	w.verdict = func(pr int) string {
		if pr == 101 && !second {
			return ""
		}

		return "correct"
	}
	w.open(2)
	for range 40 {
		w.pass()
	}
	second = true
	for range 25 {
		w.pass()
	}
	queued, err := w.svc.QueuedPushes(t.Context(), 50)
	require.NoError(t, err)
	require.Len(t, queued, 1)
	require.Contains(t, queued[0].Title, "2 finished pull requests")

	w.prs[100].Status = githost.RequestMerged
	w.pass()
	w.run()
	w.after(5)
	require.Empty(t, w.told())
	w.after(40)
	require.Len(t, w.told(), 1)
	assert.Contains(t, w.told()[0].Notification.Body, "#101")
	assert.NotContains(t, w.told()[0].Notification.Body, "#100")
}

// Scenario: a notice dropped for the pull request it was for leaves the one told of a day before as it was: told of.
func TestADroppedFinishedNoticeTellsNothingAgain(t *testing.T) {
	t.Parallel()

	w := newBlockedWorld(t)
	second := false
	w.verdict = func(pr int) string {
		if pr == 101 && !second {
			return ""
		}

		return "correct"
	}
	w.open(2)
	for range 65 {
		w.pass()
	}
	queued, err := w.svc.QueuedPushes(t.Context(), 50)
	require.NoError(t, err)
	require.Len(t, queued, 1)
	require.NoError(t, w.svc.PushSent(t.Context(), queued[0].Seq))

	w.clock.advance(24 * time.Hour)
	second = true
	for range 65 {
		w.pass()
	}
	queued, err = w.svc.QueuedPushes(t.Context(), 50)
	require.NoError(t, err)
	require.Len(t, queued, 1)
	w.prs[101].Status = githost.RequestMerged
	w.pass()
	w.run()
	w.after(120)
	assert.Empty(t, w.told())
}

// Scenario: a Task told of for low disk waits for a slot once the disk is freed, and the disk fills again within
// minutes: a new block, told of after its own wait.
func TestABlockThatEndedAndCameBackIsToldAgain(t *testing.T) {
	t.Parallel()

	w := newBlockedWorld(t)
	w.run()
	var (
		running []orchestration.Dispatch
		epochs  []int
	)
	for _, task := range w.tasks(4) {
		d, epoch := w.start(task.ID)
		running, epochs = append(running, d), append(epochs, epoch)
	}
	w.disk = 0
	waiting, err := w.svc.CreateTasks(t.Context(), w.run1.ID, []orchestration.NewTask{
		{Ref: "waits", Profile: "implementer", Kind: "narrow", Spec: "Wait for the disk"},
	})
	require.NoError(t, err)
	reason := func() string {
		task, err := w.svc.GetTask(t.Context(), waiting[0].ID)
		require.NoError(t, err)

		return task.WaitingReason
	}
	// A slot is free, so that only the disk is in the way.
	free := func(i int) {
		code := 0
		require.NoError(t, w.svc.ReportFinished(t.Context(), w.call(running[i], epochs[i]), orchestration.Outcome{
			Result: orchestration.Result{Summary: "Done.", Exit: orchestration.Exit{Kind: "exited", Code: &code}},
		}))
	}
	free(0)
	w.after(8)
	require.Len(t, w.told(), 1)
	require.Contains(t, reason(), orchestration.ReasonNodesLowDisk)

	w.exec(`UPDATE nodes SET max_dispatches = 3`)
	w.disk = 100 << 30
	w.after(1)
	require.Contains(t, reason(), orchestration.ReasonNodesFull)

	w.exec(`UPDATE nodes SET max_dispatches = 4`)
	w.disk = 0
	w.after(4)
	require.Contains(t, reason(), orchestration.ReasonNodesLowDisk)
	require.Len(t, w.told(), 1, "the new wait is not over")
	w.after(3)
	require.Len(t, w.told(), 2)
	w.after(60)
	assert.Len(t, w.told(), 2)
}

// Scenario: work that goes on by itself says nothing: accounts that rest for less than the wait, a node that is off
// by name, a node that is full, a limit whose retry runs.
func TestWorkThatGoesOnIsNotTold(t *testing.T) {
	t.Parallel()

	t.Run("a rest shorter than the wait", func(t *testing.T) {
		t.Parallel()

		w := newBlockedWorld(t)
		w.run()
		w.codexAccount()
		w.restAccounts(w.clock.Now().Add(3 * time.Minute))
		w.tasks(1)
		w.after(60)
		assert.Empty(t, w.told())
	})

	t.Run("one account of two rests", func(t *testing.T) {
		t.Parallel()

		w := newBlockedWorld(t)
		w.run()
		w.codexAccount()
		w.restAccounts(w.clock.Now().Add(24 * time.Hour))
		_, err := w.svc.AddAccount(t.Context(), "codex", "second")
		require.NoError(t, err)
		w.tasks(1)
		w.after(60)
		assert.Empty(t, w.told())
	})

	t.Run("the node is full", func(t *testing.T) {
		t.Parallel()

		w := newBlockedWorld(t)
		w.run()
		w.tasks(6)
		w.after(30)
		assert.Empty(t, w.told())
	})

	t.Run("the node the Task names is off", func(t *testing.T) {
		t.Parallel()

		w := newBlockedWorld(t)
		w.run()
		w.off = true
		_, err := w.svc.CreateTasks(t.Context(), w.run1.ID, []orchestration.NewTask{
			{Ref: "named", Profile: "implementer", Kind: "narrow", Spec: "On the laptop", Node: w.node.ID},
		})
		require.NoError(t, err)
		w.after(60)
		assert.Empty(t, w.told())
	})
}

// Scenario: the reason of a Task that waits changes from no node to low disk, as on 2026-12-27: one notice.
func TestATaskWhoseReasonChangesIsToldOnce(t *testing.T) {
	t.Parallel()

	w := newBlockedWorld(t)
	w.run()
	w.off = true
	w.clock.advance(time.Hour)
	w.tasks(2)
	w.after(10)
	require.Len(t, w.told(), 1)
	w.off, w.disk = false, 0
	w.after(120)
	assert.Len(t, w.told(), 1)
}

// Scenario: the control plane restarts in the middle of a wait, and again after the notice.
func TestARestartNeitherLosesNorDoublesANotice(t *testing.T) {
	t.Parallel()

	w := newBlockedWorld(t)
	w.failTurn()
	w.codexAccount()
	w.restAccounts(w.clock.Now().Add(24 * time.Hour))
	w.tasks(3)
	for range 3 {
		w.pass()
	}
	w.restarted()
	for range 10 {
		w.pass()
	}
	w.restarted()
	w.run()
	w.after(60)
	assert.Len(t, w.told(), 2)
}

// Scenario: with the switch off nothing of this kind is sent, a queued one included, the other kinds are, and turning
// it on does not send what was blocked meanwhile.
func TestTheSwitchTurnsOnlyBlockedOff(t *testing.T) {
	t.Parallel()

	w := newBlockedWorld(t)
	ctx := t.Context()
	on, err := w.svc.BlockedPush(ctx)
	require.NoError(t, err)
	require.True(t, on, "on by default")

	w.failTurn()
	for range 12 {
		w.pass()
	}
	require.NoError(t, w.svc.SetBlockedPush(ctx, false))
	w.disk = 0
	w.tasks(1)
	w.run()
	w.after(20)
	require.Empty(t, w.told())
	w.approval("digest")
	w.sent()
	require.Len(t, w.told(), 1)

	require.NoError(t, w.svc.SetBlockedPush(ctx, true))
	w.after(60)
	assert.Len(t, w.told(), 1)
}

// Scenario: the owner turns the switch off while an earlier push of the queue is being sent.
func TestTheSwitchStopsAPushAlreadyInTheQueue(t *testing.T) {
	t.Parallel()

	w := newBlockedWorld(t)
	w.approval("digest")
	w.failTurn()
	for range 12 {
		w.pass()
	}
	w.push.during = func() { assert.NoError(t, w.svc.SetBlockedPush(context.WithoutCancel(t.Context()), false)) }
	w.run()
	w.sent()
	require.Len(t, w.told(), 1)
	assert.Contains(t, w.told()[0].Notification.Title, "approval")
}

// Scenario: the version with this kind starts on a database whose blocks are hours old: none of them is told, one
// that is younger than its wait is, and so is a new one.
func TestBlocksOlderThanTheFirstStartAreNotTold(t *testing.T) {
	t.Parallel()

	w := newBlockedWorld(t)
	w.exec(`UPDATE push_settings SET blocked_from = NULL`)
	w.failTurn()
	w.disk = 0
	w.tasks(4)
	w.clock.advance(3 * time.Hour)
	w.run()
	w.after(60)
	require.Empty(t, w.told())

	w.say(orchestration.ChatCoordinator, "", "Back again.")
	w.failTurn()
	w.after(12)
	assert.Len(t, w.told(), 1)
}
