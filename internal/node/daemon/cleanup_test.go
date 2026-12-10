package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

func TestReconnectedSessionWaitsForPreviousCleanup(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	db, err := statedb.Open(ctx, filepath.Join(root, "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	messages := make(chan nodeproto.Type, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow() //nolint:errcheck // test socket
		for {
			var message nodeproto.Message
			if err := wsjson.Read(ctx, conn, &message); err != nil {
				return
			}
			select {
			case messages <- message.Type:
			case <-ctx.Done():
				return
			}
		}
	}))
	defer server.Close()
	cfg := Config{URL: server.URL, WorktreeRoot: root, Maintenance: &Maintenance{}}
	d := New(cfg, db, nil, slog.New(slog.DiscardHandler))
	d.maintenance <- struct{}{}
	locked := true
	defer func() {
		if locked {
			<-d.maintenance
		}
	}()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = d.session(ctx, time.Hour)
	}()
	defer func() {
		cancel()
		<-done
	}()
	select {
	case first := <-messages:
		require.Equal(t, nodeproto.TypeHeartbeat, first)
	case <-ctx.Done():
		t.Fatal("the new connection did not start while cleanup was busy")
	}
	<-d.maintenance
	locked = false
	select {
	case next := <-messages:
		require.Equal(t, nodeproto.TypeCleanupCheck, next)
	case <-ctx.Done():
		t.Fatal("the new connection never started cleanup after the previous session finished")
	}
}

func TestReconnectBackfillsOnlyConfirmedStoppedWorktrees(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("mount identity is unavailable on Windows: the node finds no worktree to clean")
	}
	root := t.TempDir()
	db, err := statedb.Open(t.Context(), filepath.Join(root, "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	run, task, dispatch := platform.NewID("run"), platform.NewID("tsk"), platform.NewID("dsp")
	worktrees := filepath.Join(root, "worktrees")
	homeAlias := filepath.Join(t.TempDir(), "node-home")
	require.NoError(t, os.Symlink(root, homeAlias))
	configuredRoot := filepath.Join(homeAlias, "worktrees")
	worktree := filepath.Join(worktrees, run, task)
	unknown := filepath.Join(worktrees, platform.NewID("run"), platform.NewID("tsk"))
	require.NoError(t, os.MkdirAll(worktree, 0o700))
	require.NoError(t, os.MkdirAll(unknown, 0o700))
	require.NoError(t, os.Symlink(unknown, filepath.Join(filepath.Dir(worktree), platform.NewID("tsk"))))
	alias := filepath.Join(root, "an-open-runs-custom-worktree")
	require.NoError(t, os.Symlink(worktree, alias))

	ctx := t.Context()
	stopped := false
	swept := make(chan struct{}, 1)
	d := New(Config{WorktreeRoot: configuredRoot, Maintenance: &Maintenance{
		NodeHome: root,
		ShimRoot: filepath.Join(root, "run"),
		Stopped: func(id string, _ bool) error {
			if id == dispatch && stopped {
				return nil
			}
			return diskguard.ErrInUse
		},
		CleanWorktree: func(ctx context.Context, path string, _ bool, recheck func() bool) error {
			return diskguard.RemoveManagedTree(ctx, path, "", "", recheck)
		},
		TrimCaches: func(context.Context, func(func())) bool { swept <- struct{}{}; return false },
	}}, db, nil, slog.New(slog.DiscardHandler))

	for round := range 3 {
		stopped = round != 0
		protected := []string{}
		if round == 1 {
			protected = append(protected, alias)
		}
		conn, cancel := context.WithCancel(ctx)
		out, acks := make(chan nodeproto.Message, 1), make(chan nodeproto.CleanupAck, 1)
		var session sync.WaitGroup
		session.Go(func() { d.maintain(conn, out, acks) })
		t.Cleanup(func() {
			cancel()
			session.Wait()
		})
		select {
		case msg := <-out:
			assert.Equal(t, nodeproto.TypeCleanupCheck, msg.Type)
			var check nodeproto.CleanupCheck
			require.NoError(t, json.Unmarshal(msg.Payload, &check))
			assert.Len(t, check.Paths, 2, "a symlink is not a cleanup candidate")
			wirePath := nodeproto.WorktreePath{RunID: run, TaskID: task, Path: filepath.Join(configuredRoot, run, task)}
			assert.Contains(t, check.Paths, wirePath, "the control plane recorded the configured alias")
			acks <- nodeproto.CleanupAck{ID: check.ID, Protected: &protected, Worktrees: []nodeproto.CleanupWorktree{{
				WorktreePath: wirePath,
				Dispatches:   []string{dispatch}, Accepted: []string{dispatch},
			}}}
			if round == 2 {
				assert.Eventually(t, func() bool {
					_, err := os.Lstat(worktree)
					return os.IsNotExist(err)
				}, 3*time.Second, 10*time.Millisecond)
			}
		case <-time.After(3 * time.Second):
			t.Error("no cleanup request after connecting")
		}
		select {
		case msg := <-out:
			var check nodeproto.CleanupCheck
			require.NoError(t, json.Unmarshal(msg.Payload, &check))
			assert.Empty(t, check.Paths, "temp and cache pruning fetch the same protections")
			acks <- nodeproto.CleanupAck{ID: check.ID, Protected: &protected}
		case <-time.After(3 * time.Second):
			t.Error("no protection request for temp and caches")
		}
		select {
		case <-swept:
		case <-time.After(3 * time.Second):
			t.Error("cleanup sweep did not finish")
		}
		cancel()
		session.Wait()
		if round < 2 {
			assert.DirExists(t, worktree, "a live shim or an open Run's alias keeps the worktree")
		}
	}
	assert.DirExists(t, unknown)
}

func TestOversizedCleanupBatchRetriesWithoutDroppingSibling(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("mount identity is unavailable on Windows: the node finds no worktree to clean")
	}
	root := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	db, err := statedb.Open(ctx, filepath.Join(root, "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	paths := []nodeproto.WorktreePath{
		{RunID: "big", TaskID: "task", Path: filepath.Join(root, "big", "task")},
		{RunID: "small", TaskID: "task", Path: filepath.Join(root, "small", "task")},
	}
	var removed []string
	d := New(Config{WorktreeRoot: root, Maintenance: &Maintenance{
		Stopped: func(string, bool) error { return nil },
		CleanWorktree: func(_ context.Context, path string, _ bool, stopped func() bool) error {
			if stopped() {
				removed = append(removed, path)
			}
			return nil
		},
	}}, db, nil, slog.New(slog.DiscardHandler))
	out, acks := make(chan nodeproto.Message), make(chan nodeproto.CleanupAck)
	done := make(chan error, 1)
	go func() { done <- d.cleanBatch(ctx, out, acks, paths, &CleanupReport{}, nil) }()
	protected := []string{}
	dispatch := platform.NewID("dsp")
	for _, batch := range [][]nodeproto.WorktreePath{paths, paths[:1], paths[1:]} {
		select {
		case msg := <-out:
			var check nodeproto.CleanupCheck
			require.NoError(t, json.Unmarshal(msg.Payload, &check))
			require.Equal(t, batch, check.Paths)
			ack := nodeproto.CleanupAck{ID: check.ID, Split: true}
			if batch[0] == paths[1] {
				ack = nodeproto.CleanupAck{ID: check.ID, Protected: &protected, Worktrees: []nodeproto.CleanupWorktree{{
					WorktreePath: paths[1], Dispatches: []string{dispatch}, Accepted: []string{dispatch},
				}}}
			}
			select {
			case acks <- ack:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		case err := <-done:
			t.Fatalf("cleanup ended before checking both siblings: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	require.NoError(t, <-done)
	assert.Equal(t, []string{paths[1].Path}, removed)
}

func TestOfferMeasuresDiskBeforeJournalingAccept(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, err := statedb.Open(ctx, filepath.Join(t.TempDir(), "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	const floor = 5 << 30
	free := int64(0)
	d := New(Config{Disk: func(context.Context) nodeproto.DiskSpace {
		return nodeproto.DiskSpace{FreeBytes: &free, FloorBytes: floor, TrimBytes: 15 << 30}
	}}, db, nil, slog.New(slog.DiscardHandler))
	low, recovered := platform.NewID("dsp"), platform.NewID("dsp")
	require.NoError(t, d.offered(ctx, nodeproto.Offer{DispatchID: low}))
	free = floor
	require.NoError(t, d.offered(ctx, nodeproto.Offer{DispatchID: recovered}))
	reports, err := db.Pending(ctx)
	require.NoError(t, err)
	assert.Len(t, reports, 2)
	for _, report := range reports {
		if report.DispatchID == low {
			assert.Equal(t, nodeproto.ReportLowDisk, report.Kind)
			require.NoError(t, d.acked(ctx, nodeproto.ReportAck{ReportID: report.ReportID, Status: nodeproto.AckCommitted}))
		} else {
			assert.Equal(t, nodeproto.ReportAccept, report.Kind)
		}
	}
	_, err = db.Get(ctx, low)
	require.ErrorIs(t, err, statedb.ErrNotFound)
}

type startProbeRunner struct {
	Runner
	started chan string
	stopped chan string
}

func (r startProbeRunner) Start(_ context.Context, dispatch statedb.Dispatch, _ Reporter) error {
	r.started <- dispatch.ID
	return nil
}

func (r startProbeRunner) Stop(id string) { r.stopped <- id }

func TestReplayedAcceptAndStopBeforeStart(t *testing.T) {
	t.Parallel()
	for _, stop := range []bool{false, true} {
		name := "replayed accept rechecks disk"
		if stop {
			name = "stop cancels start waiting for prune"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db, err := statedb.Open(ctx, filepath.Join(t.TempDir(), "state.db"), time.Now)
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, db.Close()) })
			id := platform.NewID("dsp")
			accept := nodeproto.Report{ReportID: platform.NewID("rep"), DispatchID: id, Kind: nodeproto.ReportAccept}
			_, err = db.AddOffer(ctx, nodeproto.Offer{DispatchID: id}, accept)
			require.NoError(t, err)
			runner := startProbeRunner{started: make(chan string, 1), stopped: make(chan string, 1)}
			free := int64(0)
			if stop {
				free = 5 << 30
			}
			d := New(Config{Disk: func(context.Context) nodeproto.DiskSpace {
				return nodeproto.DiskSpace{FreeBytes: &free, FloorBytes: 5 << 30, TrimBytes: 15 << 30}
			}}, db, runner, slog.New(slog.DiscardHandler))
			d.base = ctx
			d.diskWorkers.Lock()
			ack := nodeproto.ReportAck{ReportID: accept.ReportID, Status: nodeproto.AckCommitted,
				Response: mustJSON(nodeproto.Accepted{Epoch: 1})}
			err = d.acked(ctx, ack)
			if stop {
				d.stop(id)
			}
			d.diskWorkers.Unlock()
			require.NoError(t, err)
			d.starting.Wait()
			assert.Empty(t, runner.started)
			reports, err := db.Pending(ctx)
			require.NoError(t, err)
			require.Len(t, reports, 1)
			want := nodeproto.ReportLowDisk
			if stop {
				want = nodeproto.ReportStopped
			}
			assert.Equal(t, want, reports[0].Kind)
		})
	}
}

func TestBlockedDiskProbeDoesNotHoldNodeMessages(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, err := statedb.Open(ctx, filepath.Join(t.TempDir(), "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	blocked, entered := make(chan struct{}), make(chan struct{}, 1)
	defer close(blocked)
	runner := startProbeRunner{stopped: make(chan string, 1)}
	d := New(Config{Disk: func(context.Context) nodeproto.DiskSpace {
		entered <- struct{}{}
		<-blocked
		return nodeproto.DiskSpace{FloorBytes: 5 << 30, TrimBytes: 5 << 30}
	}}, db, runner, slog.New(slog.DiscardHandler))
	disp := platform.NewID("dsp")
	offer, err := nodeproto.Encode(nodeproto.TypeOffer, nodeproto.Offer{DispatchID: disp})
	require.NoError(t, err)
	stop, err := nodeproto.Encode(nodeproto.TypeStop, nodeproto.Stop{DispatchID: disp})
	require.NoError(t, err)
	go func() {
		_ = d.handle(ctx, offer)
		_ = d.handle(ctx, stop)
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("no measurement")
	}
	select {
	case id := <-runner.stopped:
		assert.Equal(t, disp, id)
	case <-time.After(time.Second):
		t.Fatal("the disk measurement held up Stop")
	}
	require.Eventually(t, func() bool {
		reports, err := db.Pending(ctx)
		return err == nil && len(reports) == 1 && reports[0].Kind == nodeproto.ReportLowDisk
	}, 2*probeLimit, 20*time.Millisecond)
}

func TestAcceptedStartReturnsLowDiskReportError(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, err := statedb.Open(ctx, filepath.Join(t.TempDir(), "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	free := int64(0)
	d := New(Config{Disk: func(context.Context) nodeproto.DiskSpace {
		return nodeproto.DiskSpace{FreeBytes: &free, FloorBytes: 5 << 30, TrimBytes: 15 << 30}
	}}, db, nil, slog.New(slog.DiscardHandler))
	require.ErrorIs(t, d.startAccepted(ctx, statedb.Dispatch{ID: platform.NewID("dsp")}), statedb.ErrNotFound)
}

// Issue #1017: the heartbeat says the volume is still below its floor after a trim, and only while it is.
func TestHeartbeatSaysTheDiskIsBlockedAfterTrimming(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, err := statedb.Open(ctx, filepath.Join(t.TempDir(), "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	const floor = 5 << 30
	free := int64(1 << 30)
	d := New(Config{Disk: func(context.Context) nodeproto.DiskSpace {
		return nodeproto.DiskSpace{FreeBytes: &free, FloorBytes: floor, TrimBytes: 15 << 30}
	}}, db, nil, slog.New(slog.DiscardHandler))
	blocked := func() bool {
		var hb nodeproto.Heartbeat
		require.NoError(t, json.Unmarshal(d.heartbeat(ctx).Payload, &hb))
		require.NotNil(t, hb.Disk)
		return hb.Disk.Blocked
	}

	assert.False(t, blocked(), "below the floor before a trim ran")
	d.diskMu.Lock()
	d.diskBlocked = true
	d.diskMu.Unlock()
	assert.True(t, blocked())
	free = floor
	assert.False(t, blocked(), "space came back before the next trim")
}

// Review round 2 of #1017: a recovery clears what an earlier trim said, so a new drop below the floor is not
// reported blocked until a trim runs after it.
func TestHeartbeatForgetsAnOldTrimAfterARecovery(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, err := statedb.Open(ctx, filepath.Join(t.TempDir(), "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	const floor = 5 << 30
	free := int64(1 << 30)
	d := New(Config{Disk: func(context.Context) nodeproto.DiskSpace {
		return nodeproto.DiskSpace{FreeBytes: &free, FloorBytes: floor, TrimBytes: 15 << 30}
	}}, db, nil, slog.New(slog.DiscardHandler))
	blocked := func() bool {
		var hb nodeproto.Heartbeat
		require.NoError(t, json.Unmarshal(d.heartbeat(ctx).Payload, &hb))
		require.NotNil(t, hb.Disk)
		return hb.Disk.Blocked
	}

	d.diskMu.Lock()
	d.diskBlocked = true
	d.diskMu.Unlock()
	require.True(t, blocked())
	free = floor
	require.False(t, blocked(), "recovered")
	free = 1 << 30
	assert.False(t, blocked(), "a new drop is not blocked before a trim ran after it")
}

// A trim that began before a recovery does not report the next drop blocked (issue #1017).
func TestTrimThatBeganBeforeARecoveryDoesNotSetBlocked(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, err := statedb.Open(ctx, filepath.Join(t.TempDir(), "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	const floor = 5 << 30
	free := int64(1 << 30)
	var d *Daemon
	d = New(Config{
		Disk: func(context.Context) nodeproto.DiskSpace {
			return nodeproto.DiskSpace{FreeBytes: &free, FloorBytes: floor, TrimBytes: 15 << 30}
		},
		Maintenance: &Maintenance{TrimCaches: func(context.Context, func(func())) bool {
			free = floor
			d.heartbeat(ctx)
			free = 1 << 30
			return true
		}},
	}, db, nil, slog.New(slog.DiscardHandler))
	d.trimCaches(ctx, &CleanupReport{})
	var hb nodeproto.Heartbeat
	require.NoError(t, json.Unmarshal(d.heartbeat(ctx).Payload, &hb))
	assert.False(t, hb.Disk.Blocked)
	d.cfg.Maintenance.TrimCaches = func(context.Context, func(func())) bool { return true }
	d.trimCaches(ctx, &CleanupReport{})
	require.NoError(t, json.Unmarshal(d.heartbeat(ctx).Payload, &hb))
	assert.True(t, hb.Disk.Blocked, "a trim after the drop reports it")
}

// Scenario: whileIdle gates pnpm store prune on active dispatches / active in-use workers,
// not on historical stop-unproven dsp_* directories (act_runner runner.go:207-225,254-289).
func TestWhileIdleIgnoresStopUnprovenAndGatesOnLiveDispatches(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	home, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	runRoot := filepath.Join(home, "run")
	legacyID := platform.NewID("dsp")
	require.NoError(t, os.MkdirAll(filepath.Join(runRoot, legacyID), 0o700))

	db, err := statedb.Open(ctx, filepath.Join(home, "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })

	stopErr := fmt.Errorf("%w: pre-identity legacy dir", diskguard.ErrStopUnproven)
	pruned := false
	d := New(Config{Maintenance: &Maintenance{
		NodeHome: home,
		ShimRoot: runRoot,
		Stopped:  func(string, bool) error { return stopErr },
		TrimCaches: func(_ context.Context, whileIdle func(func())) bool {
			whileIdle(func() { pruned = true })
			return false
		},
	}}, db, nil, slog.New(slog.DiscardHandler))

	// 1. Legacy stop-unproven dsp_* dir must not wedge pnpm store prune.
	var r CleanupReport
	d.trimCaches(ctx, &r)
	assert.True(t, pruned, "stop-unproven legacy dsp_* dir must not block pnpm prune")
	assert.Empty(t, r.Kept)

	// 2. ErrInUse (without ErrStopUnproven) must block pnpm store prune and record ClassPnpmStore kept.
	pruned = false
	stopErr = diskguard.ErrInUse
	r = CleanupReport{}
	d.trimCaches(ctx, &r)
	assert.False(t, pruned, "active ErrInUse worker must block pnpm prune")
	assert.Equal(t, []ReportItem{{Class: ClassPnpmStore, ID: legacyID, Reason: KeepInUse}}, r.Kept)

	// 3. An active (non-ended) dispatch in state.db must block pnpm store prune even when Stopped returns nil.
	pruned = false
	stopErr = nil
	liveID := platform.NewID("dsp")
	added, err := db.AddOffer(ctx, nodeproto.Offer{DispatchID: liveID}, nodeproto.Report{
		ReportID: platform.NewID("rep"), Kind: nodeproto.ReportAccept, DispatchID: liveID,
	})
	require.NoError(t, err)
	require.True(t, added)
	r = CleanupReport{}
	d.trimCaches(ctx, &r)
	assert.False(t, pruned, "live dispatch in state.db must block pnpm prune")
}

// Scenario (issue #1756): countLeftovers queries live state on demand rather than snapshotting state.db once before
// scanning, so a Dispatch that arrives while Leftovers is running is seen as live on re-check.
func TestCountLeftoversReadsFreshLiveState(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, err := statedb.Open(ctx, filepath.Join(t.TempDir(), "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })

	lateID := platform.NewID("dsp")
	var before, after bool
	d := New(Config{Maintenance: &Maintenance{
		Leftovers: func(lctx context.Context, isLive func(string) bool) Leftovers {
			before = isLive(lateID)
			added, addErr := db.AddOffer(lctx, nodeproto.Offer{DispatchID: lateID}, nodeproto.Report{
				ReportID: platform.NewID("rep"), Kind: nodeproto.ReportAccept, DispatchID: lateID,
			})
			require.NoError(t, addErr)
			require.True(t, added)
			after = isLive(lateID)

			return Leftovers{}
		},
	}}, db, nil, slog.New(slog.DiscardHandler))

	var r CleanupReport
	d.countLeftovers(ctx, &r)
	require.NotNil(t, r.Leftovers)
	assert.False(t, before, "absent dispatch is not live before it is added")
	assert.True(t, after, "dispatch added during the dry run must be seen as live")
}

// Scenario (issue #1693): node.cleanup_failed logs class, id, and reason without logging a raw filesystem path.
func TestOutcomeCleanupFailedLogOmitsPath(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	d := &Daemon{logger: slog.New(slog.NewTextHandler(&buf, nil))}
	var r CleanupReport

	err := errors.New("remove /secret/worktree/file: permission denied")
	d.outcome(t.Context(), &r, ClassDispatchTemp, "dsp_1", 0, err)

	require.Len(t, r.Failed, 1)
	assert.Equal(t, ClassDispatchTemp, r.Failed[0].Class)
	assert.Equal(t, "dsp_1", r.Failed[0].ID)

	logged := buf.String()
	assert.Contains(t, logged, "event=node.cleanup_failed")
	assert.Contains(t, logged, "id=dsp_1")
	assert.NotContains(t, logged, "path=")
	assert.NotContains(t, logged, "/secret/worktree/file")
}

// Scenario (issue #1693): a dry run still reports Blocked=true from the last real trim even when requestCleanup or
// cleanupProtection fails.
func TestDryRunReportsBlockedWhenProtectionRequestFails(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, err := statedb.Open(ctx, filepath.Join(t.TempDir(), "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })

	d := New(Config{Maintenance: &Maintenance{}}, db, nil, slog.New(slog.DiscardHandler))
	d.diskMu.Lock()
	d.diskBlocked = true
	d.diskMu.Unlock()

	out := make(chan nodeproto.Message, 1)
	acks := make(chan nodeproto.CleanupAck, 1)

	go func() {
		msg := <-out
		var check nodeproto.CleanupCheck
		if json.Unmarshal(msg.Payload, &check) == nil {
			acks <- nodeproto.CleanupAck{ID: check.ID} // Protected == nil -> cleanupProtection fails
		}
	}()

	report := d.cleanupPass(diskguard.WithDryRun(ctx), out, acks)
	assert.True(t, report.DryRun)
	assert.True(t, report.Blocked, "dry run must preserve Blocked=true even when protection lookup fails")
	assert.NotEmpty(t, report.NotLookedAt)
}

func TestCleanupKeptLoggedOnceAndCountedInSummary(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("diskguard.RealDir requires Unix mount identity")
	}

	ctx := t.Context()
	root := t.TempDir()
	shimRoot := filepath.Join(root, "run")
	dspID := platform.NewID("dsp")
	tmpDir := filepath.Join(shimRoot, dspID, "tmp")
	require.NoError(t, os.MkdirAll(tmpDir, 0o700))

	db, err := statedb.Open(ctx, filepath.Join(root, "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })

	var logBuf bytes.Buffer
	reason := "the shim's recorded identity cannot be read"
	d := New(Config{
		WorktreeRoot: filepath.Join(root, "worktrees"),
		Maintenance: &Maintenance{
			NodeHome: root,
			ShimRoot: shimRoot,
			CleanTemp: func(_ context.Context, _ string) error {
				return fmt.Errorf("%w: %s", diskguard.ErrStopUnproven, reason)
			},
			TrimCaches: func(context.Context, func(func())) bool { return false },
		},
	}, db, nil, slog.New(slog.NewJSONHandler(&logBuf, nil)))

	out := make(chan nodeproto.Message, 1)
	acks := make(chan nodeproto.CleanupAck, 1)
	stopAck := make(chan struct{})
	ackDone := make(chan struct{})
	go func() {
		defer close(ackDone)
		empty := []string{}
		for {
			select {
			case <-stopAck:
				return
			case msg := <-out:
				var check nodeproto.CleanupCheck
				if json.Unmarshal(msg.Payload, &check) == nil {
					acks <- nodeproto.CleanupAck{ID: check.ID, Protected: &empty}
				}
			}
		}
	}()
	t.Cleanup(func() {
		close(stopAck)
		<-ackDone
	})

	type logEntry struct {
		Event  string `json:"event"`
		Class  string `json:"class"`
		ID     string `json:"id"`
		Reason string `json:"reason"`
		Kept   int    `json:"kept"`
	}
	runSweep := func() (keptLogs []logEntry, summary logEntry) {
		t.Helper()
		logBuf.Reset()
		d.saveReport(ctx, d.cleanupPass(ctx, out, acks))
		for line := range bytes.SplitSeq(bytes.TrimSpace(logBuf.Bytes()), []byte("\n")) {
			if len(line) == 0 {
				continue
			}
			var e logEntry
			require.NoError(t, json.Unmarshal(line, &e))
			switch e.Event {
			case "node.cleanup_kept":
				keptLogs = append(keptLogs, e)
			case "node.cleanup_report":
				summary = e
			}
		}
		return keptLogs, summary
	}

	// Sweep 1: kept item is logged once and counted in the summary.
	kept, summary := runSweep()
	require.Len(t, kept, 1)
	assert.Equal(t, ClassDispatchTemp, kept[0].Class)
	assert.Equal(t, dspID, kept[0].ID)
	assert.Contains(t, kept[0].Reason, reason)
	assert.Equal(t, 1, summary.Kept)

	// Sweep 2: same item and same reason is not logged again, but still counted in the summary.
	kept, summary = runSweep()
	assert.Empty(t, kept, "repeated keep with the same reason must not log again")
	assert.Equal(t, 1, summary.Kept)

	// Sweep 3: when the reason changes, the item is logged again.
	reason = "run directory is missing"
	kept, summary = runSweep()
	require.Len(t, kept, 1)
	assert.Contains(t, kept[0].Reason, reason)
	assert.Equal(t, 1, summary.Kept)

	// Sweep 4: item is gone; its remembered entry is dropped.
	require.NoError(t, os.RemoveAll(tmpDir))
	kept, summary = runSweep()
	assert.Empty(t, kept)
	assert.Equal(t, 0, summary.Kept)

	// Sweep 5: if the item reappears later, it is logged again.
	require.NoError(t, os.MkdirAll(tmpDir, 0o700))
	kept, summary = runSweep()
	require.Len(t, kept, 1)
	assert.Contains(t, kept[0].Reason, reason)
	assert.Equal(t, 1, summary.Kept)
}

func TestCleanupKeptLogBoundedAndKeepsSkippedClass(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("diskguard.RealDir requires Unix mount identity")
	}

	ctx := t.Context()
	root := t.TempDir()
	shimRoot := filepath.Join(root, "run")
	ids := []string{platform.NewID("dsp"), platform.NewID("dsp"), platform.NewID("dsp")}
	for _, id := range ids {
		require.NoError(t, os.MkdirAll(filepath.Join(shimRoot, id, "tmp"), 0o700))
	}

	db, err := statedb.Open(ctx, filepath.Join(root, "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })

	var logBuf bytes.Buffer
	d := New(Config{
		WorktreeRoot: filepath.Join(root, "worktrees"),
		Maintenance: &Maintenance{
			NodeHome: root,
			ShimRoot: shimRoot,
			CleanTemp: func(_ context.Context, _ string) error {
				return fmt.Errorf("%w: the shim's recorded identity cannot be read", diskguard.ErrStopUnproven)
			},
			TrimCaches: func(context.Context, func(func())) bool { return false },
		},
	}, db, nil, slog.New(slog.NewJSONHandler(&logBuf, nil)))
	d.kept.limit = 2

	out := make(chan nodeproto.Message, 1)
	acks := make(chan nodeproto.CleanupAck, 1)
	var failProtect sync.Mutex
	omitProtected := false
	stopAck := make(chan struct{})
	ackDone := make(chan struct{})
	go func() {
		defer close(ackDone)
		empty := []string{}
		for {
			select {
			case <-stopAck:
				return
			case msg := <-out:
				var check nodeproto.CleanupCheck
				if json.Unmarshal(msg.Payload, &check) == nil {
					failProtect.Lock()
					omit := omitProtected
					failProtect.Unlock()
					if omit {
						acks <- nodeproto.CleanupAck{ID: check.ID}
					} else {
						acks <- nodeproto.CleanupAck{ID: check.ID, Protected: &empty}
					}
				}
			}
		}
	}()
	t.Cleanup(func() {
		close(stopAck)
		<-ackDone
	})

	countKeptLogs := func(passCtx context.Context) int {
		t.Helper()
		logBuf.Reset()
		r := d.cleanupPass(passCtx, out, acks)
		if !r.DryRun {
			d.saveReport(passCtx, r)
		}
		var n int
		for line := range bytes.SplitSeq(bytes.TrimSpace(logBuf.Bytes()), []byte("\n")) {
			if len(line) == 0 {
				continue
			}
			var e struct {
				Event string `json:"event"`
			}
			require.NoError(t, json.Unmarshal(line, &e))
			if e.Event == "node.cleanup_kept" {
				n++
			}
		}
		return n
	}

	// Pass 1: 3 kept items exceed limit=2; all 3 log, map stays bounded at 2.
	assert.Equal(t, 3, countKeptLogs(ctx))
	assert.Len(t, d.kept.logged, 2)

	// Pass 2: the 2 tracked items stay suppressed (no thrashing); only the 1 overflow logs.
	assert.Equal(t, 1, countKeptLogs(ctx))
	assert.Len(t, d.kept.logged, 2)

	// Remove one tracked item so the overflow item can take its slot.
	var trackedID string
	for k := range d.kept.logged {
		trackedID = k.id
		break
	}
	require.NoError(t, os.RemoveAll(filepath.Join(shimRoot, trackedID, "tmp")))

	// Pass 3: the 3rd item replaces the gone item and logs once; Pass 4 logs 0.
	assert.Equal(t, 1, countKeptLogs(ctx))
	assert.Len(t, d.kept.logged, 2)
	assert.Equal(t, 0, countKeptLogs(ctx))

	// Dry run must not re-log already-tracked items or drop them.
	assert.Equal(t, 0, countKeptLogs(diskguard.WithDryRun(ctx)))
	assert.Len(t, d.kept.logged, 2)

	// Pass with missing control-plane protections skips ClassDispatchTemp (NotLookedAt):
	// existing entries must not be dropped, so the next normal pass still logs 0.
	failProtect.Lock()
	omitProtected = true
	failProtect.Unlock()
	_ = countKeptLogs(ctx)
	assert.Len(t, d.kept.logged, 2)

	failProtect.Lock()
	omitProtected = false
	failProtect.Unlock()
	assert.Equal(t, 0, countKeptLogs(ctx))
}
