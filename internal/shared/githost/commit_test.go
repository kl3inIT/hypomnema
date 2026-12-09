package githost

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// commitHost answers GraphQL commit queries and REST check-runs?filter=all pages, recording both.
type commitHost struct {
	graphql   []string
	checkRuns []string
	askedGQL  []map[string]any
	askedREST []string
}

func (h *commitHost) RoundTrip(r *http.Request) (*http.Response, error) {
	var body string

	if strings.HasSuffix(r.URL.Path, "/check-runs") {
		h.askedREST = append(h.askedREST, r.URL.String())
		body = `{"total_count":0,"check_runs":[]}`

		if len(h.checkRuns) > 0 {
			body = h.checkRuns[0]
			h.checkRuns = h.checkRuns[1:]
		}
	} else {
		var sent struct {
			Variables map[string]any `json:"variables"`
		}

		_ = json.NewDecoder(r.Body).Decode(&sent)
		h.askedGQL = append(h.askedGQL, sent.Variables)

		body = h.graphql[0]
		h.graphql = h.graphql[1:]
	}

	return &http.Response{
		StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r,
	}, nil
}

// Scenario (issue #1780, #1788): the CI of a commit of main is read via GraphQL (status contexts and check suites) and
// REST commits/{sha}/check-runs?filter=all (check runs), without isRequired: every check is judged. A workflow run
// still going is pending; a check suite of an App with no run of its own, QUEUED for ever, is not; a canceled check
// is told apart from a failed one; each workflow run comes with its id and page.
func TestReadCommit(t *testing.T) {
	t.Parallel()

	//nolint:misspell // GitHub's value
	host := &commitHost{
		graphql: []string{`{"data":{"repository":{"object":{
			"statusCheckRollup":{"contexts":{"pageInfo":{"hasNextPage":false},"nodes":[
			{"__typename":"StatusContext","context":"migrations-current","state":"SUCCESS",
			 "createdAt":"2026-12-03T06:16:00Z"}]}},
			"checkSuites":{"nodes":[
			{"databaseId":10,"status":"QUEUED","conclusion":null,"workflowRun":null},
			{"databaseId":11,"status":"COMPLETED","conclusion":"FAILURE","workflowRun":{"databaseId":47048733681,
			 "event":"push","url":"https://github.com/kl3inIT/hypomnema/actions/runs/47048733681",
			 "workflow":{"name":"CI"}}},
			{"databaseId":12,"status":"IN_PROGRESS","conclusion":null,"workflowRun":{"databaseId":47048733690,
			 "event":"push","url":"https://github.com/kl3inIT/hypomnema/actions/runs/47048733690",
			 "workflow":{"name":"Docs"}}}]}}}}}`},
		checkRuns: []string{`{"total_count":2,"check_runs":[
			{"id":101,"name":"Unit","status":"completed","conclusion":"failure",
			 "started_at":"2026-12-03T06:16:03Z","completed_at":"2026-12-03T06:20:00Z","check_suite":{"id":11}},
			{"id":102,"name":"Race","status":"completed","conclusion":"cancelled",
			 "started_at":"2026-12-03T06:16:03Z","completed_at":"2026-12-03T06:18:00Z","check_suite":{"id":11}}]}`},
	}
	repo := Repo{Host: GitHubHost, Path: "kl3inIT/hypomnema"}

	got, err := ReadCommit(t.Context(), &http.Client{Transport: host}, repo, "c124f205", "the-token")
	require.NoError(t, err)
	assert.Equal(t, CommitCI{
		Pending: []string{"Docs"}, Failing: []string{"Unit"}, Canceled: []string{"Race"},
		Passed: []string{"migrations-current"},
		Runs: []WorkflowRun{
			{Name: "CI", ID: 47048733681, URL: "https://github.com/kl3inIT/hypomnema/actions/runs/47048733681",
				Conclusion: "FAILURE"},
			{Name: "Docs", ID: 47048733690, URL: "https://github.com/kl3inIT/hypomnema/actions/runs/47048733690"},
		},
	}, got)
	require.Len(t, host.askedREST, 1)
	assert.Equal(t,
		"https://api.github.com/repos/kl3inIT/hypomnema/commits/c124f205/check-runs?filter=all&page=1&per_page=100",
		host.askedREST[0])

	errHost := &answering{body: `{"data":{"repository":{"object":null}},"errors":[{"message":"not found"}]}`}
	_, err = ReadCommit(t.Context(), &http.Client{Transport: errHost}, repo, "c124f205", "the-token")
	require.ErrorContains(t, err, "no commit")
}

// Scenario (issue #1780): whether a later commit of main contains a merge commit is GitHub's comparison of the two:
// ahead or identical contains it, behind or diverged does not; a commit is not compared with itself.
func TestCommitContains(t *testing.T) {
	t.Parallel()

	repo := Repo{Host: "github.company.example", Path: "team/api"}

	for status, want := range map[string]bool{"ahead": true, "identical": true, "behind": false, "diverged": false} {
		host := &answering{body: `{"status":"` + status + `","ahead_by":1}`}

		got, err := CommitContains(t.Context(), &http.Client{Transport: host}, repo, "c124f205", "d7e1c0de", "the-token")
		require.NoError(t, err)
		assert.Equal(t, want, got, status)
		assert.Equal(t, "https://github.company.example/api/v3/repos/team/api/compare/c124f205...d7e1c0de?per_page=1",
			host.asked.URL.String())
	}

	host := &answering{status: http.StatusInternalServerError}
	got, err := CommitContains(t.Context(), &http.Client{Transport: host}, repo, "C124F205", "c124f205", "the-token")
	require.NoError(t, err)
	assert.True(t, got)
	assert.Nil(t, host.asked, "the same commit is not asked")

	_, err = CommitContains(t.Context(), &http.Client{Transport: host}, repo, "c124f205", "../../x", "the-token")
	require.Error(t, err)
}

// Scenario (review round 1 of PR #1783): the push's run of the check Required failed, and a later run of a check of the
// same name, from workflow_dispatch, was canceled. The cancel does not hide the failure.
func TestReviewCanceledCheckDoesNotMaskFailureWithSameName(t *testing.T) {
	t.Parallel()

	//nolint:misspell // GitHub's value
	host := &commitHost{
		graphql: []string{`{"data":{"repository":{"object":{
			"statusCheckRollup":{"contexts":{"pageInfo":{"hasNextPage":false},"nodes":[]}},
			"checkSuites":{"nodes":[
			{"databaseId":21,"status":"COMPLETED","conclusion":"FAILURE","workflowRun":{"databaseId":1,
			 "event":"push","url":"u1","workflow":{"name":"CI"}}},
			{"databaseId":22,"status":"COMPLETED","conclusion":"CANCELLED","workflowRun":{"databaseId":2,
			 "event":"workflow_dispatch","url":"u2","workflow":{"name":"CI"}}}]}}}}}`},
		checkRuns: []string{`{"total_count":2,"check_runs":[
			{"id":201,"name":"Required","status":"completed","conclusion":"failure",
			 "started_at":"2026-12-03T06:16:03Z","completed_at":"2026-12-03T06:20:00Z","check_suite":{"id":21}},
			{"id":202,"name":"Required","status":"completed","conclusion":"cancelled",
			 "started_at":"2026-12-03T06:30:00Z","completed_at":"2026-12-03T06:31:00Z","check_suite":{"id":22}}]}`},
	}

	got, err := ReadCommit(t.Context(), &http.Client{Transport: host}, Repo{Host: GitHubHost, Path: "kl3inIT/hypomnema"},
		"c124f205", "the-token")
	require.NoError(t, err)
	assert.Equal(t, []string{"Required"}, got.Failing)
}

// Scenario (issue #1788): when a re-run on the same head is canceled, GraphQL statusCheckRollup hides the earlier
// attempt, but REST commits/{sha}/check-runs?filter=all returns both attempts so ReadCommit recovers the earlier
// failing or passing result.
func TestReadCommitRecoversEarlierAttemptWhenNewerAttemptIsCanceled(t *testing.T) {
	t.Parallel()

	//nolint:misspell // GitHub's value
	host := &commitHost{
		graphql: []string{`{"data":{"repository":{"object":{
			"statusCheckRollup":{"contexts":{"pageInfo":{"hasNextPage":false},"nodes":[
			{"__typename":"CheckRun"}]}},
			"checkSuites":{"nodes":[
			{"databaseId":31,"status":"COMPLETED","conclusion":"CANCELLED","workflowRun":{"databaseId":45808209536,
			 "event":"push","url":"https://github.com/kl3inIT/hypomnema/actions/runs/45808209536",
			 "workflow":{"name":"CI"}}}]}}}}}`},
		checkRuns: []string{`{"total_count":4,"check_runs":[
			{"id":301,"name":"Required","status":"completed","conclusion":"failure",
			 "started_at":"2026-12-03T06:16:03Z","completed_at":"2026-12-03T06:20:00Z","check_suite":{"id":31}},
			{"id":302,"name":"Required","status":"completed","conclusion":"cancelled",
			 "started_at":"2026-12-03T06:30:00Z","completed_at":"2026-12-03T06:31:00Z","check_suite":{"id":31}},
			{"id":303,"name":"Lint","status":"completed","conclusion":"success",
			 "started_at":"2026-12-03T06:16:03Z","completed_at":"2026-12-03T06:17:00Z","check_suite":{"id":31}},
			{"id":304,"name":"Lint","status":"completed","conclusion":"cancelled",
			 "started_at":"2026-12-03T06:30:00Z","completed_at":"2026-12-03T06:31:00Z","check_suite":{"id":31}}]}`},
	}

	repo := Repo{Host: "github.company.example", Path: "team/api"}
	got, err := ReadCommit(t.Context(), &http.Client{Transport: host}, repo, "c124f205", "the-token")
	require.NoError(t, err)
	assert.Equal(t, []string{"Required"}, got.Failing, "earlier failure recovered when rerun was canceled")
	assert.Equal(t, []string{"Lint"}, got.Passed, "earlier pass recovered when rerun was canceled")
	assert.Empty(t, got.Canceled)
	require.Len(t, host.askedREST, 1)
	assert.Equal(t,
		"https://github.company.example/api/v3/repos/team/api/commits/c124f205/check-runs?filter=all&page=1&per_page=100",
		host.askedREST[0])
}

// Scenario (review round 1 of PR #1783): a commit has more than 100 check suites, and its checks fit one page. The
// read follows the suites' cursor alone and takes the checks once; the workflow run on the second page, still going,
// is pending. A workflow run that failed with no failing check is failing by its workflow's name, and a check whose
// newest run was canceled after a green run is passed.
func TestReadCommitPagesTheSuitesAndJudgesEachRun(t *testing.T) {
	t.Parallel()

	first := `{"data":{"repository":{"object":{
		"statusCheckRollup":{"contexts":{"pageInfo":{"hasNextPage":false,"endCursor":"c1"},"nodes":[]}},
		"checkSuites":{"pageInfo":{"hasNextPage":true,"endCursor":"s1"},"nodes":[
		{"databaseId":41,"status":"COMPLETED","conclusion":"SUCCESS","workflowRun":{"databaseId":1,"event":"push",
		 "url":"u1","workflow":{"name":"CI"}}},
		{"databaseId":42,"status":"COMPLETED","conclusion":"STARTUP_FAILURE","workflowRun":{"databaseId":2,"event":"push",
		 "url":"u2","workflow":{"name":"Deploy"}}}]}}}}}`
	second := `{"data":{"repository":{"object":{
		"statusCheckRollup":{"contexts":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[]}},
		"checkSuites":{"pageInfo":{"hasNextPage":false,"endCursor":"s2"},"nodes":[
		{"databaseId":43,"status":"IN_PROGRESS","conclusion":null,"workflowRun":{"databaseId":3,"event":"push",
		 "url":"u3","workflow":{"name":"Docs"}}}]}}}}}`
	//nolint:misspell // GitHub's value
	host := &commitHost{
		graphql: []string{first, second},
		checkRuns: []string{`{"total_count":2,"check_runs":[
			{"id":401,"name":"Unit","status":"completed","conclusion":"success",
			 "started_at":"2026-12-03T06:16:03Z","check_suite":{"id":41}},
			{"id":402,"name":"Unit","status":"completed","conclusion":"cancelled",
			 "started_at":"2026-12-03T06:40:00Z","check_suite":{"id":41}}]}`},
	}

	got, err := ReadCommit(t.Context(), &http.Client{Transport: host}, Repo{Host: GitHubHost, Path: "kl3inIT/hypomnema"},
		"c124f205", "the-token")
	require.NoError(t, err)
	assert.Equal(t, []string{"Docs"}, got.Pending)
	assert.Equal(t, []string{"Deploy"}, got.Failing, "a run that failed to start, with no check")
	assert.Equal(t, []string{"Unit"}, got.Passed, "a canceled rerun does not hide the green run")
	assert.Empty(t, got.Canceled)
	assert.Len(t, got.Runs, 3)

	require.Len(t, host.askedGQL, 2)
	assert.Equal(t, "s1", host.askedGQL[1]["suitesAfter"])
	assert.Nil(t, host.askedGQL[0]["suitesAfter"])
}

// Scenario (review round 2 of PR #1783): the commit a branch is at is GitHub's answer for the branch; an answer
// without a commit is an error.
func TestBranchHead(t *testing.T) {
	t.Parallel()

	repo := Repo{Host: "github.company.example", Path: "team/api"}
	host := &answering{body: `{"name":"main","commit":{"sha":"d7e1c0de5aee11223344"}}`}

	got, err := BranchHead(t.Context(), &http.Client{Transport: host}, repo, "main", "the-token")
	require.NoError(t, err)
	assert.Equal(t, "d7e1c0de5aee11223344", got)
	assert.Equal(t, "https://github.company.example/api/v3/repos/team/api/branches/main", host.asked.URL.String())

	host = &answering{body: `{"name":"main"}`}
	_, err = BranchHead(t.Context(), &http.Client{Transport: host}, repo, "main", "the-token")
	require.Error(t, err)
}
