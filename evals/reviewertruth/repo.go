package reviewertruth

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// maxFile is the largest file of the repository the stand-in shell holds, unless the diff changes it: the
// generated API code and the lock files are megabytes a review does not read whole.
const maxFile = 1 << 20

// root is this checkout, whose history holds the cases' commits: a merged pull request's heads stay reachable from
// main, as the repository merges with merge commits.
func root() string {
	_, file, _, _ := runtime.Caller(0)

	return filepath.Join(filepath.Dir(file), "..", "..")
}

func git(ctx context.Context, args ...string) ([]byte, error) {
	//nolint:gosec // git on this checkout, with the commits of the eval's own cases file
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root()}, args...)...)

	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}

	return out, nil
}

// HasCommits reports whether this clone holds every case's head and base; CI's shallow checkout does not.
func HasCommits(ctx context.Context, cases []Case) bool {
	for _, c := range cases {
		for _, sha := range []string{c.Head, c.Base} {
			if _, err := git(ctx, "cat-file", "-e", sha+"^{commit}"); err != nil {
				return false
			}
		}
	}

	return true
}

// DiffStat is the diff from the case's base to its head: its files, sorted, and its changed lines.
func (c Case) DiffStat(ctx context.Context) ([]string, int, error) {
	out, err := git(ctx, "diff", "--numstat", "--no-renames", c.Base, c.Head)
	if err != nil {
		return nil, 0, err
	}

	var (
		files []string
		lines int
	)

	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		f := strings.SplitN(line, "\t", 3)
		if len(f) != 3 {
			continue
		}

		files = append(files, f[2])
		added, _ := strconv.Atoi(f[0]) // "-" for a binary file
		deleted, _ := strconv.Atoi(f[1])
		lines += added + deleted
	}

	slices.Sort(files)

	return files, lines, nil
}

// Materialize is the repository's text files at the case's head and base, relative to its root, and the diff
// between them, read from this clone's git.
func (c Case) Materialize(ctx context.Context) (head, base map[string]string, diff string, err error) {
	for _, sha := range []string{c.Head, c.Base} {
		if _, err := git(ctx, "cat-file", "-e", sha+"^{commit}"); err != nil {
			return nil, nil, "", fmt.Errorf(
				"%s: commit %s is not in this clone; fetch main and the pull requests' refs (README, Run): %w",
				c.Name, sha, err)
		}
	}

	raw, err := git(ctx, "diff", "--no-color", "--no-ext-diff", "--no-renames", c.Base, c.Head)
	if err != nil {
		return nil, nil, "", err
	}

	changed := map[string]bool{}
	for _, f := range c.DiffFiles {
		changed[f] = true
	}

	blobs := map[string]string{}

	if head, err = tree(ctx, c.Head, changed, blobs); err != nil {
		return nil, nil, "", err
	}

	if base, err = tree(ctx, c.Base, changed, blobs); err != nil {
		return nil, nil, "", err
	}

	return head, base, string(raw), nil
}

type entry struct{ path, blob string }

// tree is the text files of commit sha: every blob up to maxFile, or of any size when keep names it, without NUL
// bytes. blobs holds what was read, so the head and the base share the files they share.
func tree(ctx context.Context, sha string, keep map[string]bool, blobs map[string]string) (map[string]string, error) {
	out, err := git(ctx, "ls-tree", "-r", "-l", "-z", sha)
	if err != nil {
		return nil, err
	}

	var (
		entries []entry
		want    []string
	)

	for rec := range strings.SplitSeq(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		meta, path, ok := strings.Cut(rec, "\t")
		f := strings.Fields(meta) // mode, type, object, size
		if !ok || len(f) != 4 || f[1] != "blob" {
			continue
		}

		size, _ := strconv.Atoi(f[3])
		if size > maxFile && !keep[path] {
			continue
		}

		entries = append(entries, entry{path, f[2]})

		if _, seen := blobs[f[2]]; !seen {
			blobs[f[2]] = ""
			want = append(want, f[2])
		}
	}

	if err := readBlobs(ctx, want, blobs); err != nil {
		return nil, err
	}

	files := make(map[string]string, len(entries))

	for _, e := range entries {
		if text := blobs[e.blob]; !strings.Contains(text, "\x00") {
			files[e.path] = text
		}
	}

	return files, nil
}

// readBlobs reads the objects with one `git cat-file --batch`.
func readBlobs(ctx context.Context, shas []string, into map[string]string) error {
	if len(shas) == 0 {
		return nil
	}

	//nolint:gosec // a fixed command on this checkout
	cmd := exec.CommandContext(ctx, "git", "-C", root(), "cat-file", "--batch")
	cmd.Stdin = strings.NewReader(strings.Join(shas, "\n") + "\n")

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}

	if err := cmd.Start(); err != nil {
		return err
	}

	r := bufio.NewReaderSize(stdout, 1<<20)

	for _, sha := range shas {
		header, err := r.ReadString('\n')
		if err != nil {
			return fmt.Errorf("git cat-file %s: %w", sha, err)
		}

		f := strings.Fields(header) // object, type, size
		if len(f) != 3 {
			return fmt.Errorf("git cat-file %s: %q", sha, header)
		}

		size, err := strconv.Atoi(f[2])
		if err != nil {
			return fmt.Errorf("git cat-file %s: %w", sha, err)
		}

		var buf bytes.Buffer
		if _, err := io.CopyN(&buf, r, int64(size)+1); err != nil { // the content and its newline
			return fmt.Errorf("git cat-file %s: %w", sha, err)
		}

		into[sha] = buf.String()[:size]
	}

	return cmd.Wait()
}
