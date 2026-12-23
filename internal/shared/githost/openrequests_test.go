package githost

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// gitLabAnswering is a GitLab server that answers every call with handler, and a client that reaches it as repo's host.
func gitLabAnswering(t *testing.T, handler http.HandlerFunc) (*http.Client, Repo) {
	t.Helper()

	srv := httptest.NewTLSServer(handler)
	t.Cleanup(srv.Close)

	u, err := url.Parse(srv.URL)
	require.NoError(t, err)

	return srv.Client(), Repo{Host: u.Host, Path: "team/app"}
}

// Scenario (issue #2930): the listing gives what decides on a review, a fork's branch as a fork's, and what a proxy or
// an older GitLab leaves out as unknown. An answer that failed says how long the host asks to wait; no redirect takes
// the token elsewhere.
func TestListOpenRequests(t *testing.T) {
	t.Parallel()

	const head = "0123456789abcdef0123456789abcdef01234567"

	client, repo := gitLabAnswering(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer the-token", r.Header.Get("Authorization"))
		w.Header().Set("Date", "Thu, 24 Dec 2026 09:00:00 GMT")

		switch r.URL.Query().Get("page") {
		case "1":
			w.Header().Set("X-Next-Page", "2")

			_, _ = io.WriteString(w, `[{"iid":7,"state":"opened","sha":"`+head+`","work_in_progress":true,
				"source_branch":"fix","target_branch":"main","source_project_id":2,"target_project_id":1,
				"created_at":"2026-12-24T09:15:00.123+07:00","author":{"username":"renovate","bot":true}},
				{"iid":8,"state":"opened","sha":null,"source_project_id":1,"target_project_id":1}]`)
		case "2":
			w.Header().Set("X-Next-Page", "")

			_, _ = io.WriteString(w, `[]`)
		case "3":
			w.Header().Set("Retry-After", "90")
			w.WriteHeader(http.StatusTooManyRequests)
		case "4":
			w.Header().Set("Ratelimit-Reset", "1798102860") // a minute after Date
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			http.Redirect(w, r, "/users/sign_in", http.StatusFound)
		}
	})

	page, err := ListOpenRequests(t.Context(), client, repo, 1, "the-token")
	require.NoError(t, err)
	assert.Equal(t, 2, page.Next)
	assert.Equal(t, time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC), page.Date)
	assert.Equal(t, []OpenRequest{
		{Number: 7, Status: RequestOpen, Head: head, Draft: true, Target: "main", Source: "fix", Fork: true,
			Author: "renovate", Bot: true, Created: time.Date(2026, 12, 24, 2, 15, 0, 123_000_000, time.UTC)},
		{Number: 8, Status: RequestOpen},
	}, page.Requests)

	page, err = ListOpenRequests(t.Context(), client, repo, 2, "the-token")
	require.NoError(t, err)
	assert.Zero(t, page.Next)

	for page, want := range map[int]AnswerError{
		3: {Host: repo.Host, Status: http.StatusTooManyRequests, Wait: 90 * time.Second},
		4: {Host: repo.Host, Status: http.StatusTooManyRequests, Wait: time.Minute},
		5: {Host: repo.Host, Status: http.StatusFound},
	} {
		_, err = ListOpenRequests(t.Context(), client, repo, page, "the-token")

		var got *AnswerError

		require.ErrorAs(t, err, &got)
		assert.Equal(t, want, *got)
		assert.NotContains(t, err.Error(), "the-token")
	}
}

// Scenario (issue #2930): GitLab's diff is given as git writes it, and says when it is not whole.
func TestRequestDiff(t *testing.T) {
	t.Parallel()

	answer := `[{"old_path":"a.go","new_path":"a.go","diff":"@@ -1 +1 @@\n-a\n+b\n"},
		{"old_path":"new.go","new_path":"new.go","new_file":true,"diff":"@@ -0,0 +1 @@\n+x"},
		{"old_path":"old.go","new_path":"moved.go","renamed_file":true,"diff":""}]`
	client, repo := gitLabAnswering(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v4/projects/team%2Fapp/merge_requests/7/diffs", r.URL.EscapedPath())

		_, _ = io.WriteString(w, answer)
	})
	r := Request{Repo: repo, Number: 7}

	diff, cut, err := RequestDiff(t.Context(), client, r, "the-token")
	require.NoError(t, err)
	assert.False(t, cut)
	assert.Equal(t, `diff --git a/a.go b/a.go
--- a/a.go
+++ b/a.go
@@ -1 +1 @@
-a
+b
diff --git a/new.go b/new.go
--- /dev/null
+++ b/new.go
@@ -0,0 +1 @@
+x
diff --git a/old.go b/moved.go
rename from old.go
rename to moved.go
--- a/old.go
+++ b/moved.go
(no text change)
`, diff)

	answer = `[{"old_path":"big.go","new_path":"big.go","diff":"","too_large":true}]`
	diff, cut, err = RequestDiff(t.Context(), client, r, "the-token")
	require.NoError(t, err)
	assert.True(t, cut, "a file GitLab left out is said")
	assert.Contains(t, diff, "left this file's diff out")
}

// Scenario (issue #2930): only a merge request GitLab has no more is gone; a refused read is not.
func TestReadOpenRequestSaysWhenItIsGone(t *testing.T) {
	t.Parallel()

	status := http.StatusNotFound
	client, repo := gitLabAnswering(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) })

	_, err := ReadOpenRequest(t.Context(), client, Request{Repo: repo, Number: 7}, "the-token")
	require.ErrorIs(t, err, ErrRequestGone)

	status = http.StatusForbidden
	_, err = ReadOpenRequest(t.Context(), client, Request{Repo: repo, Number: 7}, "the-token")
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrRequestGone)
}
