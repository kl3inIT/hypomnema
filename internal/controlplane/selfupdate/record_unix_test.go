//go:build unix

package selfupdate_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/selfupdate"
)

// The one copy of the database an update keeps, and the record of an unfinished update (issue #3008).

const (
	goodDatabase = "the old database"
	halfDatabase = "the half-migrated database"
)

// copies are the database of each backup in data, by the backup's name.
func copies(t *testing.T, o selfupdate.Options) map[string]string {
	t.Helper()

	names, part := backups(t, o)
	require.False(t, part, "no half-written backup is left")

	out := map[string]string{}
	for _, n := range names {
		out[n] = read(t, filepath.Join(o.Home, "data", n, "hypomnema.db"))
	}

	return out
}

func databases(t *testing.T, o selfupdate.Options) []string {
	t.Helper()

	var out []string
	for _, db := range copies(t, o) {
		out = append(out, db)
	}

	return out
}

// installing is an update of o that migrates the database to migrated and then finds /readyz answering status.
func installing(t *testing.T, o selfupdate.Options, migrated string, status int) (selfupdate.Options, string) {
	t.Helper()

	o.Ready = ready(t, status)
	o.ReadyWithin = time.Second
	from := filepath.Join(o.State, "hypomnema-next")
	write(t, from, "the new control plane")
	cmds := &commands{}
	o.Run = func(ctx context.Context, name string, args ...string) error {
		if name == "runuser" {
			write(t, filepath.Join(o.Home, "data", "hypomnema.db"), migrated)
		}

		return cmds.run(ctx, name, args...)
	}

	return o, from
}

// Scenario: an update that works leaves one copy, its own, also when an older folder has a newer time than it.
func TestAnUpdateKeepsItsOwnCopyAlone(t *testing.T) {
	t.Parallel()

	o, from := installing(t, installed(t), "the new database", http.StatusNoContent)
	oldBackups(t, o, 3, "")

	later := time.Now().Add(time.Hour)
	require.NoError(t, os.Chtimes(filepath.Join(o.Home, "data", "predeploy-old-1"), later, later))

	require.NoError(t, selfupdate.Install(t.Context(), o, from))

	names, part := backups(t, o)
	assert.False(t, part)
	ownBackup(t, names)
	require.Len(t, names, 1)
	assert.Equal(t, []string{goodDatabase}, databases(t, o))
}

// Scenario: the copy fails before it is published, for want of room or on a read error: the copy there is is whole.
func TestACopyThatFailsLeavesTheOldOneWhole(t *testing.T) {
	t.Parallel()

	for _, failure := range []error{syscall.ENOSPC, syscall.EIO} {
		o, from := installing(t, installed(t), "the new database", http.StatusNoContent)
		old := filepath.Join(o.Home, "data", "predeploy-old-0")
		require.NoError(t, os.MkdirAll(old, 0o700))
		write(t, filepath.Join(old, "hypomnema.db"), "the earlier database")

		o = selfupdate.WithCopyData(o, func(dst io.Writer, src io.Reader) (int64, error) {
			n, _ := io.CopyN(dst, src, 4)

			return n, failure
		})

		require.ErrorIs(t, selfupdate.Install(t.Context(), o, from), failure)
		assert.Equal(t, map[string]string{"predeploy-old-0": "the earlier database"}, copies(t, o))
	}
}

// killedDuringMigrate runs an update of o in a process that dies while it migrates, as a kill or a restart of the
// server leaves it: no deferred step and no rollback run.
func killedDuringMigrate(t *testing.T, o selfupdate.Options) {
	t.Helper()

	from := filepath.Join(o.State, "hypomnema-next")
	write(t, from, "the new control plane")

	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestUpdateKilledHelper$") //nolint:gosec // itself
	cmd.Env = append(os.Environ(), "HY_KILLED_HOME="+o.Home, "HY_KILLED_STATE="+o.State, "HY_KILLED_FROM="+from,
		"HY_KILLED_USER="+o.User)

	var exit *exec.ExitError
	require.ErrorAs(t, cmd.Run(), &exit)
	require.Equal(t, 7, exit.ExitCode(), "died at the migration")

	// The binary the next try replaces is the one the root-owned copy still is: the old one.
	write(t, filepath.Join(o.Home, "bin", "hypomnema"), "the old control plane")
}

// TestUpdateKilledHelper is the process killedDuringMigrate starts; on its own it does nothing.
func TestUpdateKilledHelper(t *testing.T) {
	home := os.Getenv("HY_KILLED_HOME")
	if home == "" {
		return
	}

	o := selfupdate.Options{
		User: os.Getenv("HY_KILLED_USER"), Home: home, Unit: "hypomnema-cp.service", State: os.Getenv("HY_KILLED_STATE"),
	}
	o.Run = func(_ context.Context, name string, _ ...string) error {
		if name == "runuser" {
			// Through a root: the folder's name came in the environment.
			data, err := os.OpenRoot(filepath.Join(home, "data"))
			require.NoError(t, err)
			require.NoError(t, data.WriteFile("hypomnema.db", []byte(halfDatabase), 0o600))
			os.Exit(7)
		}

		return nil
	}

	require.NoError(t, selfupdate.Install(t.Context(), o, os.Getenv("HY_KILLED_FROM")))
}

func exists(path string) bool {
	_, err := os.Stat(path)

	return err == nil
}

// Scenario: the update is killed during the migration and the same release is tried again. The copy from before the
// first try stays, whether the second try works or fails, and there are never more than two.
func TestTheCopyBeforeAKilledUpdateIsKept(t *testing.T) {
	t.Parallel()

	for name, status := range map[string]int{
		"the second try works": http.StatusNoContent,
		"the second try fails": http.StatusServiceUnavailable,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			o := installed(t)
			oldBackups(t, o, 3, "")
			killedDuringMigrate(t, o)

			first := ""

			names, _ := backups(t, o)
			for _, n := range names {
				if db := filepath.Join(o.Home, "data", n, "hypomnema.db"); exists(db) {
					require.Equal(t, goodDatabase, read(t, db))

					first = n
				}
			}

			require.NotEmpty(t, first)

			next, from := installing(t, o, "the new database", status)
			err := selfupdate.Install(t.Context(), next, from)

			if status == http.StatusNoContent {
				require.NoError(t, err)
				assert.Equal(t, map[string]string{first: goodDatabase}, copies(t, o))

				return
			}

			require.Error(t, err)
			assert.Len(t, copies(t, o), 2)
			assert.Equal(t, goodDatabase, copies(t, o)[first])

			// A third try keeps it too, beside its own, and once one works it is the copy left.
			killedDuringMigrate(t, o)

			next, from = installing(t, o, "the new database", http.StatusNoContent)
			require.NoError(t, selfupdate.Install(t.Context(), next, from))
			assert.Equal(t, map[string]string{first: goodDatabase}, copies(t, o))

			// The update worked: the one after it keeps its own again.
			next, from = installing(t, o, "a newer database", http.StatusNoContent)
			require.NoError(t, selfupdate.Install(t.Context(), next, from))
			assert.Equal(t, []string{"the new database"}, databases(t, o))
		})
	}
}

// Scenario: the rollback cannot put the database back, and then a newer release is installed and works: the copy from
// before the failed one is still there.
func TestTheGoodCopyOutlivesARollbackThatFailed(t *testing.T) {
	t.Parallel()

	o, from := installing(t, installed(t), halfDatabase, http.StatusServiceUnavailable)

	var copied atomic.Int64

	broken := selfupdate.WithCopyData(o, func(dst io.Writer, src io.Reader) (int64, error) {
		// The backup's copy of the database, then the rollback's.
		if copied.Add(1) == 1 {
			return io.Copy(dst, src)
		}

		return 0, syscall.EIO
	})

	require.ErrorContains(t, selfupdate.Install(t.Context(), broken, from), "putting the database back")
	require.Equal(t, []string{goodDatabase}, databases(t, o))

	next, from := installing(t, o, "the new database", http.StatusNoContent)
	require.NoError(t, selfupdate.Install(t.Context(), next, from))

	assert.Equal(t, []string{goodDatabase}, databases(t, o))
}

// Scenario: an update rolled back whole leaves nothing unfinished: the next one keeps its own copy.
func TestARollbackThatWorkedLeavesNothingUnfinished(t *testing.T) {
	t.Parallel()

	o, from := installing(t, installed(t), halfDatabase, http.StatusServiceUnavailable)
	require.Error(t, selfupdate.Install(t.Context(), o, from))
	require.Equal(t, []string{goodDatabase}, databases(t, o))

	write(t, filepath.Join(o.Home, "data", "hypomnema.db"), "a week of work later")

	next, from := installing(t, o, "the new database", http.StatusNoContent)
	require.NoError(t, selfupdate.Install(t.Context(), next, from))

	assert.Equal(t, []string{"a week of work later"}, databases(t, o))
}

// Scenario: the copy an unfinished update's record names is gone. Nothing is removed by guess: the update says so and
// keeps what is there.
func TestARecordOfAGoneCopyRemovesNothing(t *testing.T) {
	t.Parallel()

	o := installed(t)
	killedDuringMigrate(t, o)

	names, _ := backups(t, o)
	require.Len(t, names, 1)
	require.NoError(t, os.RemoveAll(filepath.Join(o.Home, "data", names[0])))
	oldBackups(t, o, 2, "")

	next, from := installing(t, o, "the new database", http.StatusNoContent)

	var out bytes.Buffer

	next.Out = &out

	require.NoError(t, selfupdate.Install(t.Context(), next, from))

	kept, _ := backups(t, o)
	assert.Len(t, kept, 3, "%v", kept)
	assert.Contains(t, out.String(), names[0]+" is gone")
}

// Scenario: an earlier update left its copy, and the next one is killed twice during the migration. The copy from
// before the first kill is the good one; the one older than it is removed before the second migrates.
func TestTwoKilledUpdatesLeaveTwoCopies(t *testing.T) {
	t.Parallel()

	o, from := installing(t, installed(t), "a newer database", http.StatusNoContent)
	require.NoError(t, selfupdate.Install(t.Context(), o, from))

	killedDuringMigrate(t, o)
	assert.ElementsMatch(t, []string{goodDatabase, "a newer database"}, databases(t, o))

	killedDuringMigrate(t, o)
	assert.ElementsMatch(t, []string{"a newer database", halfDatabase}, databases(t, o))
}

// Scenario: there is a copy of an earlier update, the new release does not become ready, and the disk has no room for
// a second database: the rollback moves this update's copy into place. The earlier copy stays, and the next update
// that works keeps its own alone.
func TestARollbackThatMovesItsCopyKeepsTheEarlierOne(t *testing.T) {
	t.Parallel()

	o, from := installing(t, installed(t), halfDatabase, http.StatusServiceUnavailable)
	earlier := filepath.Join(o.Home, "data", "predeploy-old-0")
	require.NoError(t, os.MkdirAll(earlier, 0o700))
	write(t, filepath.Join(earlier, "hypomnema.db"), "the earlier database")

	var copied atomic.Int64

	full := selfupdate.WithCopyData(o, func(dst io.Writer, src io.Reader) (int64, error) {
		if copied.Add(1) == 1 {
			return io.Copy(dst, src)
		}

		return 0, syscall.ENOSPC
	})

	require.ErrorContains(t, selfupdate.Install(t.Context(), full, from), "did not become ready")
	require.Equal(t, goodDatabase, read(t, filepath.Join(o.Home, "data", "hypomnema.db")))

	kept, err := filepath.Glob(filepath.Join(o.Home, "data", "predeploy-*", "hypomnema.db"))
	require.NoError(t, err)
	require.Len(t, kept, 1)
	assert.Equal(t, "the earlier database", read(t, kept[0]))

	next, from := installing(t, o, "the new database", http.StatusNoContent)
	require.NoError(t, selfupdate.Install(t.Context(), next, from))
	assert.Equal(t, []string{goodDatabase}, databases(t, o))
}

// Scenario: the rollback puts the database back but cannot link a deleted track into the music folder again. The
// copy that holds its only file is not removed, however many updates follow, and the first that can link it does.
func TestMusicARollbackCouldNotPutBackIsNotLost(t *testing.T) {
	t.Parallel()

	o, from := installing(t, installed(t), halfDatabase, http.StatusServiceUnavailable)
	live := track(t, o, "mus_a.mp3", "a track")

	var broken atomic.Bool

	o = selfupdate.WithLink(o, func(root *os.Root, oldname, newname string) error {
		if broken.Load() {
			return syscall.EIO
		}

		return root.Link(oldname, newname)
	})
	run := o.Run
	o.Run = func(ctx context.Context, name string, args ...string) error {
		if name == "runuser" {
			require.NoError(t, os.Remove(live))
			broken.Store(true)
		}

		return run(ctx, name, args...)
	}

	require.ErrorContains(t, selfupdate.Install(t.Context(), o, from), "putting the videos' music back")

	held := func() int {
		found, err := filepath.Glob(filepath.Join(o.Home, "data", "predeploy-*", "videos-music", "mus_a.mp3"))
		require.NoError(t, err)

		return len(found)
	}

	// The music folder is empty, so these copies' own backup needs no link.
	for range 2 {
		next, from := installing(t, o, "the new database", http.StatusNoContent)
		require.NoError(t, selfupdate.Install(t.Context(), next, from))
		require.Positive(t, held(), "the only file of the track is kept")
	}

	broken.Store(false)

	next, from := installing(t, o, "the new database", http.StatusNoContent)
	require.NoError(t, selfupdate.Install(t.Context(), next, from))

	assert.Equal(t, "a track", read(t, live))
	names, _ := backups(t, o)
	assert.Len(t, names, 1, "%v", names)
}
