//go:build unix

package selfupdate

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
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

// markUnfinished records name as the good backup.
func (o Options) markUnfinished(name string) error {
	if err := o.writeRecord(unfinishedFile, name+"\n"); err != nil {
		return fmt.Errorf("recording the update: %w", err)
	}

	return nil
}

// musicFile names, one a line, the backups whose music a rollback has still to put back. It is apart from the
// unfinished update's record: the database may be whole while the music is not.
const musicFile = "music-unrestored"

// musicDue answers the backups musicFile names.
func (o Options) musicDue() ([]string, error) {
	data, err := os.ReadFile(filepath.Join(o.State, musicFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("reading the record of the music to put back: %w", err)
	}

	return strings.Fields(string(data)), nil
}

func (o Options) markMusic(backup string) error {
	due, err := o.musicDue()
	if err != nil || slices.Contains(due, backup) {
		return err
	}

	if err := o.writeRecord(musicFile, strings.Join(append(due, backup), "\n")+"\n"); err != nil {
		return fmt.Errorf("recording the music to put back: %w", err)
	}

	return nil
}

func (o Options) musicRestored(backup string) error {
	due, err := o.musicDue()
	if err != nil {
		return err
	}

	due = slices.DeleteFunc(due, func(n string) bool { return n == backup })
	if len(due) == 0 {
		err = o.removeRecord(musicFile)
	} else {
		err = o.writeRecord(musicFile, strings.Join(due, "\n")+"\n")
	}

	if err != nil {
		return fmt.Errorf("recording the music put back: %w", err)
	}

	return nil
}

// writeRecord puts content in the file name of State, durably: it is read after a power cut.
func (o Options) writeRecord(name, content string) error {
	path := filepath.Join(o.State, name)
	staged := path + ".new"

	f, err := os.OpenFile(staged, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) //nolint:gosec // root's own state
	if err != nil {
		return err
	}

	_, err = f.WriteString(content)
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

	return err
}

// finished removes the record, durably.
func (o Options) finished() error {
	return o.removeRecord(unfinishedFile)
}

func (o Options) removeRecord(name string) error {
	err := os.Remove(filepath.Join(o.State, name))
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
