package githost

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCheckRepo(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("gitlab project access token reads project A and gets 404 on project B", func(t *testing.T) {
		t.Parallel()

		client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			user, pass, hasAuth := r.BasicAuth()
			assert.True(t, hasAuth)
			assert.Equal(t, "oauth2", user)
			assert.Equal(t, "glpat-proj-a", pass)
			assert.Equal(t, "git.company.example", r.URL.Host)
			assert.Equal(t, "git-upload-pack", r.URL.Query().Get("service"))

			switch r.URL.Path {
			case "/team/sub/project-a.git/info/refs":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/x-git-upload-pack-advertisement"}},
					Body:       io.NopCloser(strings.NewReader("")),
				}, nil
			case "/team/sub/project-b.git/info/refs":
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(``))}, nil
			case "/team/sub/login-redirect.git/info/refs":
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     http.Header{"Location": {"https://git.company.example/users/sign_in"}},
					Body:       io.NopCloser(strings.NewReader(``)),
				}, nil
			case "/team/sub/login-html.git/info/refs":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"text/html; charset=utf-8"}},
					Body:       io.NopCloser(strings.NewReader("<html>Sign in</html>")),
				}, nil
			default:
				return &http.Response{StatusCode: http.StatusInternalServerError, Body: io.NopCloser(strings.NewReader(``))}, nil
			}
		})}

		ok, err := CheckRepo(ctx, client, GitLab,
			Repo{Host: "git.company.example", Path: "team/sub/project-a"}, "glpat-proj-a")
		require.NoError(t, err)
		assert.True(t, ok)

		ok, err = CheckRepo(ctx, client, GitLab,
			Repo{Host: "git.company.example", Path: "team/sub/project-b"}, "glpat-proj-a")
		require.NoError(t, err)
		assert.False(t, ok)

		ok, err = CheckRepo(ctx, client, GitLab,
			Repo{Host: "git.company.example", Path: "team/sub/login-redirect"}, "glpat-proj-a")
		require.NoError(t, err)
		assert.False(t, ok)

		ok, err = CheckRepo(ctx, client, GitLab,
			Repo{Host: "git.company.example", Path: "team/sub/login-html"}, "glpat-proj-a")
		require.NoError(t, err)
		assert.False(t, ok)

		ok, err = CheckRepo(ctx, client, GitLab,
			Repo{Host: "git.company.example", Path: "team/sub/boom"}, "glpat-proj-a")
		require.Error(t, err)
		assert.False(t, ok)
		assert.NotContains(t, err.Error(), "glpat-proj-a")
	})

	t.Run("github.com and enterprise", func(t *testing.T) {
		t.Parallel()

		var seen []string

		client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			user, pass, hasAuth := r.BasicAuth()
			assert.True(t, hasAuth)
			assert.Equal(t, "x-access-token", user)
			assert.Equal(t, "ghp-tok", pass)

			seen = append(seen, r.URL.String())

			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/x-git-upload-pack-advertisement"}},
				Body:       io.NopCloser(strings.NewReader("")),
			}, nil
		})}

		ok, err := CheckRepo(ctx, client, GitHub, Repo{Host: GitHubHost, Path: "kl3inIT/hypomnema"}, "ghp-tok")
		require.NoError(t, err)
		assert.True(t, ok)

		ok, err = CheckRepo(ctx, client, GitHub, Repo{Host: "ghe.company.example", Path: "org/app"}, "ghp-tok")
		require.NoError(t, err)
		assert.True(t, ok)

		assert.Equal(t, []string{
			"https://github.com/kl3inIT/hypomnema.git/info/refs?service=git-upload-pack",
			"https://ghe.company.example/org/app.git/info/refs?service=git-upload-pack",
		}, seen)
	})
}

func TestCheckRepoRefusesMetadataOnlyGitLabGuestToken(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.EscapedPath() {
		case "/api/v4/projects/team%2Fprivate-app":
			// A Guest member on a private GitLab project can read project metadata.
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		case "/team/private-app.git/info/refs":
			// Git Smart HTTP clone/fetch is refused with 403 for Guest on a private project.
			return &http.Response{StatusCode: http.StatusForbidden, Body: io.NopCloser(strings.NewReader(``))}, nil
		default:
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(``))}, nil
		}
	})}

	ok, err := CheckRepo(ctx, client, GitLab,
		Repo{Host: "git.company.example", Path: "team/private-app"}, "glpat-guest")
	require.NoError(t, err)
	assert.False(t, ok, "a token that cannot git-upload-pack must not be treated as able to read the repo")
}
