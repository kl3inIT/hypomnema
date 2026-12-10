package githost

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// CheckRepo reports whether token can read (clone/fetch) repo on its host of
// kind (issue #2319) by probing Git Smart HTTP ref discovery
// (GET https://<host>/<path>.git/info/refs?service=git-upload-pack) with the
// same Basic credential the worker's git uses (x-access-token on GitHub,
// oauth2 on GitLab). Probing git-upload-pack instead of the REST metadata API
// ensures tokens that can only read project metadata (such as a GitLab Guest
// PAT on a private project) are refused before a Run or Dispatch is created.
//
// HTTP 200 (non-HTML) returns (true, nil). HTTP 401, 403, 404, 410, and
// redirects away from /info/refs (such as a login page) return (false, nil).
// Any other status or transport error returns (false, err). As ReadIdentity and
// ReadRequest, the token goes to the host alone, and no error holds what the host
// answered beyond its status code.
func CheckRepo(ctx context.Context, client *http.Client, kind Kind, repo Repo, token string) (bool, error) {
	if token == "" {
		return false, nil
	}

	var user string

	switch kind {
	case GitHub:
		if strings.Count(repo.Path, "/") != 1 {
			return false, nil
		}

		user = "x-access-token"
	case GitLab:
		user = "oauth2"
	default:
		return false, fmt.Errorf("unknown kind of host %q", kind)
	}

	u := &url.URL{
		Scheme:   "https",
		Host:     repo.Host,
		Path:     "/" + repo.Path + ".git/info/refs",
		RawQuery: "service=git-upload-pack",
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return false, fmt.Errorf("asking %s for repository %s: %w", repo.Host, repo.Path, err)
	}

	req.SetBasicAuth(user, token)

	sameOrigin := *client
	sameOrigin.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if next.URL.Scheme != "https" || next.URL.Host != via[0].URL.Host ||
			!strings.HasSuffix(next.URL.Path, "/info/refs") || len(via) >= maxRedirects {
			return http.ErrUseLastResponse
		}

		return nil
	}

	resp, err := sameOrigin.Do(req)
	if err != nil {
		return false, fmt.Errorf("asking %s for repository %s: %w", repo.Host, repo.Path, transportError(err))
	}
	defer resp.Body.Close() //nolint:errcheck // a read-only probe; nothing is left to report

	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))

	switch resp.StatusCode {
	case http.StatusOK:
		if strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/html") {
			return false, nil
		}

		return true, nil
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusGone,
		http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return false, nil
	default:
		return false, fmt.Errorf("%s answered HTTP %d about repository %s", repo.Host, resp.StatusCode, repo.Path)
	}
}
