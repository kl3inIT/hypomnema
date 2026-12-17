package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/kl3inIT/hypomnema/internal/node/diskguard"
	"github.com/kl3inIT/hypomnema/internal/node/dockerreap"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

const cleanupEvery = 5 * time.Minute

// defaultDirtyWorktreeRetention is how long after its Run finished a worktree that holds changes of an ended Task
// is kept before it is saved and removed: the node's retention for a settled Dispatch's run directory (run_gc.go),
// so a worktree goes with its transcript. Codex removes its managed worktrees, a snapshot saved first, once their
// chat is archived (issue #2702).
const defaultDirtyWorktreeRetention = defaultRunDirRetention

// WorktreeSnapshot is what DiscardWorktree saved of a worktree: the file, its size, and how many untracked files
// its limits left out.
type WorktreeSnapshot struct {
	Path    string
	Bytes   int64
	LeftOut int
}

type Maintenance struct {
	NodeHome string
	Binary   string
	ShimRoot string
	// Stopped says whether a Dispatch's worker is proven stopped: nil, or a diskguard.ErrInUse, which is a
	// diskguard.ErrStopUnproven saying why for an ended Dispatch whose stop is not proven (issue #1705).
	Stopped       func(id string, missingOK bool) error
	CleanTemp     func(ctx context.Context, id string) error
	CleanRunDir   func(ctx context.Context, id string) error
	CleanWorktree func(ctx context.Context, path string, hasRepo bool, stopped func() bool) error
	// DiscardWorktree removes a Git worktree as CleanWorktree does, and one holding changes too, after saving them
	// (issue #2702). Nil: such a worktree is kept.
	DiscardWorktree func(ctx context.Context, path string, stopped func() bool) (WorktreeSnapshot, error)
	// DirtyWorktreeRetention overrides defaultDirtyWorktreeRetention when positive.
	DirtyWorktreeRetention time.Duration
	// RunDirRetention and RunDirMaxBytes override the settled run-directory GC defaults when positive (issue #2082).
	RunDirRetention time.Duration
	RunDirMaxBytes  int64
	// ConversationRetention and ConversationMaxBytes override the inactive conversation-directory GC defaults
	// when positive (OpenClaw store-maintenance.ts:26-34,82-120; Hermes session_reaper.py:217-272).
	ConversationRetention time.Duration
	ConversationMaxBytes  int64
	// Now overrides time.Now in cleanup passes when set (for deterministic tests).
	Now func() time.Time
	// TrimCaches frees room on the worktree volume and reports whether it is still below its byte or inode floor.
	TrimCaches func(ctx context.Context, whileIdle func(func())) (blocked bool)
	// CacheAges measures the build caches by age, for the record of a pass that left the node blocked or of a
	// dry run (issue #1472, section 6).
	CacheAges func(ctx context.Context) *diskguard.CacheAges
	// ProcessesUsing says which of the directories a process uses, and whether that could be known, in one scan;
	// ProcessesUsingAny when nil.
	ProcessesUsing func(dirs []string) (inUse map[string]bool, known bool)
	// Leftovers counts what Dispatches that are not live left running, for a dry run only; live says the node holds a
	// Dispatch that has not ended (issue #1705, D5). Nil: nothing is counted.
	Leftovers func(ctx context.Context, live func(id string) bool) Leftovers
	// Docker is the Docker Engine the node's Dispatches reach, whose objects of theirs it removes (issue #2593); each
	// pass probes it again while it is off (issue #2604). Nil: the node does not look at Docker.
	Docker *dockerreap.Watch
}

func (d *Daemon) maintain(ctx context.Context, out chan<- nodeproto.Message, acks <-chan nodeproto.CleanupAck) {
	select {
	case d.maintenance <- struct{}{}:
		defer func() { <-d.maintenance }()
	case <-ctx.Done():
		return
	}

	ticker := time.NewTicker(cleanupEvery)
	defer ticker.Stop()

	for ctx.Err() == nil {
		d.saveReport(ctx, d.cleanupPass(ctx, out, acks))

		select {
		case <-ctx.Done():
			return
		case reply := <-d.dryRuns:
			reply <- d.cleanupPass(diskguard.WithDryRun(ctx), out, acks)
		case <-ticker.C:
		}
	}
}

// cleanupPass is one pass of the node's cleanup, and its record. A dry run runs every check, the control plane's
// included, and removes nothing (Hermes' `worktree prune --dry-run`, t3code's manual run, Orca's preview; issue
// #1472, section 7); it trims no cache, since a trim's decisions are what each removal leaves free.
func (d *Daemon) cleanupPass(ctx context.Context, out chan<- nodeproto.Message, acks <-chan nodeproto.CleanupAck,
) CleanupReport {
	r := CleanupReport{At: time.Now().UTC(), DryRun: diskguard.DryRun(ctx)}
	// First, and without the control plane: only the node's own state says which Dispatches are live, and the first
	// pass after a restart is the runner's cleanup at the next job's start.
	d.cleanDocker(ctx, &r)
	keptWorktreeDispatches := d.cleanWorktrees(ctx, out, acks, &r)
	ack, err := d.requestCleanup(ctx, out, acks, nil)
	if err == nil {
		var guarded context.Context
		guarded, err = d.cleanupProtection(ctx, ack)
		if err == nil {
			d.cleanTemps(guarded, &r)
			d.cleanConversationTemps(guarded, &r)
			d.cleanConversationDirs(guarded, &r)
			d.cleanRunDirs(guarded, &r, keptWorktreeDispatches)
			if r.DryRun {
				r.notLookedAt(ClassGoCache, "a dry run trims no cache")
			} else {
				r.Blocked = d.trimCaches(guarded, &r)
			}
		}
	}
	if err != nil {
		d.cleanupWarning(ctx, d.cfg.WorktreeRoot, err)
		r.notLookedAt(ClassDispatchTemp, "no protections from the control plane")
		if d.cfg.Maintenance.CleanRunDir != nil {
			r.notLookedAt(ClassDispatchRun, "no protections from the control plane")
		}
		r.notLookedAt(ClassConversationTemp, "no protections from the control plane")
		r.notLookedAt(ClassConversationDir, "no protections from the control plane")
		r.notLookedAt(ClassGoCache, "no protections from the control plane")
	}
	if r.DryRun {
		// What the last real trim found, which a heartbeat's recovery clears (issue #1517; also when
		// requestCleanup or cleanupProtection fails, issue #1693).
		d.diskMu.Lock()
		r.Blocked = d.diskBlocked
		d.diskMu.Unlock()
		d.countLeftovers(ctx, &r)
	}
	if (r.Blocked || r.DryRun) && d.cfg.Maintenance.CacheAges != nil && ctx.Err() == nil {
		r.GoCache = d.cfg.Maintenance.CacheAges(ctx)
	}
	if n := d.kept.finishPass(ctx, r); n > 0 {
		d.logger.WarnContext(ctx, "keeping more items than the node logs one by one",
			slog.String("event", "node.cleanup_kept_untracked"), slog.Int("count", n), slog.Int("tracked", d.kept.cap()))
	}
	return r
}

// countLeftovers counts, for a dry run, what the Dispatches the node does not hold live left running (issue #1705, D5).
// It needs no control plane: a Dispatch is live while the node's state holds it and it has not ended. Each live check
// queries state.db directly via d.Live rather than a pre-scan snapshot so a Dispatch that starts during the scan is
// seen as live (issue #1756).
func (d *Daemon) countLeftovers(ctx context.Context, r *CleanupReport) {
	if d.cfg.Maintenance.Leftovers == nil || ctx.Err() != nil {
		return
	}
	if _, err := d.db.List(ctx); err != nil {
		r.notLookedAt(ClassLeftovers, "the node's state could not be read")
		return
	}
	count := d.cfg.Maintenance.Leftovers(ctx, func(id string) bool { return d.Live(ctx, id) })
	r.Leftovers = &count
}

// Live says the node holds the Dispatch and it has not ended; one whose state cannot be read is taken for live, so
// the owner's command kills nothing of it (issue #1705).
func (d *Daemon) Live(ctx context.Context, id string) bool {
	held, err := d.db.Get(ctx, id)
	if errors.Is(err, statedb.ErrNotFound) {
		return false
	}
	return err != nil || held.State != statedb.StateEnded
}

// trimCaches trims the caches and keeps whether the volume is still below its floor. A recovery a heartbeat saw while
// the trim ran clears what it says: a later drop is reported blocked only by a trim that ran after it (issue #1017).
func (d *Daemon) trimCaches(ctx context.Context, r *CleanupReport) bool {
	d.diskMu.Lock()
	before := d.diskRecoveries
	d.diskMu.Unlock()

	blocked := d.cfg.Maintenance.TrimCaches(ctx, func(prune func()) { d.whileIdle(ctx, prune, r) })

	d.diskMu.Lock()
	d.diskBlocked = blocked && d.diskRecoveries == before
	d.diskMu.Unlock()
	return blocked
}

func (d *Daemon) cleanWorktrees(ctx context.Context, out chan<- nodeproto.Message, acks <-chan nodeproto.CleanupAck,
	r *CleanupReport,
) map[string]struct{} {
	kept := map[string]struct{}{}
	root := d.worktreeScanRoot()
	if !diskguard.RealDir(root) {
		return kept
	}

	var batch []nodeproto.WorktreePath
	for _, run := range listedDirs(root, "run") {
		runDir := filepath.Join(root, run)
		if !diskguard.SameVolume(root, runDir) {
			continue
		}

		for _, task := range listedDirs(runDir, "tsk") {
			wp := nodeproto.WorktreePath{
				RunID: run, TaskID: task, Path: filepath.Join(d.cfg.WorktreeRoot, run, task),
			}
			d.kept.markPresent(r.DryRun, ClassWorktree, worktreeID(wp))
			batch = append(batch, wp)
			if len(batch) == nodeproto.CleanupBatchSize {
				if err := d.cleanBatch(ctx, out, acks, batch, r, kept); err != nil {
					d.cleanupWarning(ctx, root, err)
					r.notLookedAt(ClassWorktree, "no answer from the control plane")
					return kept
				}
				batch = batch[:0]
			}
		}
	}

	if len(batch) > 0 {
		if err := d.cleanBatch(ctx, out, acks, batch, r, kept); err != nil {
			d.cleanupWarning(ctx, root, err)
			r.notLookedAt(ClassWorktree, "no answer from the control plane")
		}
	}
	return kept
}

func (d *Daemon) worktreeScanRoot() string {
	root := filepath.Clean(d.cfg.WorktreeRoot)
	if filepath.Base(root) == "worktrees" {
		if parent, err := filepath.EvalSymlinks(filepath.Dir(root)); err == nil && parent == d.cfg.Maintenance.NodeHome {
			return filepath.Join(parent, "worktrees")
		}
	}
	return root
}

func (d *Daemon) cleanBatch(ctx context.Context, out chan<- nodeproto.Message, acks <-chan nodeproto.CleanupAck,
	paths []nodeproto.WorktreePath, r *CleanupReport, kept map[string]struct{},
) error {
	if len(paths) == 0 {
		return nil
	}
	ack, err := d.requestCleanup(ctx, out, acks, paths)
	if err != nil {
		return err
	}
	if ack.Split {
		if len(paths) == 1 {
			d.cleanupWarning(ctx, paths[0].Path, errors.New("the cleanup confirmation exceeds the node message limit"))
			r.Failed = append(r.Failed, ReportItem{Class: ClassWorktree, ID: worktreeID(paths[0]),
				Reason: "the cleanup confirmation exceeds the node message limit"})
			return nil
		}
		middle := len(paths) / 2
		return errors.Join(d.cleanBatch(ctx, out, acks, paths[:middle], r, kept),
			d.cleanBatch(ctx, out, acks, paths[middle:], r, kept))
	}
	ctx, err = d.cleanupProtection(ctx, ack)
	if err != nil {
		return err
	}
	home := d.cfg.Maintenance.NodeHome
	allowed := filepath.Join(home, "worktrees")
	root := d.worktreeScanRoot()
	if !diskguard.RealDir(root) {
		return nil
	}
	for _, path := range paths {
		confirmed := slices.ContainsFunc(ack.Worktrees, func(tree nodeproto.CleanupWorktree) bool {
			return tree.WorktreePath == path && len(tree.Accepted) > 0
		})
		if !confirmed {
			r.kept(ClassWorktree, worktreeID(path), keptWorktreeReason(ack.Kept, path))
		}
	}
	for _, tree := range ack.Worktrees {
		if ctx.Err() != nil || len(tree.Accepted) == 0 || !slices.Contains(paths, tree.WorktreePath) {
			continue
		}
		id := worktreeID(tree.WorktreePath)
		tree.Path = filepath.Join(root, tree.RunID, tree.TaskID)

		stopped := func() bool {
			return d.worktreeStopped(ctx, tree) == nil
		}
		if err := d.worktreeStopped(ctx, tree); errors.Is(err, diskguard.ErrStopUnproven) {
			d.stopUnproven(ctx, r, ClassWorktree, id, err)
			keepDispatches(kept, tree.Dispatches)
			continue
		} else if err != nil {
			r.kept(ClassWorktree, id, KeepInUse)
			keepDispatches(kept, tree.Dispatches)
			continue
		}
		byBoot := d.provenByBoot(tree.Dispatches)
		_, bytes := diskguard.TreeSize(ctx, tree.Path)
		err := d.cfg.Maintenance.CleanWorktree(ctx, tree.Path, tree.HasRepo, stopped)
		if errors.Is(err, diskguard.ErrDirty) && tree.HasRepo && d.dirtyWorktreeDue(tree) {
			var saved WorktreeSnapshot
			if saved, err = d.cfg.Maintenance.DiscardWorktree(ctx, tree.Path, stopped); err == nil && !r.DryRun &&
				saved.Path != "" {
				r.saved(home, id, tree.TaskEnded, saved)
			}
		}
		d.outcome(ctx, r, ClassWorktree, id, bytes, err)
		if err != nil || r.DryRun {
			keepDispatches(kept, tree.Dispatches)
			continue
		}
		if len(byBoot) > 0 {
			d.logger.InfoContext(ctx, "freed a worktree: its legacy Dispatches' stop is proven by the boot",
				slog.String("event", "node.stop_proven_by_boot"), slog.String("path", tree.Path),
				slog.Any("dispatch_ids", byBoot), slog.String("proof", shim.BootProof))
		}
		runDir := filepath.Dir(tree.Path)
		if ctx.Err() == nil {
			_ = diskguard.RemoveEmptyChild(ctx, runDir, home, allowed)
		}
	}

	return nil
}

// dirtyWorktreeDue says a worktree that holds changes may be saved and removed: its Task ended and its Run finished
// at least the retention ago. Codex does it for any outcome of the chat; t3code only for a finished thread
// (apps/server/src/storageCleanup.ts:1717 at 29ef2e201d4d).
func (d *Daemon) dirtyWorktreeDue(tree nodeproto.CleanupWorktree) bool {
	if d.cfg.Maintenance.DiscardWorktree == nil || tree.TaskEnded == "" || tree.RunEndedAt <= 0 {
		return false
	}
	retention := d.cfg.Maintenance.DirtyWorktreeRetention
	if retention <= 0 {
		retention = defaultDirtyWorktreeRetention
	}
	now := time.Now
	if d.cfg.Maintenance.Now != nil {
		now = d.cfg.Maintenance.Now
	}
	return now().Sub(time.UnixMilli(tree.RunEndedAt)) >= retention
}

func (d *Daemon) requestCleanup(ctx context.Context, out chan<- nodeproto.Message, acks <-chan nodeproto.CleanupAck,
	paths []nodeproto.WorktreePath,
) (nodeproto.CleanupAck, error) {
	check := nodeproto.CleanupCheck{ID: d.newID("cln"), Paths: paths}
	msg, err := nodeproto.Encode(nodeproto.TypeCleanupCheck, check)
	if err != nil {
		return nodeproto.CleanupAck{}, err
	}
	return awaitCleanup(ctx, out, acks, msg, check.ID)
}

func (d *Daemon) cleanupProtection(ctx context.Context, ack nodeproto.CleanupAck) (context.Context, error) {
	if ack.Protected == nil {
		return ctx, fmt.Errorf("the control plane did not identify protected worktrees")
	}
	paths := slices.Clone(*ack.Protected)
	if d.cfg.Maintenance.Binary != "" {
		paths = append(paths, d.cfg.Maintenance.Binary)
	}
	held, err := d.db.List(ctx)
	if err != nil {
		return ctx, err
	}
	for _, dispatch := range held {
		if dispatch.State != statedb.StateEnded && dispatch.Offer.Worktree != "" {
			paths = append(paths, dispatch.Offer.Worktree)
		}
	}
	return diskguard.WithProtection(ctx, paths...), nil
}

func awaitCleanup(ctx context.Context, out chan<- nodeproto.Message, acks <-chan nodeproto.CleanupAck,
	msg nodeproto.Message, id string,
) (nodeproto.CleanupAck, error) {
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()

	select {
	case out <- msg:
	case <-ctx.Done():
		return nodeproto.CleanupAck{}, ctx.Err()
	}

	for {
		select {
		case ack := <-acks:
			if ack.ID == id {
				return ack, nil
			}
		case <-ctx.Done():
			return nodeproto.CleanupAck{}, ctx.Err()
		}
	}
}

// provenByBoot names the Dispatches whose legacy run directory proves their stop by the boot (shim.WrittenBeforeBoot,
// issue #2577), for the line that logs a worktree's freeing on that proof as CleanRunDir logs a run directory's.
func (d *Daemon) provenByBoot(ids []string) []string {
	if d.cfg.Maintenance.ShimRoot == "" {
		return nil
	}
	var out []string
	for _, id := range ids {
		if platform.IsID("dsp", id) && shim.WrittenBeforeBoot(filepath.Join(d.cfg.Maintenance.ShimRoot, id)) {
			out = append(out, id)
		}
	}
	return out
}

// worktreeStopped says whether every Dispatch of a worktree is proven stopped: nil, or why not, as Maintenance's
// Stopped says it.
func (d *Daemon) worktreeStopped(ctx context.Context, tree nodeproto.CleanupWorktree) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	held, err := d.db.List(ctx)
	if err != nil {
		return err
	}
	var paths []string
	for _, h := range held {
		if h.State == statedb.StateEnded {
			continue
		}
		if slices.Contains(tree.Dispatches, h.ID) {
			return diskguard.ErrInUse
		}
		if h.Offer.Worktree != "" {
			paths = append(paths, h.Offer.Worktree)
		}
	}
	if len(paths) > 0 && diskguard.Protect(diskguard.WithProtection(ctx, paths...), tree.Path, "", "") != nil {
		return diskguard.ErrInUse
	}
	for _, id := range tree.Dispatches {
		if !platform.IsID("dsp", id) {
			return diskguard.ErrInUse
		}
		if err := d.cfg.Maintenance.Stopped(id, !slices.Contains(tree.Accepted, id)); err != nil {
			return err
		}
	}

	return ctx.Err()
}

// cleanDocker counts what each of the node's Dispatches holds in Docker, its containers' writable layers and its
// volumes, and removes what belongs to one the node no longer holds live: one that ended, or ended while the node was
// down (issue #2593). GitHub's runner removes its labeled containers at the next job's start in the same way
// (src/Runner.Worker/ContainerOperationProvider.cs:74-90 at 75697f7df6b1). A Docker object without the node's labels
// is never looked at.
func (d *Daemon) cleanDocker(ctx context.Context, r *CleanupReport) {
	reaper := d.cfg.Maintenance.Docker.Refresh(ctx).Reaper(d.logger)
	if reaper == nil {
		return
	}

	// Only what is removed is sized: what a live Dispatch holds is kept whatever its size.
	live := map[string]bool{}
	usage, err := reaper.Usage(ctx, func(id string) bool {
		live[id] = d.Live(ctx, id)
		return !live[id]
	})
	if err != nil {
		if ctx.Err() == nil {
			d.logger.WarnContext(ctx, "could not list the Dispatches' Docker objects",
				slog.String("event", "node.docker_failed"), slog.String("error", err.Error()))
		}
		r.notLookedAt(ClassDocker, "the Docker Engine did not answer")

		return
	}

	for _, id := range slices.Sorted(maps.Keys(usage)) {
		if ctx.Err() != nil {
			return
		}
		d.kept.markPresent(r.DryRun, ClassDocker, id)

		if live[id] {
			r.kept(ClassDocker, id, KeepInUse)
			continue
		}

		var err error
		if !r.DryRun {
			_, err = reaper.Remove(ctx, id)
		}
		d.outcome(ctx, r, ClassDocker, id, usage[id].Bytes, err)
	}
}

func (d *Daemon) cleanTemps(ctx context.Context, r *CleanupReport) {
	held, err := d.db.List(ctx)
	if err != nil {
		d.cleanupWarning(ctx, d.cfg.Maintenance.ShimRoot, err)
		r.notLookedAt(ClassDispatchTemp, "the node's state could not be read")
		return
	}
	for _, id := range listedDirs(d.cfg.Maintenance.ShimRoot, "dsp") {
		if ctx.Err() != nil {
			return
		}
		path := filepath.Join(d.cfg.Maintenance.ShimRoot, id, "tmp")
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			continue
		}
		d.kept.markPresent(r.DryRun, ClassDispatchTemp, id)
		if slices.ContainsFunc(held, func(h statedb.Dispatch) bool { return h.ID == id && h.State != statedb.StateEnded }) {
			r.kept(ClassDispatchTemp, id, KeepInUse)
			continue
		}
		_, bytes := diskguard.TreeSize(ctx, path)
		d.outcome(ctx, r, ClassDispatchTemp, id, bytes, d.cfg.Maintenance.CleanTemp(ctx, id))
	}
}

// worktreeID is a worktree's ids, <run>/<task>, as the record names it.
func worktreeID(path nodeproto.WorktreePath) string {
	return path.RunID + "/" + path.TaskID
}

// keptWorktreeReason returns the reason the control plane gave for not approving path, falling back to KeepOpenRun
// when talking to an older control plane that omits Kept.
func keptWorktreeReason(kept []nodeproto.KeptWorktree, path nodeproto.WorktreePath) string {
	if idx := slices.IndexFunc(kept, func(k nodeproto.KeptWorktree) bool {
		return k.WorktreePath == path && k.Reason != ""
	}); idx >= 0 {
		return kept[idx].Reason
	}
	return KeepOpenRun
}

// whileIdle runs the pnpm store's prune only while no worker is actually running: no Dispatch is live in
// state.db and no dsp_* directory reports an active in-use worker (ErrInUse without ErrStopUnproven).
// Historical pre-identity or stop-unproven dsp_* directories do not wedge pnpm store prune
// (act_runner internal/app/run/runner.go:207-225,254-289).
func (d *Daemon) whileIdle(ctx context.Context, prune func(), r *CleanupReport) {
	if !d.diskWorkers.TryLock() {
		return
	}
	defer d.diskWorkers.Unlock()

	held, err := d.db.List(ctx)
	if err != nil || slices.ContainsFunc(held, func(h statedb.Dispatch) bool { return h.State != statedb.StateEnded }) {
		return
	}
	root := d.cfg.Maintenance.ShimRoot
	if _, err := os.Lstat(root); !os.IsNotExist(err) && !diskguard.RealDir(root) {
		return
	}
	entries, err := os.ReadDir(root)
	if err != nil && !os.IsNotExist(err) {
		return
	}
	for _, entry := range entries {
		if !platform.IsID("dsp", entry.Name()) {
			continue
		}
		if err := d.cfg.Maintenance.Stopped(entry.Name(), false); err != nil {
			if errors.Is(err, diskguard.ErrStopUnproven) {
				continue
			}
			if r != nil {
				r.kept(ClassPnpmStore, entry.Name(), KeepInUse)
			}
			return
		}
	}
	if ctx.Err() == nil {
		prune()
	}
}

func listedDirs(root, prefix string) []string {
	if !diskguard.RealDir(root) {
		return nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var dirs []string
	for _, entry := range entries {
		if entry.IsDir() && platform.IsID(prefix, entry.Name()) {
			dirs = append(dirs, entry.Name())
		}
	}
	return dirs
}

func (d *Daemon) cleanupWarning(ctx context.Context, path string, err error) {
	if ctx.Err() == nil {
		d.logger.WarnContext(ctx, "keeping a managed directory", slog.String("event", "node.cleanup_kept"),
			slog.String("path", path), slog.String("reason", err.Error()))
	}
}

func deliverCleanup(ctx context.Context, payload json.RawMessage, acks chan<- nodeproto.CleanupAck) error {
	if acks == nil {
		return nil
	}
	var ack nodeproto.CleanupAck
	if err := json.Unmarshal(payload, &ack); err != nil {
		return fmt.Errorf("decoding cleanup confirmation: %w", err)
	}
	select {
	case acks <- ack:
	case <-ctx.Done():
	default:
	}
	return nil
}
