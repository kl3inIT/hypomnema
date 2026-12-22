package githost

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// NormalizeBody normalizes CRLF line endings to LF so read-back comparison
// matches what GitHub or GitLab stores (issue #2833).
func NormalizeBody(s string) string {
	return strings.ReplaceAll(s, "\r\n", "\n")
}

// BodySHA256 returns the lowercase hex SHA-256 digest of NormalizeBody(s).
func BodySHA256(s string) string {
	sum := sha256.Sum256([]byte(NormalizeBody(s)))

	return hex.EncodeToString(sum[:])
}

// UpdatedBody is the verified outcome of updating a pull or merge request body.
type UpdatedBody struct {
	Request   Request
	URL       string
	SHA256    string
	UpdatedAt string
}

// UpdateRequestBody resolves the open pull or merge request for branch on repo
// (of the fork headRepo when it lives on one), updates its
// body via REST, reads it back via REST, and verifies the normalized body
// equals what was sent (issue #2833).
func UpdateRequestBody(ctx context.Context, client *http.Client, kind Kind, repo Repo, headRepo, branch, body,
	token string,
) (UpdatedBody, error) {
	if token == "" {
		return UpdatedBody{}, fmt.Errorf("updating pull request body on %s: there is no token", repo.Host)
	}

	if branch == "" {
		return UpdatedBody{}, errors.New("updating pull request body: branch is empty")
	}

	r, err := branchRequestWithHeadRepo(ctx, client, kind, repo, headRepo, branch, token)
	if err != nil {
		if errors.Is(err, ErrNoRequest) {
			return UpdatedBody{}, fmt.Errorf("no open pull request found for branch %s on %s: %w", branch, repo.Path, err)
		}

		return UpdatedBody{}, err
	}

	prURL := canonicalRequestURL(kind, r)

	if err := patchRequestBody(ctx, client, kind, r, body, token); err != nil {
		return UpdatedBody{}, err
	}

	gotBody, updatedAt, err := getRequestBody(ctx, client, kind, r, token)
	if err != nil {
		return UpdatedBody{}, err
	}

	sentHash := BodySHA256(body)
	gotHash := BodySHA256(gotBody)
	if NormalizeBody(gotBody) != NormalizeBody(body) {
		return UpdatedBody{}, fmt.Errorf("pull request %s body read-back mismatch (sent sha256 %s, got sha256 %s)",
			prURL, sentHash, gotHash)
	}

	return UpdatedBody{
		Request:   r,
		URL:       prURL,
		SHA256:    gotHash,
		UpdatedAt: updatedAt,
	}, nil
}

// canonicalRequestURL returns the canonical web URL of a pull or merge request.
func canonicalRequestURL(kind Kind, r Request) string {
	if kind == GitLab {
		return fmt.Sprintf("https://%s/%s/-/merge_requests/%d", r.Repo.Host, r.Repo.Path, r.Number)
	}

	return fmt.Sprintf("https://%s/%s/pull/%d", r.Repo.Host, r.Repo.Path, r.Number)
}

func branchRequestWithHeadRepo(ctx context.Context, client *http.Client, kind Kind, repo Repo, headRepo, branch,
	token string,
) (Request, error) {
	if headRepo == "" || strings.EqualFold(headRepo, repo.Path) {
		return branchRequest(ctx, client, kind, repo, branch, token)
	}

	if kind == GitLab {
		return gitlabForkRequest(ctx, client, repo, headRepo, branch, token)
	}

	headOwner, _, ok := strings.Cut(headRepo, "/")
	if !ok {
		return Request{}, fmt.Errorf("%s is not owner/name", headRepo)
	}

	u := &url.URL{Scheme: "https", Host: "api.github.com", Path: "/repos/" + repo.Path + "/pulls"}
	if repo.Host != GitHubHost {
		u = &url.URL{Scheme: "https", Host: repo.Host, Path: "/api/v3/repos/" + repo.Path + "/pulls"}
	}

	u.RawQuery = url.Values{
		"head": {headOwner + ":" + branch}, "state": {"open"}, "sort": {"updated"}, "direction": {"desc"},
		"per_page": {"1"},
	}.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return Request{}, fmt.Errorf("asking %s for a pull request: %w", repo.Host, err)
	}

	raw, err := askBodyAPI(client, req, kind, token, repo.Host)
	if err != nil {
		return Request{}, err
	}

	var found []struct {
		Number int `json:"number"`
	}
	if err := json.Unmarshal(raw, &found); err != nil {
		return Request{}, fmt.Errorf("reading %s's pull requests of a branch: %w", repo.Host, err)
	}

	if len(found) == 0 {
		return Request{}, ErrNoRequest
	}

	if found[0].Number <= 0 {
		return Request{}, fmt.Errorf("%s answered a pull request without a number", repo.Host)
	}

	return Request{Repo: repo, Number: found[0].Number}, nil
}

// gitlabForkRequest finds the open merge request to repo from branch of the fork headRepo. GitLab names a fork by its
// project id, which source_project_id filters on (lib/api/helpers/merge_requests_helpers.rb).
func gitlabForkRequest(ctx context.Context, client *http.Client, repo Repo, headRepo, branch, token string,
) (Request, error) {
	project := func(path, rest string, query url.Values) *url.URL {
		return &url.URL{
			Scheme: "https", Host: repo.Host, RawQuery: query.Encode(),
			Path: "/api/v4/projects/" + path + rest, RawPath: "/api/v4/projects/" + url.PathEscape(path) + rest,
		}
	}

	get := func(u *url.URL, into any) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return fmt.Errorf("asking %s for a merge request: %w", repo.Host, err)
		}

		raw, err := askBodyAPI(client, req, GitLab, token, repo.Host)
		if err != nil {
			return err
		}

		if err := json.Unmarshal(raw, into); err != nil {
			return fmt.Errorf("reading %s's merge requests of a branch: %w", repo.Host, err)
		}

		return nil
	}

	var fork struct {
		ID int `json:"id"`
	}
	if err := get(project(headRepo, "", nil), &fork); err != nil {
		return Request{}, fmt.Errorf("finding the fork %s: %w", headRepo, err)
	}

	if fork.ID <= 0 {
		return Request{}, fmt.Errorf("%s answered the project %s without an id", repo.Host, headRepo)
	}

	var found []struct {
		IID             int `json:"iid"`
		SourceProjectID int `json:"source_project_id"`
	}
	if err := get(project(repo.Path, "/merge_requests", url.Values{
		"source_branch": {branch}, "source_project_id": {strconv.Itoa(fork.ID)}, "state": {"opened"},
		"order_by": {"updated_at"}, "sort": {"desc"}, "per_page": {"1"},
	}), &found); err != nil {
		return Request{}, err
	}

	// A host that ignores the filter answers another project's request, whose body is not this Task's to write.
	if len(found) == 0 || found[0].SourceProjectID != fork.ID {
		return Request{}, ErrNoRequest
	}

	if found[0].IID <= 0 {
		return Request{}, fmt.Errorf("%s answered a merge request without a number", repo.Host)
	}

	return Request{Repo: repo, Number: found[0].IID}, nil
}

func requestRestURL(kind Kind, r Request) (*url.URL, error) {
	switch kind {
	case GitHub:
		if r.Repo.Host == GitHubHost {
			return &url.URL{
				Scheme: "https", Host: "api.github.com",
				Path: "/repos/" + r.Repo.Path + "/pulls/" + strconv.Itoa(r.Number),
			}, nil
		}

		return &url.URL{
			Scheme: "https", Host: r.Repo.Host,
			Path: "/api/v3/repos/" + r.Repo.Path + "/pulls/" + strconv.Itoa(r.Number),
		}, nil
	case GitLab:
		n := strconv.Itoa(r.Number)

		return &url.URL{
			Scheme: "https", Host: r.Repo.Host,
			Path:    "/api/v4/projects/" + r.Repo.Path + "/merge_requests/" + n,
			RawPath: "/api/v4/projects/" + url.PathEscape(r.Repo.Path) + "/merge_requests/" + n,
		}, nil
	default:
		return nil, fmt.Errorf("unknown kind of host %q", kind)
	}
}

func patchRequestBody(ctx context.Context, client *http.Client, kind Kind, r Request, body, token string) error {
	u, err := requestRestURL(kind, r)
	if err != nil {
		return err
	}

	method := http.MethodPatch
	payload := map[string]string{"body": body}
	if kind == GitLab {
		method = http.MethodPut
		payload = map[string]string{"description": body}
	}

	sent, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(sent))
	if err != nil {
		return fmt.Errorf("updating pull request body on %s: %w", r.Repo.Host, err)
	}

	req.Header.Set("Content-Type", "application/json")

	_, err = askBodyAPI(client, req, kind, token, r.Repo.Host)

	return err
}

func getRequestBody(ctx context.Context, client *http.Client, kind Kind, r Request, token string,
) (body, updatedAt string, err error) {
	u, err := requestRestURL(kind, r)
	if err != nil {
		return "", "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", "", fmt.Errorf("reading pull request body on %s: %w", r.Repo.Host, err)
	}

	raw, err := askBodyAPI(client, req, kind, token, r.Repo.Host)
	if err != nil {
		return "", "", err
	}

	if kind == GitLab {
		var mr struct {
			Description string `json:"description"`
			UpdatedAt   string `json:"updated_at"`
		}
		if err := json.Unmarshal(raw, &mr); err != nil {
			return "", "", fmt.Errorf("reading GitLab's merge request: %w", err)
		}

		return mr.Description, mr.UpdatedAt, nil
	}

	var pr struct {
		Body      string `json:"body"`
		UpdatedAt string `json:"updated_at"`
	}
	if err := json.Unmarshal(raw, &pr); err != nil {
		return "", "", fmt.Errorf("reading GitHub's pull request: %w", err)
	}

	return pr.Body, pr.UpdatedAt, nil
}

func askBodyAPI(client *http.Client, req *http.Request, kind Kind, token, host string) ([]byte, error) {
	req.Header.Set("Authorization", "Bearer "+token)
	if kind == GitHub {
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-Github-Api-Version", "2022-11-28")
	} else {
		req.Header.Set("Accept", "application/json")
	}

	once := *client
	once.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	resp, err := once.Do(req)
	if err != nil {
		return nil, fmt.Errorf("calling %s for pull request body: %w", host, transportError(err))
	}
	defer resp.Body.Close() //nolint:errcheck // answer read below

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxRequestBytes))
	if err != nil {
		return nil, fmt.Errorf("reading %s's answer about a pull request body: %w", host, transportError(err))
	}

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg := extractHostErrorMessage(raw, token)
		if msg != "" {
			return nil, fmt.Errorf("%s answered HTTP %d: %s", host, resp.StatusCode, msg)
		}

		return nil, fmt.Errorf("%s answered HTTP %d", host, resp.StatusCode)
	}

	return raw, nil
}

func extractHostErrorMessage(raw []byte, token string) string {
	var parsed struct {
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return ""
	}

	msg := strings.TrimSpace(parsed.Message)
	if msg == "" {
		msg = strings.TrimSpace(parsed.Error)
	}

	if token != "" && msg != "" {
		msg = strings.ReplaceAll(msg, token, "***")
	}

	return msg
}
