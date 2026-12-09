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
