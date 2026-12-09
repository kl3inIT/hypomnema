package githubapp

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

// Scenario (review of PR #2484): GitHub GraphQL returns HTTP 200 with an errors array and a null pullRequest;
// reviewContext must surface an error rather than returning an empty context silently.
func TestReviewContextReturnsErrorOnGraphQLErrors(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(
			`{"errors":[{"message":"API rate limit exceeded"}],"data":{"repository":{"pullRequest":null}}}`,
		))
	}))
	t.Cleanup(srv.Close)

	c := Client{API: srv.URL, HTTP: srv.Client()}
	_, err := c.reviewContext(t.Context(), "tok", "kl3inIT/hypomnema", 42)
	require.ErrorContains(t, err, "API rate limit exceeded")
}
