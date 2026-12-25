package githost

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rewriteTransport routes HTTPS requests for api.github.com or a test host to a local httptest.Server.
type rewriteTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (r rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Scheme = r.target.Scheme
	clone.URL.Host = r.target.Host
	clone.Host = r.target.Host

	return r.base.RoundTrip(clone)
}

func httptestClient(t *testing.T, srv *httptest.Server) *http.Client {
	t.Helper()

	u, err := url.Parse(srv.URL)
	require.NoError(t, err)

	return &http.Client{Transport: rewriteTransport{target: u, base: srv.Client().Transport}}
}

// Scenario (issue #2833): publish_pr_body updates the PR via REST PATCH, reads it back via REST GET, normalizes
// CRLF-only differences, returns sha256 and updated_at, and surfaces HTTP errors and read-back mismatches as errors.
func TestUpdateRequestBodyGitHub(t *testing.T) {
	t.Parallel()

	const (
		branch    = "hyp/tsk_1"
		updatedAt = "2026-12-18T07:00:00Z"
	)

	t.Run("PATCH and GET read-back succeed with CRLF normalization", func(t *testing.T) {
		t.Parallel()

		var storedBody string
		var gotPatch, gotGet bool

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "Bearer gh-tok", r.Header.Get("Authorization"))

			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/repos/kl3inIT/hypomnema/pulls":
				assert.Equal(t, "kl3inIT:"+branch, r.URL.Query().Get("head"))
				_, _ = io.WriteString(w, `[{"number":2828}]`)
			case r.Method == http.MethodPatch && r.URL.Path == "/repos/kl3inIT/hypomnema/pulls/2828":
				gotPatch = true
				var in struct {
					Body string `json:"body"`
				}
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&in))
				// Simulate GitHub returning CRLF line endings.
				storedBody = "Line 1\r\nLine 2\r\n"
				assert.Equal(t, "Line 1\nLine 2\n", in.Body)
				_, _ = io.WriteString(w, `{"number":2828,"updated_at":"`+updatedAt+`"}`)
			case r.Method == http.MethodGet && r.URL.Path == "/repos/kl3inIT/hypomnema/pulls/2828":
				gotGet = true
				assert.NoError(t, json.NewEncoder(w).Encode(map[string]string{
					"body":       storedBody,
					"updated_at": updatedAt,
				}))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		res, err := UpdateRequestBody(t.Context(), httptestClient(t, srv), GitHub,
			Repo{Host: GitHubHost, Path: "kl3inIT/hypomnema"}, "", branch, "Line 1\nLine 2\n", "gh-tok")
		require.NoError(t, err)
		assert.True(t, gotPatch)
		assert.True(t, gotGet)
		assert.Equal(t, "https://github.com/kl3inIT/hypomnema/pull/2828", res.URL)
		assert.Equal(t, BodySHA256("Line 1\nLine 2\n"), res.SHA256)
		assert.Equal(t, updatedAt, res.UpdatedAt)
	})

	t.Run("read-back mismatch returns error", func(t *testing.T) {
		t.Parallel()

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/repos/kl3inIT/hypomnema/pulls":
				_, _ = io.WriteString(w, `[{"number":2828}]`)
			case r.Method == http.MethodPatch && r.URL.Path == "/repos/kl3inIT/hypomnema/pulls/2828":
				_, _ = io.WriteString(w, `{"number":2828}`)
			case r.Method == http.MethodGet && r.URL.Path == "/repos/kl3inIT/hypomnema/pulls/2828":
				_, _ = io.WriteString(w, `{"body":"old body","updated_at":"2026-12-17T07:18:41Z"}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		_, err := UpdateRequestBody(t.Context(), httptestClient(t, srv), GitHub,
			Repo{Host: GitHubHost, Path: "kl3inIT/hypomnema"}, "", branch, "new body", "gh-tok")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "read-back mismatch")
	})

	t.Run("HTTP error includes host message and scrubs token", func(t *testing.T) {
		t.Parallel()

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/repos/kl3inIT/hypomnema/pulls":
				_, _ = io.WriteString(w, `[{"number":2828}]`)
			case r.Method == http.MethodPatch && r.URL.Path == "/repos/kl3inIT/hypomnema/pulls/2828":
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `{"message":"Resource not accessible by integration (gh-secret-tok)"}`)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		_, err := UpdateRequestBody(t.Context(), httptestClient(t, srv), GitHub,
			Repo{Host: GitHubHost, Path: "kl3inIT/hypomnema"}, "", branch, "new body", "gh-secret-tok")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "HTTP 403")
		assert.Contains(t, err.Error(), "Resource not accessible by integration")
		assert.NotContains(t, err.Error(), "gh-secret-tok")
	})
}

func TestUpdateRequestBodyGitLab(t *testing.T) {
	t.Parallel()

	const (
		branch    = "hyp/tsk_gl"
		updatedAt = "2026-12-18T08:00:00Z"
	)

	var stored string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.RawPath == "/api/v4/projects/team%2Fapi/merge_requests":
			_, _ = io.WriteString(w, `[{"iid":19}]`)
		case r.Method == http.MethodPut && r.URL.RawPath == "/api/v4/projects/team%2Fapi/merge_requests/19":
			var in struct {
				Description string `json:"description"`
			}
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&in))
			stored = in.Description
			_, _ = io.WriteString(w, `{"iid":19,"updated_at":"`+updatedAt+`"}`)
		case r.Method == http.MethodGet && r.URL.RawPath == "/api/v4/projects/team%2Fapi/merge_requests/19":
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]string{
				"description": stored,
				"updated_at":  updatedAt,
			}))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	res, err := UpdateRequestBody(t.Context(), httptestClient(t, srv), GitLab,
		Repo{Host: "gitlab.example", Path: "team/api"}, "", branch, "## Verification\nOK\n", "gl-tok")
	require.NoError(t, err)
	assert.Equal(t, "https://gitlab.example/team/api/-/merge_requests/19", res.URL)
	assert.Equal(t, BodySHA256("## Verification\nOK\n"), res.SHA256)
	assert.Equal(t, updatedAt, res.UpdatedAt)
}

// Scenario (issue #2848): two forks have an open merge request from a branch of the same name. The one of the Task's
// own fork is updated, found by its source project, and never the other's.
func TestUpdateRequestBodyGitLabFork(t *testing.T) {
	t.Parallel()

	stored := map[string]string{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const requests = "/api/v4/projects/team%2Fapi/merge_requests"

		switch path := r.URL.EscapedPath(); {
		case r.Method == http.MethodGet && path == "/api/v4/projects/me%2Fapi":
			_, _ = io.WriteString(w, `{"id":77}`)
		case r.Method == http.MethodGet && path == requests:
			assert.Equal(t, "fix", r.URL.Query().Get("source_branch"))

			if r.URL.Query().Get("source_project_id") == "77" {
				_, _ = io.WriteString(w, `[{"iid":23,"source_project_id":77}]`)
			} else {
				_, _ = io.WriteString(w, `[{"iid":19,"source_project_id":55}]`)
			}
		case r.Method == http.MethodPut:
			var in struct {
				Description string `json:"description"`
			}
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&in))
			stored[path] = in.Description
			_, _ = io.WriteString(w, `{}`)
		case r.Method == http.MethodGet && stored[path] != "":
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]string{"description": stored[path]}))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	res, err := UpdateRequestBody(t.Context(), httptestClient(t, srv), GitLab,
		Repo{Host: "gitlab.example", Path: "team/api"}, "me/api", "fix", "new body", "gl-tok")
	require.NoError(t, err)
	assert.Equal(t, "https://gitlab.example/team/api/-/merge_requests/23", res.URL)
	assert.Equal(t, map[string]string{"/api/v4/projects/team%2Fapi/merge_requests/23": "new body"}, stored)
}

// Scenario (issue #2848): a GitLab that answers a merge request of another source project than the one asked for, as one
// that does not know the filter would, gets no update.
func TestUpdateRequestBodyGitLabForkRefusesAnotherProjectsRequest(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method, "nothing is written")

		if r.URL.EscapedPath() == "/api/v4/projects/me%2Fapi" {
			_, _ = io.WriteString(w, `{"id":77}`)
		} else {
			_, _ = io.WriteString(w, `[{"iid":19,"source_project_id":55}]`)
		}
	}))
	defer srv.Close()

	_, err := UpdateRequestBody(t.Context(), httptestClient(t, srv), GitLab,
		Repo{Host: "gitlab.example", Path: "team/api"}, "me/api", "fix", "new body", "gl-tok")
	require.ErrorIs(t, err, ErrNoRequest)
}
