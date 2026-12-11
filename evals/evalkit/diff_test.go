package evalkit

import (
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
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
