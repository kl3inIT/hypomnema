//go:build unix

package selfupdate

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// The record of an unfinished update (issue #3008). Before the migration, the first step that can change the database,
// an update names its backup in unfinishedFile in the root-owned State; the name is removed only once the release is
// ready or the database was put back. While it is there, the database may be half-migrated, so the backup it names is
// the good one and no later update's copy takes its place. It is OpenMausBot's update journal (deploy/update.sh): a
// record written whole and renamed into place, naming the copy, gone only once the data is safe, the earlier copy
// kept meanwhile.
const unfinishedFile = "unfinished"

// unfinished answers the backup the record names, and whether there is a record.
func (o Options) unfinished() (string, bool, error) {
	data, err := os.ReadFile(filepath.Join(o.State, unfinishedFile))
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}

	if err != nil {
		return "", false, fmt.Errorf("reading the unfinished update's record: %w", err)
	}

	return strings.TrimSpace(string(data)), true, nil
}

// markUnfinished records name as the good backup, durably: it is read after a power cut.
func (o Options) markUnfinished(name string) error {
	path := filepath.Join(o.State, unfinishedFile)
	staged := path + ".new"

	f, err := os.OpenFile(staged, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) //nolint:gosec // root's own state
	if err != nil {
		return fmt.Errorf("recording the update: %w", err)
	}

	_, err = f.WriteString(name + "\n")
	if err == nil {
		err = f.Sync()
	}

	if closeErr := f.Close(); err == nil {
		err = closeErr
	}

	if err == nil {
		err = os.Rename(staged, path)
	}

	if err == nil {
		err = syncPath(o.State)
	}

	if err != nil {
		return fmt.Errorf("recording the update: %w", err)
	}

	return nil
}

// finished removes the record, durably.
func (o Options) finished() error {
	err := os.Remove(filepath.Join(o.State, unfinishedFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	if err != nil {
		return err
	}

	return syncPath(o.State)
}

func syncPath(dir string) error {
	f, err := os.Open(dir) //nolint:gosec // root's own state
	if err != nil {
		return err
	}

	err = f.Sync()
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}

	return err
}

// holdsDatabase says whether name is a backup folder of the data folder root with the database in it.
func (o Options) holdsDatabase(root *os.Root, name string) bool {
	if !strings.HasPrefix(name, "predeploy-") || name != filepath.Base(name) {
		return false
	}

	dir, err := root.Lstat(name)
	if err != nil || !dir.IsDir() {
		return false
	}

	db, err := root.Lstat(name + "/" + filepath.Base(o.database()))

	return err == nil && db.Mode().IsRegular()
}
