package pullrequests

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type fakeApp struct {
	covered bool
	req     githost.Request
	state   githost.RequestState
	err     error
}

func (a *fakeApp) FindRequest(_ context.Context, _ githost.Kind, _ githost.Repo, _ string, _ *githost.Request,
) (githost.Request, githost.RequestState, bool, error) {
	return a.req, a.state, a.covered, a.err
}

func (a *fakeApp) ReadMergedCI(_ context.Context) error { return nil }

func (a *fakeApp) PostReview(_ context.Context, _ orchestration.ReviewComments) error { return nil }

func (a *fakeApp) AutoMerge(_ context.Context, _ orchestration.AutoMergeChange) (githost.AutoMergeResult, error) {
	return githost.AutoMergeResult{}, orchestration.ErrCannotFollow
}

func TestReadPullRequestPrefersGitHubAppWhenCovered(t *testing.T) {
	t.Parallel()

	repo := githost.Repo{Host: githost.GitHubHost, Path: "kl3inIT/hypomnema"}
	hint := githost.Request{Repo: repo, Number: 42}
	wantState := githost.RequestState{Status: githost.RequestMerged, Base: "main", MergeCommit: "abc123"}

	calledFallback := false
	f := New(nil, &fakeApp{covered: true, req: hint, state: wantState},
		func(context.Context, githost.Repo) (*http.Client, string, error) {
			calledFallback = true
			return nil, "", errors.New("unexpected fallback")
		}, "", nil)

	gotReq, gotState, err := f.ReadPullRequest(t.Context(), orchestration.FollowedRequest{
		Kind: githost.GitHub, Repo: repo, Branch: "hyp/tsk_1", Hint: &hint,
	})
	require.NoError(t, err)
	assert.False(t, calledFallback)
	assert.Equal(t, hint, gotReq)
	assert.Equal(t, wantState, gotState)
}

func TestHideTokenScrubsTokenFromErrors(t *testing.T) {
	t.Parallel()

	err := hideToken(errors.New("upstream failed with ghp_secret123 in body"), "ghp_secret123")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "ghp_secret123")
	assert.Contains(t, err.Error(), "[token]")

	orig := errors.New("plain error")
	assert.Same(t, orig, hideToken(orig, "ghp_secret123"))
	assert.NoError(t, hideToken(nil, "ghp_secret123"))
}

func TestReadPullRequestClearsMergeCommitWithoutApp(t *testing.T) {
	t.Parallel()

	repo := githost.Repo{Host: githost.GitHubHost, Path: "kl3inIT/hypomnema"}
	hint := githost.Request{Repo: repo, Number: 42}

	client := &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			body := `{"data":{"repository":{"pullRequest":{"state":"MERGED","mergeable":"UNKNOWN",` +
				`"headRefOid":"b5abccde","headRefName":"hyp/tsk_1","baseRefName":"main",` +
				`"mergeCommit":{"oid":"cafebabe"},"commits":{"nodes":[]}}}}}`
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(body)),
				Header:     http.Header{"Content-Type": []string{"application/json"}},
			}, nil
		}),
	}
	f := New(nil, nil, func(context.Context, githost.Repo) (*http.Client, string, error) {
		return client, "ghp_secret123", nil
	}, "", nil)

	gotReq, gotState, err := f.ReadPullRequest(t.Context(), orchestration.FollowedRequest{
		Kind: githost.GitHub, Repo: repo, Branch: "hyp/tsk_1", Hint: &hint,
	})
	require.NoError(t, err)
	assert.Equal(t, hint, gotReq)
	assert.Equal(t, githost.RequestMerged, gotState.Status)
	assert.Empty(t, gotState.Base)
	assert.Empty(t, gotState.MergeCommit)
}

func TestReviewStatusHostUsesReviewContextOnGitLab(t *testing.T) {
	t.Parallel()

	var gotPath, gotBody string
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			gotPath = r.URL.Path
			body, _ := io.ReadAll(r.Body)
			gotBody = string(body)
			return &http.Response{
				StatusCode: http.StatusCreated,
				Body:       io.NopCloser(strings.NewReader(`{"id":1}`)),
				Header:     http.Header{"Content-Type": []string{"application/json"}},
			}, nil
		}),
	}

	f := New(nil, nil, func(context.Context, githost.Repo) (*http.Client, string, error) {
		return client, "glpat_tok", nil
	}, "https://hyp.example", nil)

	host := f.ReviewStatusHost()
	repo := githost.Repo{Host: "gitlab.example", Path: "team/app"}
	err := host.Post(t.Context(), orchestration.ReviewStatus{
		Kind: githost.GitLab, Request: githost.Request{Repo: repo, Number: 7},
		Head: "deadbeef", State: githost.StatusSuccess, Description: "looks good", TaskID: "tsk_9",
	})
	require.NoError(t, err)
	assert.Contains(t, gotPath, "/statuses/deadbeef")
	wantJSON := `{"state":"success","name":"review","description":"looks good",` +
		`"target_url":"https://hyp.example/team?task=tsk_9"}`
	assert.JSONEq(t, wantJSON, gotBody)
}

// Scenario (issue #2930): a review's note goes to the merge request with the repository's Connection token, which
// neither the note nor an error shows.
func TestReviewNoteGoesWithTheConnectionsTokenAndHidesIt(t *testing.T) {
	t.Parallel()

	var posted string

	status := http.StatusCreated
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			assert.Equal(t, "Bearer glpat_tok", r.Header.Get("Authorization"))

			answer, code := "[]", http.StatusOK

			const thread = `{"id":"d1","notes":[{"id":1,"body":"<closed>","author":{"id":7}}]}`

			switch {
			case r.URL.Path == "/api/v4/user":
				answer = `{"id":7}`
			case r.Method == http.MethodPost:
				body, _ := io.ReadAll(r.Body)
				posted += string(body)
				answer, code = `{"message":"glpat_tok"}`, status
			case strings.HasSuffix(r.URL.Path, "/discussions"):
				answer = "[" + thread + "]"
			case strings.HasSuffix(r.URL.Path, "/discussions/d1"):
				answer = thread
			case strings.HasSuffix(r.URL.Path, "/versions"):
				answer = `[{"id":1,"head_commit_sha":"h"}]`
			case strings.HasSuffix(r.URL.Path, "/versions/1"):
				answer = `{"head_commit_sha":"h","base_commit_sha":"b","start_commit_sha":"s",` +
					`"diffs":[{"old_path":"a.go","new_path":"a.go","diff":"@@ -0,0 +1 @@\n+x"}]}`
			}

			return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(answer)),
				Header: http.Header{}}, nil
		}),
	}
	host := New(nil, nil, func(context.Context, githost.Repo) (*http.Client, string, error) {
		return client, "glpat_tok", nil
	}, "", nil).ReviewStatusHost()
	note := githost.ReviewNote{
		Request: githost.Request{Repo: githost.Repo{Host: "gitlab.example", Path: "team/app"}, Number: 7},
		Marker:  orchestration.ReviewSummaryMarker,
		Open: []githost.ReviewThread{{
			Marker: "<open>", Body: "<open> thread glpat_tok", Head: "h", Path: "a.go", Line: 1,
		}},
		Closed: []githost.ClosedThread{{Marker: "<closed>", ReplyMarker: "<said>", Reply: "<said> reply glpat_tok"}},
		Text: func(map[string]githost.ThreadNote) (string, error) {
			return orchestration.ReviewSummaryMarker + "\nprints glpat_tok", nil
		},
		Due: func(context.Context) error { return nil },
	}

	require.NoError(t, host.Note(t.Context(), note))
	assert.Contains(t, posted, "prints ***")
	assert.Contains(t, posted, "thread ***")
	assert.Contains(t, posted, "reply ***")
	assert.NotContains(t, posted, "glpat_tok")

	status = http.StatusForbidden
	err := host.Note(t.Context(), note)
	require.ErrorIs(t, err, githost.ErrNoteRefused)
	assert.NotContains(t, err.Error(), "glpat_tok")
}

// Scenario (issue #2930): the merge requests of a repository are listed, read and their diff taken with its Connection's
// token. What GitLab answers stays readable to who decides how long to wait, and a repository without a Connection is
// one that cannot be followed.
func TestOutsideHostReadsWithTheConnectionsToken(t *testing.T) {
	t.Parallel()

	status := http.StatusOK
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "Bearer glpat_tok", r.Header.Get("Authorization"))

		body := `{"iid":7,"state":"opened"}`
		if strings.HasSuffix(r.URL.Path, "/merge_requests") || strings.HasSuffix(r.URL.Path, "/diffs") {
			body = "[" + body + "]"
		}

		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)),
			Header: http.Header{"Retry-After": {"90"}}}, nil
	})}

	repo := githost.Repo{Host: "gitlab.example", Path: "team/app"}
	host := New(nil, nil, func(context.Context, githost.Repo) (*http.Client, string, error) {
		return client, "glpat_tok", nil
	}, "", nil).OutsideHost()

	page, err := host.List(t.Context(), repo, 1)
	require.NoError(t, err)
	require.Len(t, page.Requests, 1)

	one, err := host.Read(t.Context(), githost.Request{Repo: repo, Number: 7})
	require.NoError(t, err)
	assert.Equal(t, 7, one.Number)

	diff, _, err := host.Diff(t.Context(), githost.Request{Repo: repo, Number: 7})
	require.NoError(t, err)
	assert.NotEmpty(t, diff)

	status = http.StatusTooManyRequests
	_, err = host.List(t.Context(), repo, 1)

	var refused *githost.AnswerError

	require.ErrorAs(t, err, &refused)
	assert.Equal(t, 90*time.Second, refused.Wait)

	none := New(nil, nil, func(context.Context, githost.Repo) (*http.Client, string, error) {
		return nil, "", orchestration.ErrCannotFollow
	}, "", nil).OutsideHost()
	_, err = none.List(t.Context(), repo, 1)
	require.ErrorIs(t, err, orchestration.ErrCannotFollow)
}
