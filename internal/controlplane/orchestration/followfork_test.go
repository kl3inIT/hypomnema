package orchestration

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// fakeGitHubFork answers the two GitHub calls githost.FindRequest makes for a fork pull request: the GraphQL
// pullRequest query (returning the fork's own headRefName) and the REST open-PR lookup for the Task's branch in the
// base repository (always empty, since the Task pushed to the fork's branch instead of hyp/<task>).
type fakeGitHubFork struct {
	head    string
	branch  string
	pending bool
}

func (g *fakeGitHubFork) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == "/graphql" {
		status, conclusion := "COMPLETED", "SUCCESS"
		if g.pending {
			status, conclusion = "IN_PROGRESS", ""
		}

		body, err := json.Marshal(map[string]any{
			"data": map[string]any{
				"repository": map[string]any{
					"pullRequest": map[string]any{
						"state":       "OPEN",
						"isDraft":     false,
						"mergeable":   "MERGEABLE",
						"headRefOid":  g.head,
						"headRefName": g.branch,
						"baseRefName": "main",
						"commits": map[string]any{
							"nodes": []any{
								map[string]any{
									"commit": map[string]any{
										"statusCheckRollup": map[string]any{
											"contexts": map[string]any{
												"pageInfo": map[string]any{"hasNextPage": false, "endCursor": ""},
												"nodes": []any{
													map[string]any{
														"__typename":  "CheckRun",
														"name":        "Required",
														"status":      status,
														"conclusion":  conclusion,
														"completedAt": "2026-12-07T15:22:49Z",
														"isRequired":  true,
													},
												},
											},
										},
										"checkSuites": map[string]any{"nodes": []any{}},
									},
								},
							},
						},
					},
				},
			},
		})
		if err != nil {
			return nil, err
		}

		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(string(body))),
		}, nil
	}

	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader("[]")),
	}, nil
}

// Scenario (issue #2278, case 3; zm, PR #2251): a narrow Task with no continues (push_branch NULL, so its own branch
// is hyp/<task>) pushes to a contributor's fork branch of an open GitHub pull request and reports the pull request URL
// in its evidence. While checks run across lookUpWindow no review starts; once the head goes green, review_heads is
// recorded and the pull request gets exactly one reviewer Task per green head.
func TestAGreenForkPullRequestPushedByATaskOnAnotherBranchGetsItsReviewer(t *testing.T) {
	t.Parallel()

	const (
		forkPR   = "https://github.com/kl3inIT/hypomnema/pull/2251"
		forkHead = "7d3977acd9f8fdfdfdf2285535d8aa5d8c3c2143"
	)

	w := newReviewWorld(t)
	gh := &fakeGitHubFork{head: forkHead, branch: "hyp/tsk_5h23ktr6lla2kb5zpommc4o6iy", pending: true}
	client := &http.Client{Transport: gh}
	read := func(ctx context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error) {
		return githost.FindRequest(ctx, client, f.Kind, f.Repo, f.Branch, f.Hint, "gh-token")
	}

	task := w.tasks(NewTask{Ref: "fork-fix", Profile: "implementer", Kind: "narrow", Spec: "Fix the fork PR."})[0]
	d, c := w.start(task.ID)
	require.NoError(t, w.finish(c, withPR(success("Pushed to fork PR #2251."), forkPR)))

	// Past lookUpWindow while checks are still pending: no reviewer Task yet.
	for range 4 {
		require.NoError(t, w.s.FollowPullRequests(t.Context(), read, true))
		w.advance(time.Minute)
	}

	assert.Empty(t, w.reviews(), "no review while checks are pending")

	// Checks go green: review_heads is recorded and exactly one reviewer Task is created across repeated passes.
	gh.pending = false

	for range 4 {
		require.NoError(t, w.s.FollowPullRequests(t.Context(), read, true))
		w.advance(time.Minute)
	}

	prState, ok, err := w.s.PullRequestOfDispatch(t.Context(), d.ID)
	require.NoError(t, err)
	require.True(t, ok, "pull_request_lookups has PR #2251")
	assert.Equal(t, forkPR, prState.URL)
	assert.Equal(t, "open", prState.Status)
	assert.Equal(t, "passing", prState.Checks)

	seen, err := w.s.read().ObservedHeadOfRequest(t.Context(), forkPR)
	require.NoError(t, err, "review_heads row exists")
	assert.Equal(t, forkHead, seen.Head)

	require.Len(t, w.reviews(), 1, "one reviewer Task for the green fork PR head")
	assert.True(t, strings.HasPrefix(w.reviews()[0].Spec, "Review pull request: "+forkPR+"\nHead: "+forkHead+"\n"))

	// A new green head on the fork branch gets one more reviewer Task.
	gh.head = secondHead
	require.NoError(t, w.s.FollowPullRequests(t.Context(), read, true))
	require.NoError(t, w.s.FollowPullRequests(t.Context(), read, true))

	require.Len(t, w.reviews(), 2, "one reviewer Task for each green fork PR head")
	assert.True(t, strings.HasPrefix(w.reviews()[1].Spec, "Review pull request: "+forkPR+"\nHead: "+secondHead+"\n"))
}
