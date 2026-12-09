package githost_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// gitlabProject answers a GitLab project's settings, its merge request and the merge request's merge calls, and keeps
// what was sent.
type gitlabProject struct {
	mu        sync.Mutex
	mustPass  bool
	pipeline  bool
	autoMerge bool
	refuse    int
	sent      []string
}

func (g *gitlabProject) RoundTrip(r *http.Request) (*http.Response, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}

	path := r.URL.EscapedPath()
	g.sent = append(g.sent, r.Method+" "+path+" "+string(body))

	status, answer := http.StatusOK, `{}`

	switch {
	case r.Method == http.MethodGet && path == "/api/v4/projects/mobility%2Fapp":
		answer = `{"only_allow_merge_if_pipeline_succeeds":` + map[bool]string{true: "true", false: "false"}[g.mustPass] + `}`
	case r.Method == http.MethodGet && path == "/api/v4/projects/mobility%2Fapp/merge_requests/7":
		pipeline := `null`
		if g.pipeline {
			pipeline = `{"status":"running"}`
		}

		answer = `{"state":"opened","sha":"` + strings.Repeat("a", 40) + `","head_pipeline":` + pipeline + `}`
	case r.Method == http.MethodPut && path == "/api/v4/projects/mobility%2Fapp/merge_requests/7/merge":
		if g.refuse != 0 {
			status, answer = g.refuse, `{"message":"SHA does not match HEAD of source branch"}`

			break
		}

		g.autoMerge = true
		answer = `{"state":"opened","merge_when_pipeline_succeeds":true}`
	case r.Method == http.MethodPost &&
		path == "/api/v4/projects/mobility%2Fapp/merge_requests/7/cancel_merge_when_pipeline_succeeds":
		g.autoMerge = false
	default:
		status, answer = http.StatusNotFound, `{"message":"404 Not Found"}`
	}

	return &http.Response{
		StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(answer)), Request: r,
	}, nil
}

// Scenario (issue #2510, row 2): a merge request no worker made is reviewed correct on a GitLab project whose
// pipelines must succeed. The control plane asks GitLab to merge it when its pipeline succeeds, pinned to the
// reviewed head, and never merges it at once: without "Pipelines must succeed", or without a pipeline, GitLab would,
// so it asks nothing and says why. A new push cancels it.
func TestAutoMergeOnGitLabMergesWhenThePipelineSucceeds(t *testing.T) {
	t.Parallel()

	head := strings.Repeat("a", 40)
	mr := githost.Request{Repo: githost.Repo{Host: "gitlab.company.example", Path: "mobility/app"}, Number: 7}

	project := &gitlabProject{}
	client := &http.Client{Transport: project}

	got, err := githost.EnableAutoMerge(t.Context(), client, githost.GitLab, mr, head, "main", "glpat-x")
	require.NoError(t, err)
	assert.Equal(t, githost.AutoMergeResult{Reason: `"Pipelines must succeed" is off in the project's settings`}, got)

	project.mustPass = true
	got, err = githost.EnableAutoMerge(t.Context(), client, githost.GitLab, mr, head, "main", "glpat-x")
	require.NoError(t, err)
	assert.Equal(t, githost.AutoMergeResult{Reason: "the merge request has no pipeline"}, got)
	assert.False(t, project.autoMerge)

	for _, sent := range project.sent {
		assert.NotContains(t, sent, "/merge ", "nothing is merged while it would merge at once")
	}

	project.pipeline = true
	got, err = githost.EnableAutoMerge(t.Context(), client, githost.GitLab, mr, head, "main", "glpat-x")
	require.NoError(t, err)
	assert.Equal(t, githost.AutoMergeResult{On: true}, got)
	assert.True(t, project.autoMerge)

	merge := project.sent[len(project.sent)-1]
	require.True(t, strings.HasPrefix(merge, "PUT /api/v4/projects/mobility%2Fapp/merge_requests/7/merge "), merge)

	var asked map[string]any
	require.NoError(t, json.Unmarshal([]byte(strings.SplitN(merge, " ", 3)[2]), &asked))
	assert.Equal(t, map[string]any{"sha": head, "merge_when_pipeline_succeeds": true, "auto_merge": true}, asked)

	require.NoError(t, githost.DisableAutoMerge(t.Context(), client, githost.GitLab, mr, "glpat-x"))
	assert.False(t, project.autoMerge)

	project.refuse = http.StatusConflict
	got, err = githost.EnableAutoMerge(t.Context(), client, githost.GitLab, mr, head, "main", "glpat-x")
	require.NoError(t, err)
	assert.False(t, got.On)
	assert.Contains(t, got.Reason, "GitLab refused it: HTTP 409")
}

// githubRepo answers a GitHub repository's settings, the rules of the base release/1.0 (only at its escaped path,
// release%2F1.0, as GitHub does) and the GraphQL calls of the auto-merge mutation, and keeps the paths asked.
type githubRepo struct {
	mu    sync.Mutex
	asked []string
}

func (g *githubRepo) RoundTrip(r *http.Request) (*http.Response, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	path := r.URL.EscapedPath()
	g.asked = append(g.asked, r.Method+" "+path)

	status, answer := http.StatusOK, `{}`

	switch {
	case r.Method == http.MethodGet && path == "/repos/owner/repo":
		answer = `{"allow_auto_merge":true,"allow_merge_commit":true}`
	case r.Method == http.MethodGet && path == "/repos/owner/repo/rules/branches/release%2F1.0":
		answer = `[{"type":"required_status_checks"}]`
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/owner/repo/rules/branches/"):
		answer = `[]`
	case r.Method == http.MethodPost && path == "/graphql":
		answer = `{"data":{"repository":{"pullRequest":{"id":"PR_1"}}}}`
	default:
		status, answer = http.StatusNotFound, `{"message":"Branch not found"}`
	}

	return &http.Response{
		StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(answer)), Request: r,
	}, nil
}

// Scenario (issue #2510, row 3): an outside pull request targets a base whose name has a slash, such as release/1.0
// or a stacked hyp/... branch, and that base requires checks. GitHub finds the branch only at release%2F1.0, so the
// base is escaped once; escaped twice (release%252F1.0) GitHub answers no rule and no branch, and auto-merge would be
// refused with "no required check".
func TestAutoMergeOnGitHubReadsTheRulesOfABaseWithASlash(t *testing.T) {
	t.Parallel()

	repo := &githubRepo{}
	pr := githost.Request{Repo: githost.Repo{Host: githost.GitHubHost, Path: "owner/repo"}, Number: 3}

	got, err := githost.EnableAutoMerge(t.Context(), &http.Client{Transport: repo}, githost.GitHub, pr,
		strings.Repeat("b", 40), "release/1.0", "ghs-x")
	require.NoError(t, err)
	assert.Equal(t, githost.AutoMergeResult{On: true}, got, "asked: %v", repo.asked)
	assert.Contains(t, repo.asked, "GET /repos/owner/repo/rules/branches/release%2F1.0")
}
