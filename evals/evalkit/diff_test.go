package evalkit

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUnifiedCases(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		was, now       string
		inFrom, inTo   bool
		want           string
		wantAdd, wantD int
	}{
		{
			name:   "identical",
			was:    "a\nb\nc\n",
			now:    "a\nb\nc\n",
			inFrom: true,
			inTo:   true,
		},
		{
			name:   "trailing newline only",
			was:    "a\nb\n",
			now:    "a\nb",
			inFrom: true,
			inTo:   true,
		},
		{
			name:    "new file",
			now:     "a\nb\n",
			inFrom:  false,
			inTo:    true,
			want:    "@@ -0,0 +1,2 @@\n+a\n+b\n",
			wantAdd: 2,
		},
		{
			name:   "deleted file",
			was:    "a\nb\n",
			inFrom: true,
			inTo:   false,
			want:   "@@ -1,2 +0,0 @@\n-a\n-b\n",
			wantD:  2,
		},
		{
			name:    "single edit with context",
			was:     "1\n2\n3\n4\n5\n6\n7\n8\n9\n",
			now:     "1\n2\n3\n4\nFIVE\n6\n7\n8\n9\n",
			inFrom:  true,
			inTo:    true,
			want:    "@@ -2,7 +2,7 @@\n 2\n 3\n 4\n-5\n+FIVE\n 6\n 7\n 8\n",
			wantAdd: 1,
			wantD:   1,
		},
		{
			name:    "insert at start",
			was:     "b\nc\nd\ne\n",
			now:     "a\nb\nc\nd\ne\n",
			inFrom:  true,
			inTo:    true,
			want:    "@@ -1,3 +1,4 @@\n+a\n b\n c\n d\n",
			wantAdd: 1,
		},
		{
			name:    "append at end",
			was:     "a\nb\nc\nd\ne\n",
			now:     "a\nb\nc\nd\ne\nf\n",
			inFrom:  true,
			inTo:    true,
			want:    "@@ -3,3 +3,4 @@\n c\n d\n e\n+f\n",
			wantAdd: 1,
		},
		{
			name:    "six common lines merge into one hunk",
			was:     "1\n2\n3\n4\n5\n6\n7\n8\n",
			now:     "ONE\n2\n3\n4\n5\n6\n7\nEIGHT\n",
			inFrom:  true,
			inTo:    true,
			want:    "@@ -1,8 +1,8 @@\n-1\n+ONE\n 2\n 3\n 4\n 5\n 6\n 7\n-8\n+EIGHT\n",
			wantAdd: 2,
			wantD:   2,
		},
		{
			name:   "seven common lines split into two hunks",
			was:    "1\n2\n3\n4\n5\n6\n7\n8\n9\n",
			now:    "ONE\n2\n3\n4\n5\n6\n7\n8\nNINE\n",
			inFrom: true,
			inTo:   true,
			want: "@@ -1,4 +1,4 @@\n-1\n+ONE\n 2\n 3\n 4\n" +
				"@@ -6,4 +6,4 @@\n 6\n 7\n 8\n-9\n+NINE\n",
			wantAdd: 2,
			wantD:   2,
		},
		{
			name:   "repeated lines between changes stay minimal",
			was:    "header\n\tt.Parallel()\n\tx := 1\n}\n\tt.Parallel()\n\ty := 2\n}\nfooter\n",
			now:    "header\n\tt.Parallel()\n\tx := 10\n}\n\tt.Parallel()\n\ty := 20\n}\nfooter\n",
			inFrom: true,
			inTo:   true,
			want: "@@ -1,8 +1,8 @@\n header\n \tt.Parallel()\n-\tx := 1\n+\tx := 10\n }\n" +
				" \tt.Parallel()\n-\ty := 2\n+\ty := 20\n }\n footer\n",
			wantAdd: 2,
			wantD:   2,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, adds, dels := unified(tc.was, tc.now, tc.inFrom, tc.inTo)
			assert.Equal(t, tc.want, got)
			assert.Equal(t, tc.wantAdd, adds)
			assert.Equal(t, tc.wantD, dels)
		})
	}
}

// Regression (#2586): diffing a ~100k-line file (e.g. api.gen.go) must stay linear-ish in memory instead of
// allocating an O(N*M) LCS table that OOMs the eval runner.
func TestUnifiedLargeInput(t *testing.T) {
	const n = 100_000

	var wasB, nowB strings.Builder

	wasB.Grow(n * 12)
	nowB.Grow(n * 12)

	for i := 1; i <= n; i++ {
		line := fmt.Sprintf("line %06d\n", i)
		wasB.WriteString(line)

		switch i {
		case 1000:
			nowB.WriteString("line 001000 edited\n")
		case 50000:
			// deleted
		case 90000:
			nowB.WriteString(line)
			nowB.WriteString("line 090000 inserted\n")
		default:
			nowB.WriteString(line)
		}
	}

	was, now := wasB.String(), nowB.String()

	runtime.GC()

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)

	got, adds, dels := unified(was, now, true, true)

	runtime.ReadMemStats(&after)

	assert.Equal(t, 2, adds)
	assert.Equal(t, 2, dels)
	assert.Equal(t,
		"@@ -997,7 +997,7 @@\n"+
			" line 000997\n line 000998\n line 000999\n"+
			"-line 001000\n+line 001000 edited\n"+
			" line 001001\n line 001002\n line 001003\n"+
			"@@ -49997,7 +49997,6 @@\n"+
			" line 049997\n line 049998\n line 049999\n"+
			"-line 050000\n"+
			" line 050001\n line 050002\n line 050003\n"+
			"@@ -89998,6 +89997,7 @@\n"+
			" line 089998\n line 089999\n line 090000\n"+
			"+line 090000 inserted\n"+
			" line 090001\n line 090002\n line 090003\n",
		got,
	)

	allocBytes := after.TotalAlloc - before.TotalAlloc
	assert.Less(t, allocBytes, uint64(50<<20), "allocated %d bytes, want < 50 MiB", allocBytes)
}

// TestUnifiedMatchesOldLCSOnReviewerTruth walks every reviewertruth case's changed text files and verifies that
// unified produces the exact same hunks and add/del counts as the previous quadratic LCS implementation on every
// file where lines(a)*lines(b) < 4e7, and reports agreement with git --numstat.
// Skipped in shallow checkouts or archives without .git commits.
func TestUnifiedMatchesOldLCSOnReviewerTruth(t *testing.T) {
	t.Parallel()

	_, thisFile, _, _ := runtime.Caller(0)
	repoRoot := filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", ".."))
	casesPath := filepath.Join(repoRoot, "evals", "reviewertruth", "cases.json")

	type truthCase struct {
		Name string `json:"name"`
		Base string `json:"base"`
		Head string `json:"head"`
	}

	cases, err := LoadCases[truthCase](casesPath)
	require.NoError(t, err)
	require.NotEmpty(t, cases)

	ctx := t.Context()

	for _, c := range cases {
		for _, sha := range []string{c.Base, c.Head} {
			//nolint:gosec // git on this checkout with commit SHAs from cases.json
			if err := exec.CommandContext(ctx, "git", "-C", repoRoot, "cat-file", "-e", sha+"^{commit}").Run(); err != nil {
				t.Skipf("checkout lacks reviewertruth commit %s (shallow clone or no .git): %v", sha, err)
			}
		}
	}

	const maxLCSCell = 40_000_000

	isZeroSHA := func(sha string) bool {
		return strings.Trim(sha, "0") == ""
	}

	type fileDiff struct {
		caseName string
		path     string
		baseBlob string
		headBlob string
		gitAdds  int
		gitDels  int
		gitHunks string
	}

	var (
		diffs    []fileDiff
		blobSet  = map[string]struct{}{}
		blobList []string
	)

	for _, c := range cases {
		//nolint:gosec // git on this checkout with commit SHAs from cases.json
		out, err := exec.CommandContext(
			ctx, "git", "-C", repoRoot,
			"diff", "--raw", "--numstat", "--no-abbrev", "--no-renames", c.Base, c.Head,
		).Output()
		require.NoError(t, err, "git diff %s %s", c.Base, c.Head)

		//nolint:gosec // git on this checkout with commit SHAs from cases.json
		patchOut, err := exec.CommandContext(
			ctx, "git", "-C", repoRoot,
			"diff", "--no-color", "--no-ext-diff", "--no-renames", c.Base, c.Head,
		).Output()
		require.NoError(t, err, "git diff patch %s %s", c.Base, c.Head)
		gitHunksByPath := parseGitPatchHunks(string(patchOut))

		rawByPath := map[string][2]string{}
		for line := range strings.SplitSeq(string(out), "\n") {
			if line == "" {
				continue
			}

			if strings.HasPrefix(line, ":") {
				meta, path, ok := strings.Cut(line, "\t")
				if !ok {
					continue
				}

				fields := strings.Fields(meta)
				if len(fields) < 5 {
					continue
				}

				rawByPath[path] = [2]string{fields[2], fields[3]}

				continue
			}

			parts := strings.SplitN(line, "\t", 3)
			if len(parts) != 3 || parts[0] == "-" || parts[1] == "-" {
				continue // binary file
			}

			adds, err := strconv.Atoi(parts[0])
			require.NoError(t, err)
			dels, err := strconv.Atoi(parts[1])
			require.NoError(t, err)

			blobs, ok := rawByPath[parts[2]]
			if !ok {
				continue
			}

			diffs = append(diffs, fileDiff{
				caseName: c.Name,
				path:     parts[2],
				baseBlob: blobs[0],
				headBlob: blobs[1],
				gitAdds:  adds,
				gitDels:  dels,
				gitHunks: gitHunksByPath[parts[2]],
			})

			for _, sha := range blobs {
				if isZeroSHA(sha) {
					continue
				}

				if _, seen := blobSet[sha]; !seen {
					blobSet[sha] = struct{}{}
					blobList = append(blobList, sha)
				}
			}
		}
	}

	blobs, err := readGitBlobs(ctx, repoRoot, blobList)
	require.NoError(t, err)

	var (
		textFiles     int
		oldChecked    int
		oldSame       int
		oldDiff       int
		gitStatSame   int
		gitStatDiff   int
		gitTextSame   int
		gitTextDiff   int
		largeStatDiff int
		firstDiffs    []string
	)

	for _, d := range diffs {
		inFrom := !isZeroSHA(d.baseBlob)
		inTo := !isZeroSHA(d.headBlob)
		was := blobs[d.baseBlob]
		now := blobs[d.headBlob]

		if strings.Contains(was, "\x00") || strings.Contains(now, "\x00") {
			continue
		}

		textFiles++

		newOut, newAdds, newDels := unified(was, now, inFrom, inTo)
		if newAdds == d.gitAdds && newDels == d.gitDels {
			gitStatSame++
		} else {
			gitStatDiff++
		}

		if newOut == d.gitHunks {
			gitTextSame++
		} else {
			gitTextDiff++
		}

		nA := countDiffLines(was, inFrom)
		nB := countDiffLines(now, inTo)
		if int64(nA)*int64(nB) < maxLCSCell {
			oldChecked++

			oldOut, oldAdds, oldDels := oldUnifiedLCS(was, now, inFrom, inTo)
			if newOut == oldOut && newAdds == oldAdds && newDels == oldDels {
				oldSame++
			} else {
				oldDiff++
				if len(firstDiffs) < 10 {
					firstDiffs = append(firstDiffs, fmt.Sprintf(
						"%s %s: new=(+%d -%d) old=(+%d -%d) git=(+%d -%d)",
						d.caseName, d.path, newAdds, newDels, oldAdds, oldDels, d.gitAdds, d.gitDels,
					))
				}
			}
		} else if newAdds != d.gitAdds || newDels != d.gitDels {
			largeStatDiff++
		}
	}

	t.Logf(
		"reviewertruth diffs: text=%d oldChecked=%d oldSame=%d oldDiff=%d "+
			"gitTextSame=%d gitTextDiff=%d gitStatSame=%d gitStatDiff=%d",
		textFiles, oldChecked, oldSame, oldDiff, gitTextSame, gitTextDiff, gitStatSame, gitStatDiff,
	)
	assert.Zero(t, oldDiff, "unified differed from old LCS on %d/%d files; examples:\n%s",
		oldDiff, oldChecked, strings.Join(firstDiffs, "\n"))
	assert.Zero(t, largeStatDiff, "unified differed from git --numstat on %d large files", largeStatDiff)
}

// parseGitPatchHunks splits a multi-file `git diff` into per-path hunk bodies with file headers,
// function-context tails on `@@` lines, and `\ No newline at end of file` markers stripped.
func parseGitPatchHunks(patch string) map[string]string {
	out := map[string]string{}

	var (
		curPath string
		inHunk  bool
		buf     strings.Builder
	)

	flush := func() {
		if curPath != "" {
			out[curPath] = buf.String()
		}

		buf.Reset()
		inHunk = false
	}

	for line := range strings.SplitSeq(patch, "\n") {
		if strings.HasPrefix(line, "diff --git a/") {
			flush()

			rest := strings.TrimPrefix(line, "diff --git a/")
			if idx := strings.Index(rest, " b/"); idx >= 0 {
				curPath = rest[idx+3:]
			} else {
				curPath = ""
			}

			continue
		}

		if curPath == "" {
			continue
		}

		if strings.HasPrefix(line, "@@ ") {
			inHunk = true
			if end := strings.Index(line[3:], " @@"); end >= 0 {
				line = line[:3+end+3]
			}

			buf.WriteString(line)
			buf.WriteByte('\n')

			continue
		}

		if !inHunk || strings.HasPrefix(line, `\ `) {
			continue
		}

		if line == "" {
			continue
		}

		buf.WriteString(line)
		buf.WriteByte('\n')
	}

	flush()

	return out
}

func countDiffLines(s string, in bool) int {
	if !in || s == "" {
		return 0
	}

	return strings.Count(strings.TrimSuffix(s, "\n"), "\n") + 1
}

func readGitBlobs(ctx context.Context, repoRoot string, shas []string) (map[string]string, error) {
	into := make(map[string]string, len(shas))
	if len(shas) == 0 {
		return into, nil
	}

	//nolint:gosec // fixed git command on this checkout
	cmd := exec.CommandContext(ctx, "git", "-C", repoRoot, "cat-file", "--batch")
	cmd.Stdin = strings.NewReader(strings.Join(shas, "\n") + "\n")

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}

	if err := cmd.Start(); err != nil {
		return nil, err
	}

	r := bufio.NewReaderSize(stdout, 1<<20)

	for _, sha := range shas {
		header, err := r.ReadString('\n')
		if err != nil {
			return nil, fmt.Errorf("git cat-file %s: %w", sha, err)
		}

		f := strings.Fields(header)
		if len(f) != 3 {
			return nil, fmt.Errorf("git cat-file %s: %q", sha, header)
		}

		size, err := strconv.Atoi(f[2])
		if err != nil {
			return nil, fmt.Errorf("git cat-file %s: %w", sha, err)
		}

		var buf bytes.Buffer
		if _, err := io.CopyN(&buf, r, int64(size)+1); err != nil {
			return nil, fmt.Errorf("git cat-file %s: %w", sha, err)
		}

		into[sha] = buf.String()[:size]
	}

	if err := cmd.Wait(); err != nil {
		return nil, err
	}

	return into, nil
}

// oldUnifiedLCS is the pre-#2610 quadratic LCS implementation of unified, kept in tests as the oracle.
func oldUnifiedLCS(was, now string, inFrom, inTo bool) (string, int, int) {
	split := func(s string, in bool) []string {
		if !in || s == "" {
			return nil
		}

		return strings.SplitAfter(strings.TrimSuffix(s, "\n"), "\n")
	}

	a, b := split(was, inFrom), split(now, inTo)

	lcs := make([][]int, len(a)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(b)+1)
	}

	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if strings.TrimSuffix(a[i], "\n") == strings.TrimSuffix(b[j], "\n") {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}

	type op struct {
		kind byte
		text string
		i, j int
	}

	var ops []op

	i, j := 0, 0
	for i < len(a) || j < len(b) {
		switch {
		case i < len(a) && j < len(b) && strings.TrimSuffix(a[i], "\n") == strings.TrimSuffix(b[j], "\n"):
			ops = append(ops, op{' ', a[i], i, j})
			i, j = i+1, j+1
		case i < len(a) && (j == len(b) || lcs[i+1][j] >= lcs[i][j+1]):
			ops = append(ops, op{'-', a[i], i, j})
			i++
		default:
			ops = append(ops, op{'+', b[j], i, j})
			j++
		}
	}

	const context = 3

	var (
		out        strings.Builder
		adds, dels int
	)

	for k := 0; k < len(ops); {
		if ops[k].kind == ' ' {
			k++

			continue
		}

		start := max(k-context, 0)
		end := k

		for end < len(ops) {
			if ops[end].kind != ' ' {
				end++

				continue
			}

			run := end
			for run < len(ops) && ops[run].kind == ' ' {
				run++
			}

			if run-end > 2*context || run == len(ops) {
				end = min(end+context, len(ops))

				break
			}

			end = run
		}

		var (
			oldN, newN int
			body       strings.Builder
		)

		for _, o := range ops[start:end] {
			line := strings.TrimSuffix(o.text, "\n")
			body.WriteString(string(o.kind) + line + "\n")

			switch o.kind {
			case ' ':
				oldN++
				newN++
			case '-':
				oldN++
				dels++
			case '+':
				newN++
				adds++
			}
		}

		oldStart, newStart := ops[start].i+1, ops[start].j+1
		if oldN == 0 {
			oldStart--
		}

		if newN == 0 {
			newStart--
		}

		fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n%s", oldStart, oldN, newStart, newN, body.String())

		k = end
	}

	return out.String(), adds, dels
}
