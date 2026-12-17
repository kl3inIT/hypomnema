package orchestration

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario (issue #2503, row 2): three rounds of a pull request's review. The first finds three findings, each given
// an id. The second says one is fixed, gives another a status the parser cannot read and the third none, names an id
// that is not open, and finds a new one: only the fixed one closes; the malformed and missing ones stay open, and
// the status lines are not findings of their own. The third withdraws one with its reason.
func TestAReviewRoundClosesOnlyTheFindingsItSaysAreFixedOrWithdrawn(t *testing.T) {
	t.Parallel()

	const (
		head1 = "1111111111111111111111111111111111111111"
		head2 = "2222222222222222222222222222222222222222"
		head3 = "3333333333333333333333333333333333333333"
	)

	var l findingLedger

	l.apply("tsk_one", head1, "Verdict: incorrect\n\n## Findings\n"+
		"- P1 `a/retry.go:42`: the retry never stops.\n"+
		"- P2 `a/log.go:7`: the log repeats.\n"+
		"- P3 `a/name.go:3`: the name could be shorter.\n")

	require.Len(t, l.findings, 3)
	retry, logLine, name := l.findings[0], l.findings[1], l.findings[2]
	assert.Equal(t, "P1", retry.Priority)
	assert.Equal(t, "P3", name.Priority)
	assert.Regexp(t, "^[0-9a-f]{8}$", retry.ID)
	assert.NotEqual(t, retry.ID, logLine.ID)

	l.apply("tsk_two", head2, "Verdict: incorrect\n\n## Earlier findings\n"+
		"- **`"+retry.ID+"`**: **fixed** in `abc1234`\n"+
		"- `"+logLine.ID+"`: maybe, P2 `a/log.go:7` looks better\n"+
		"- `deadbeef`: fixed\n\n"+
		"## Findings\n- P1 `a/cache.go:9`: the cache never expires.\n")

	require.Len(t, l.findings, 4, "a status line is no finding of its own")
	assert.Equal(t, FindingFixed, retry.closed.State)
	assert.Equal(t, "abc1234", retry.closed.Head, "the commit the reviewer named")
	assert.Equal(t, "tsk_two", retry.closed.TaskID)
	assert.True(t, logLine.open(), "a status the parser cannot read leaves the finding open")
	assert.True(t, name.open(), "a finding given no status stays open")
	assert.Equal(t, "a/cache.go", l.findings[3].Path)

	var summary strings.Builder

	writeFindingStates(&summary, l, "tsk_two")
	assert.Equal(t, "**Findings:** 1 fixed, 0 withdrawn, 2 still open, 1 new.\n"+
		"- Fixed: `"+retry.ID+"` P1 `a/retry.go:42` in `abc1234`\n"+
		"- Still open: `"+logLine.ID+"` P2 `a/log.go:7`: P2 `a/log.go:7`: the log repeats.\n"+
		"- Still open: `"+name.ID+"` P3 `a/name.go:3`: P3 `a/name.go:3`: the name could be shorter.\n"+
		"- New: `"+l.findings[3].ID+"` P1 `a/cache.go:9`\n\n", summary.String())

	var spec strings.Builder

	writeOpenFindings(&spec, l)
	assert.NotContains(t, spec.String(), retry.ID, "a fixed finding is not asked about again")
	assert.Contains(t, spec.String(), "- `"+logLine.ID+"` P2 `a/log.go:7`, found at `"+head1[:12]+
		"`: P2 `a/log.go:7`: the log repeats.\n")

	l.apply("tsk_three", head3, "Verdict: correct\n\n## Earlier findings\n"+
		"1. "+name.ID+" — withdrawn: the name matches the package's others.\n"+
		"2. `"+logLine.ID+"`: fixed\n\nFindings: none\n")

	assert.Equal(t, FindingWithdrawn, name.closed.State)
	assert.Equal(t, "the name matches the package's others.", name.closed.Reason)
	assert.True(t, logLine.open(), "a fix that names no commit closes nothing")
	assert.Len(t, closedFindings(l), 2)
	assert.Len(t, l.open(), 2)
}

// Scenario (review round 1 of PR #2507, follow-up P2): a status that names no commit after "fixed", or no reason
// after "withdrawn", is not the explicit status the reviewer's rules ask for: the finding stays open.
func TestAFixWithoutACommitOrAWithdrawalWithoutAReasonClosesNothing(t *testing.T) {
	t.Parallel()

	var l findingLedger

	l.apply("tsk_one", "1111111111111111111111111111111111111111", "Verdict: incorrect\n\n## Findings\n"+
		"- P1 `a/retry.go:42`: the retry never stops.\n- P2 `a/log.go:7`: the log repeats.\n")
	require.Len(t, l.findings, 2)
	retry, logLine := l.findings[0], l.findings[1]

	l.apply("tsk_two", "2222222222222222222222222222222222222222", "Verdict: incorrect\n\n## Earlier findings\n"+
		"- `"+retry.ID+"`: fixed tomorrow\n- `"+logLine.ID+"`: withdrawn\n")

	assert.True(t, retry.open(), "\"tomorrow\" is no commit")
	assert.True(t, logLine.open(), "a withdrawal needs its reason")
}

// Scenario (issue #2796 part 2, a1): real earlier-finding status lines from production review summaries (ids kept,
// paths replaced). Each shape reviewers actually write is parsed into its status and recognized by statusItem so it
// never becomes a finding of its own; fixed without a commit SHA and withdrawn without a reason still leave the
// finding open.
func TestFindingStatusesReadsRealReviewerShapes(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		ids  []string
		line string
		want []findingStatus
	}{
		{
			name: "parenthetical and bold fixed with parenthesized sha",
			ids:  []string{"18f5b3b2"},
			line: "- `18f5b3b2` (P1, `pkg/place.go:118`): **fixed** (`abc1234`)",
			want: []findingStatus{{id: "18f5b3b2", state: FindingFixed, sha: "abc1234"}},
		},
		{
			name: "parenthetical and bold fixed without sha stays open and ignores earlier sha",
			ids:  []string{"e4f32825"},
			line: "- `e4f32825` (P1 `pkg/seed.go:125`, found at `9999999`): **fixed**",
			want: nil,
		},
		{
			name: "fixed with file path in parens and no sha stays open",
			ids:  []string{"30c12a06"},
			line: "- `30c12a06`: fixed (`ci.yml:137` includes `handoff.go`).",
			want: nil,
		},
		{
			name: "priority before still open",
			ids:  []string{"c0d0e799"},
			line: "- `c0d0e799` P3: still open",
			want: []findingStatus{{id: "c0d0e799", state: FindingOpen}},
		},
		{
			name: "still open with trailing note",
			ids:  []string{"bff0124c"},
			line: "- `bff0124c`: still open (follow-up P2, unchanged since `352a15edb`).",
			want: []findingStatus{{id: "bff0124c", state: FindingOpen}},
		},
		{
			name: "priority and parenthetical before bold still open",
			ids:  []string{"2e464547"},
			line: "- `2e464547` P2 (text before thought reordered): **still open**, follow-up.",
			want: []findingStatus{{id: "2e464547", state: FindingOpen}},
		},
		{
			name: "several ids separated by slash",
			ids:  []string{"352f74b0", "2ceb651b"},
			line: "- 352f74b0 / 2ceb651b (P2, duplicate): still open",
			want: []findingStatus{
				{id: "352f74b0", state: FindingOpen},
				{id: "2ceb651b", state: FindingOpen},
			},
		},
		{
			name: "several ids separated by comma with bold fixed and sha",
			ids:  []string{"352f74b0", "2ceb651b"},
			line: "- `352f74b0`, `2ceb651b`: **fixed** in `def5678`",
			want: []findingStatus{
				{id: "352f74b0", state: FindingFixed, sha: "def5678"},
				{id: "2ceb651b", state: FindingFixed, sha: "def5678"},
			},
		},
		{
			name: "priority and title with em-dash before FIXED and sha",
			ids:  []string{"66f86181"},
			line: "- 66f86181 P1 truncate cell.tsx:170 — FIXED `7672420b3`.",
			want: []findingStatus{{id: "66f86181", state: FindingFixed, sha: "7672420b3"}},
		},
		{
			name: "bold wrapping id and title before fixed without sha stays open",
			ids:  []string{"7bb39aa4"},
			line: "- **`7bb39aa4`, follow-up task changes route — fixed.** Service keeps the original kind.",
			want: nil,
		},
		{
			name: "parenthetical before bold withdrawn with reason",
			ids:  []string{"cf99b0e3"},
			line: "- `cf99b0e3` (P2, `pkg/client.go:40`): **withdrawn** — covered by the caller.",
			want: []findingStatus{{id: "cf99b0e3", state: FindingWithdrawn, reason: "covered by the caller."}},
		},
		{
			name: "bold withdrawn without reason stays open",
			ids:  []string{"cf99b0e3"},
			line: "- `cf99b0e3` (P2): **withdrawn**.",
			want: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			open := make(map[string]*trackedFinding, len(tc.ids))
			for _, id := range tc.ids {
				open[id] = &trackedFinding{ReviewFinding: ReviewFinding{ID: id}}
			}

			assert.True(t, statusItem(tc.line), "status line must not become a finding of its own")
			assert.Equal(t, tc.want, findingStatuses("## Earlier findings\n"+tc.line+"\n", open))
		})
	}
}
