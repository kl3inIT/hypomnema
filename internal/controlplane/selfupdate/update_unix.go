//go:build unix

package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/kl3inIT/hypomnema/deploy/coordinator"
	"github.com/kl3inIT/hypomnema/internal/controlplane/agentclis"
	"github.com/kl3inIT/hypomnema/internal/controlplane/coordinatorsync"
	"github.com/kl3inIT/hypomnema/internal/shared/release"
)

// Update holds the lock, and when the release is newer than the installed control plane downloads it, checks it
// and has it install itself. It says what it did on Out; nothing newer is not an error.
func Update(ctx context.Context, o Options) error {
	if err := os.MkdirAll(o.State, 0o700); err != nil {
		return fmt.Errorf("making %s: %w", o.State, err)
	}

	unlock, err := lock(filepath.Join(o.State, "lock"))
	if err != nil {
		return err
	}
	defer unlock()

	// The installed release is this binary's own version: the root-owned /usr/local/bin/hypomnema that runs this is
	// put in place with the control plane by every update. The control plane's own binary is its user's and is never
	// run as root.
	current := o.Current
	reports := o.reports()

	m, err := release.ReadManifest(ctx, o.HTTP, o.manifestURL())
	if err != nil {
		return err
	}

	if !release.Newer(m.Version, current) {
		o.printf("the control plane is at %s; the release is %s: nothing to do\n", current, m.Version)

		return o.syncCoordinator(ctx, o.run(), "")
	}

	blocked := filepath.Join(o.State, "blocked")
	was, err := os.ReadFile(blocked) //nolint:gosec // root's own state
	if err == nil && strings.TrimSpace(string(was)) == m.Version {
		o.printf("%s failed to install here; not tried again until a newer release (remove %s to retry)\n",
			m.Version, blocked)

		return o.syncCoordinator(ctx, o.run(), "")
	}

	staged := filepath.Join(o.State, "hypomnema-"+m.Version)
	if err := release.Download(ctx, o.HTTP, m, staged); err != nil {
		return err
	}

	got, err := reports(ctx, staged)
	if err != nil {
		return fmt.Errorf("the downloaded control plane does not run: %w", err)
	}

	if got != m.Version {
		return fmt.Errorf("the downloaded control plane says it is %s, not the %s its manifest names", got, m.Version)
	}

	o.printf("updating the control plane from %s to %s\n", current, m.Version)

	// The release installs itself, with its own steps and files, while this one holds the lock. A release that fails
	// to install is not tried again (issue #349, as OpenMausBot's update-runner.sh writes STATE/blocked after a
	// rollback): each try stops the control plane and copies its database.
	err = o.run()(ctx, staged, "update", "install",
		"--from", staged, "--user", o.User, "--home", o.Home, "--unit", o.Unit, "--state", o.State, "--ready", o.Ready)
	if err != nil {
		if werr := os.WriteFile(blocked, []byte(m.Version+"\n"), 0o600); werr != nil {
			return errors.Join(err, fmt.Errorf("remembering that %s failed: %w", m.Version, werr))
		}

		return err
	}

	if err := os.Remove(blocked); err != nil && !errors.Is(err, fs.ErrNotExist) {
		o.printf("removing %s failed: %v\n", blocked, err)
	}

	return nil
}

// Install puts the binary at from in place of the control plane, as described in the package's comment. It is run
// by Update, from that binary.
func Install(ctx context.Context, o Options, from string) error {
	run := o.run()
	// To the millisecond: a try right after a failed one does not take its backup's name.
	name := "predeploy-" + time.Now().UTC().Format("20060102-150405.000")
	backup := filepath.Join(o.Home, "data", name)
	previous := o.binary() + ".previous"

	owner, err := lookup(o.User)
	if err != nil {
		return err
	}

	// The data folder is opened once: the backup, the prune and the rollback go through this handle, never through
	// its name, which the control plane's user may give to another folder meanwhile (backup_unix.go).
	data, err := openData(filepath.Dir(backup))
	if err != nil {
		return err
	}
	defer data.Close() //nolint:errcheck // A folder.

	// The record is there when an earlier update did not finish (record_unix.go).
	good, recorded, err := o.unfinished()
	if err != nil {
		return err
	}

	// From here until the release's coordinator is set up, the control plane starts no pi and no new turn (issue
	// #716), and the turns that run end first, within a bound. Workers are not waited for: a node reconnects and its
	// worker goes on.
	unmark, err := o.writeMarker(ctx)
	if err != nil {
		return err
	}
	defer unmark()

	o.waitTurns(ctx)

	if err := run(ctx, "systemctl", "stop", o.Unit); err != nil {
		return err
	}

	// A track an earlier rollback could not link back is linked now, so that this update's copy holds it too.
	o.retryMusic(data, owner)

	// Until the new copy is written whole and on the disk, nothing is removed.
	if err := backUp(o, data, name, owner); err != nil {
		return errors.Join(err, start(ctx, run, o.Unit))
	}

	// keeper is the copy to keep alone once the database is known good: this update's own, or, after an unfinished
	// update whose copy of this one may be half-migrated, the recorded one.
	keeper, gone := name, false

	// Removed now, not once the update ends: a kill during the migration runs nothing more, and each such try would
	// leave a copy behind. Two stay until the database is known good.
	switch {
	case !recorded:
		o.prune(data, name, o.previousBackup(data, name))
	case o.holdsDatabase(data, good):
		keeper = good

		o.printf("an earlier update did not finish: keeping %s, the backup from before it\n", good)
		o.prune(data, good, name)
	default:
		gone = true

		o.printf("an earlier update did not finish and its backup %s is gone: removing no backup\n", good)
	}

	// A rollback that had no room for a copy moved the keeper's database into place: the other copy stays then.
	keepOne := func() {
		if !gone && o.holdsDatabase(data, keeper) {
			o.prune(data, keeper)
		}
	}

	if err := place(o.binary(), previous, from, owner); err != nil {
		if !recorded {
			keepOne()
		}

		return errors.Join(err, start(ctx, run, o.Unit))
	}

	if !recorded {
		err = o.markUnfinished(name)
	}

	if err == nil {
		err = run(ctx, "runuser", "-u", o.User, "--", "sh", "-c",
			`. "$1/env" && exec "$1/bin/hypomnema" migrate`, "migrate", o.Home)
	}

	if err == nil {
		err = run(ctx, "systemctl", "start", o.Unit)
	}

	if err == nil {
		err = o.waitReady(ctx)
	}

	if err != nil {
		o.printf("the new control plane did not start; putting the old one back: %v\n", err)

		restored, rerr := rollBack(ctx, o, run, previous, data, name, recorded)
		if restored && !recorded {
			keepOne()
		}

		return errors.Join(err, rerr)
	}

	// The release is ready: the database is good.
	if ferr := o.finished(); ferr != nil {
		o.printf("removing the unfinished update's record failed: %v\n", ferr)
	} else {
		keepOne()

		if !gone {
			backup = filepath.Join(o.Home, "data", keeper)
		}
	}

	// The launchers, extensions, pi and the root-owned binary of this release, now that it runs: a chat started
	// before this used the old ones with the old control plane.
	if err := o.syncCoordinator(ctx, run, from); err != nil {
		return fmt.Errorf("the control plane runs the new release, but setting up the coordinator failed: %w", err)
	}

	o.printf("the control plane runs the new release; the database and the music before it are in %s\n", backup)

	return nil
}

func (o Options) run() func(ctx context.Context, name string, args ...string) error {
	if o.Run != nil {
		return o.Run
	}

	return func(ctx context.Context, name string, args ...string) error {
		cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // G204: the update's own commands, from its options
		cmd.Stdout, cmd.Stderr = o.Out, o.Out

		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s %v: %w", name, args, err)
		}

		return nil
	}
}

func (o Options) reports() func(ctx context.Context, path string) (string, error) {
	if o.Reports != nil {
		return o.Reports
	}

	return release.Reported
}

func start(ctx context.Context, run func(context.Context, string, ...string) error, unit string) error {
	return run(ctx, "systemctl", "start", unit)
}

// lock takes the update's lock without waiting: a second update gives up (Hermes's update lock, a kernel flock
// held for the whole update).
func lock(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // a root-owned lock file
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w", path, err)
	}

	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()

		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrBusy
		}

		return nil, fmt.Errorf("locking %s: %w", path, err)
	}

	return func() {
		// A flock is the open file description's: a process another goroutine forks now holds a copy of it until
		// its exec, so closing alone may leave the lock held.
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

type ids struct{ uid, gid int }

func lookup(name string) (ids, error) {
	u, err := user.Lookup(name)
	if err != nil {
		return ids{}, fmt.Errorf("finding user %s: %w", name, err)
	}

	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return ids{}, fmt.Errorf("user %s's id %q: %w", name, u.Uid, err)
	}

	gid, err := strconv.Atoi(u.Gid)
	if err != nil {
		return ids{}, fmt.Errorf("user %s's group %q: %w", name, u.Gid, err)
	}

	return ids{uid, gid}, nil
}

// place keeps the binary as previous and puts from in its place, owned by the control plane's user.
func place(binary, previous, from string, owner ids) error {
	if err := copyFile(binary, previous, 0o755, owner); err != nil {
		return fmt.Errorf("keeping the old binary: %w", err)
	}

	staged := binary + ".new"
	if err := copyFile(from, staged, 0o755, owner); err != nil {
		return err
	}

	if err := os.Rename(staged, binary); err != nil {
		return fmt.Errorf("putting the new binary in place: %w", err)
	}

	return nil
}

func rollBack(
	ctx context.Context, o Options, run func(context.Context, string, ...string) error, previous string,
	data *os.Root, backup string, recorded bool,
) (restored bool, err error) {
	owner, err := lookup(o.User)
	if err != nil {
		return false, err
	}

	// Stopped, or it never started.
	_ = run(ctx, "systemctl", "stop", o.Unit)

	if err := os.Rename(previous, o.binary()); err != nil {
		return false, fmt.Errorf("putting the old binary back: %w", err)
	}

	// Recorded before anything is restored: from here the backup may hold the only file of a deleted track.
	if err := o.markMusic(backup); err != nil {
		o.printf("%v\n", err)
	}

	// Whatever putting the database and the music back returns, the control plane is started again (review round 3
	// of #1049): a failure is reported, never left as a stopped service.
	dbErr := o.restoreDatabase(data, backup, owner)
	if dbErr != nil {
		dbErr = fmt.Errorf("putting the database back: %w", dbErr)
		o.printf("%v\n", dbErr)
	}

	restored = dbErr == nil

	// A database put back is good only if it was when this update copied it: after an unfinished update the record
	// stays. The restored files' names are made durable before the record goes.
	if dbErr == nil && !recorded {
		ferr := o.sync(data, ".")
		if ferr == nil {
			ferr = o.finished()
		}

		if ferr != nil {
			restored = false

			o.printf("removing the unfinished update's record failed: %v\n", ferr)
		}
	}

	// The tracks deleted since the backup come back, as the same files: their rows came back with the database.
	musicErr := o.restoreMusic(data, backup, owner)
	if musicErr != nil {
		musicErr = fmt.Errorf("putting the videos' music back: %w", musicErr)
		o.printf("%v\n", musicErr)
	} else if err := o.musicRestored(backup); err != nil {
		o.printf("%v\n", err)
	}

	if err := start(ctx, run, o.Unit); err != nil {
		return restored, errors.Join(dbErr, musicErr, err)
	}

	return restored, errors.Join(dbErr, musicErr, o.waitReady(ctx))
}

// Coordinator holds the update lock and syncs the coordinator's embedded launchers, extensions, AGENTS.md and
// versioned pi binary (issue #1813). Run as root via `hypomnema update coordinator` or from setup-coordinator.sh.
func Coordinator(ctx context.Context, o Options) error {
	if err := os.MkdirAll(o.State, 0o700); err != nil {
		return fmt.Errorf("making %s: %w", o.State, err)
	}

	unlock, err := lock(filepath.Join(o.State, "lock"))
	if err != nil {
		return err
	}
	defer unlock()

	return o.syncCoordinator(ctx, o.run(), "")
}

// syncCoordinator updates the coordinator's embedded files and versioned pi, replacing the old full
// setup-coordinator.sh re-run (issue #1813). When from is non-empty (called from Install), it also installs the
// root-owned /usr/local/bin/hypomnema binary and runs idempotent tool and skills installs.
func (o Options) syncCoordinator(
	ctx context.Context, run func(context.Context, string, ...string) error, from string,
) error {
	if o.SyncCoordinator != nil {
		return o.SyncCoordinator(ctx, from)
	}

	syncOpts := coordinatorsync.Options{
		ControlPlaneUser: o.User,
		ControlPlaneHome: o.Home,
		HTTP:             o.HTTP,
	}
	if o.CoordinatorOpts != nil {
		syncOpts = *o.CoordinatorOpts
		if syncOpts.ControlPlaneUser == "" {
			syncOpts.ControlPlaneUser = o.User
		}

		if syncOpts.ControlPlaneHome == "" {
			syncOpts.ControlPlaneHome = o.Home
		}
	}

	if from != "" {
		cpBin := syncOpts.ControlPlaneBin
		if cpBin == "" {
			cpBin = coordinatorsync.DefaultControlPlaneBin
		}

		staged := cpBin + ".new"
		if err := copyFile(from, staged, 0o755, ids{os.Getuid(), os.Getgid()}); err != nil {
			return fmt.Errorf("staging %s: %w", cpBin, err)
		}

		if err := os.Rename(staged, cpBin); err != nil {
			_ = os.Remove(staged)

			return fmt.Errorf("installing %s: %w", cpBin, err)
		}
	}

	fileRes, err := coordinatorsync.SyncFiles(ctx, syncOpts)
	if err != nil {
		return fmt.Errorf("syncing coordinator files: %w", err)
	}

	target := agentclis.HostTarget{Version: coordinator.PiPinVersion()}
	if o.Home != "" {
		if sockTarget, serr := o.coordinatorTarget(ctx); serr == nil && sockTarget.Version != "" {
			target = agentclis.HostTarget{
				On:      sockTarget.On,
				Version: sockTarget.Version,
				URL:     sockTarget.URL,
				SHA512:  sockTarget.SHA512,
				Size:    sockTarget.Size,
				Retry:   sockTarget.Retry,
			}
		}
	}

	piRes, piErr := coordinatorsync.SyncPi(ctx, syncOpts, target)

	if o.Home != "" {
		rep := CoordinatorSyncReport{
			PiInstalled:    piRes.Installed,
			PiPassed:       piRes.Passed,
			PiWanted:       piRes.State.Wanted,
			PiError:        piRes.State.Error,
			PiTries:        piRes.State.Tries,
			PiRetryAt:      piRes.State.RetryAt,
			OutOfDateFiles: fileRes.OutOfDate,
		}
		if rerr := o.reportCoordinatorSync(ctx, rep); rerr != nil {
			o.printf("reporting coordinator sync over control socket failed: %v\n", rerr)
		}
	}

	if piErr != nil {
		return fmt.Errorf("syncing pi %s: %w", target.Version, piErr)
	}

	if from != "" {
		coordUser := syncOpts.CoordinatorUser
		if coordUser == "" {
			coordUser = coordinatorsync.DefaultCoordinatorUser
		}

		coordHome := syncOpts.CoordinatorHome
		if coordHome == "" {
			coordHome = coordinatorsync.DefaultCoordinatorHome
		}

		cpBin := syncOpts.ControlPlaneBin
		if cpBin == "" {
			cpBin = coordinatorsync.DefaultControlPlaneBin
		}

		if err := run(ctx, "sudo", "-u", coordUser, "-H", cpBin, "tool", "install", "--dir", coordHome); err != nil {
			return fmt.Errorf("installing coordinator tools: %w", err)
		}

		if err := run(ctx, "sudo", "-u", coordUser, "-H", cpBin, "skills", "install", "--agent", "agents"); err != nil {
			return fmt.Errorf("installing coordinator skills: %w", err)
		}
	}

	return nil
}

// copyFile copies from to to, synced, with mode and owner.
func copyFile(from, to string, mode os.FileMode, owner ids) error {
	in, err := os.Open(from) //nolint:gosec // paths of the update's own layout
	if err != nil {
		return fmt.Errorf("reading %s: %w", from, err)
	}
	defer in.Close() //nolint:errcheck // read only

	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode) //nolint:gosec // as above
	if err != nil {
		return fmt.Errorf("writing %s: %w", to, err)
	}

	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Sync()
	}

	if err != nil {
		_ = out.Close()

		return fmt.Errorf("writing %s: %w", to, err)
	}

	if err := out.Close(); err != nil {
		return fmt.Errorf("writing %s: %w", to, err)
	}

	if err := os.Chmod(to, mode); err != nil {
		return fmt.Errorf("setting the mode of %s: %w", to, err)
	}

	if err := os.Lchown(to, owner.uid, owner.gid); err != nil {
		return fmt.Errorf("giving %s to its owner: %w", to, err)
	}

	return nil
}
