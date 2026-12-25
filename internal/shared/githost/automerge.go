package githost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// AutoMergeResult is what turning a pull request's auto-merge on did: On, or why not.
type AutoMergeResult struct {
	On     bool
	Reason string
}

// EnableAutoMerge turns the host's auto-merge on for pull request r at head, with token, so the host merges it once
// its required checks pass (issue #2510); it never merges it. It does so only where the worker's own auto-merge step
// would (AutoMerge's Ready checks): on GitHub when the repository allows auto-merge and base requires a status check,
// read as Kodiak reads them (a branch protection rule or a ruleset's required_status_checks rule,
// bot/kodiak/evaluation.py requires_status_checks) but over REST, which an App's token without the administration
// permission can read; the mutation enablePullRequestAutoMerge is pinned to head with expectedHeadOid, as gh's
// --match-head-commit, with a merge commit unless the repository allows only squash or rebase. On GitLab when
// "Pipelines must succeed" is on and the merge request has a pipeline, else GitLab merges at once (glab
// mr_merge.go:223-230); then PUT .../merge with sha and both flags of auto-merge (serviceproxy's
// gitlabAutoMergeBody). A refusal is a result with its reason; an error is a host that did not answer.
func EnableAutoMerge(ctx context.Context, client *http.Client, kind Kind, r Request, head, base, token string,
) (AutoMergeResult, error) {
	if token == "" {
		return AutoMergeResult{}, fmt.Errorf("turning auto-merge on at %s: there is no token", r.Repo.Host)
	}

	switch kind {
	case GitHub:
		return githubEnableAutoMerge(ctx, client, r, head, base, token)
	case GitLab:
		return gitlabEnableAutoMerge(ctx, client, r, head, token)
	default:
		return AutoMergeResult{}, fmt.Errorf("unknown kind of host %q", kind)
	}
}

// DisableAutoMerge turns the host's auto-merge off for pull request r (GitHub's disablePullRequestAutoMerge,
// GitLab's cancel_merge_when_pipeline_succeeds).
func DisableAutoMerge(ctx context.Context, client *http.Client, kind Kind, r Request, token string) error {
	if token == "" {
		return fmt.Errorf("turning auto-merge off at %s: there is no token", r.Repo.Host)
	}

	switch kind {
	case GitHub:
		id, err := githubPullRequestID(ctx, client, r, token)
		if err != nil {
			return err
		}

		refusal, err := githubGraphQL(ctx, client, r.Repo.Host, token, `mutation($id: ID!) {
  disablePullRequestAutoMerge(input: {pullRequestId: $id}) { clientMutationId }
}`, map[string]any{"id": id}, nil)
		if err != nil {
			return err
		}

		if refusal != "" {
			return fmt.Errorf("GitHub refused to turn auto-merge off: %s", refusal)
		}

		return nil
	case GitLab:
		status, _, err := call(ctx, client, http.MethodPost, gitlabURL(r.Repo,
			"/merge_requests/"+strconv.Itoa(r.Number)+"/cancel_merge_when_pipeline_succeeds"), token, nil)
		if err != nil {
			return err
		}

		if status < 200 || status > 299 {
			return fmt.Errorf("%s answered HTTP %d to turning auto-merge off", r.Repo.Host, status)
		}

		return nil
	default:
		return fmt.Errorf("unknown kind of host %q", kind)
	}
}

const enableAutoMergeGraphQL = `mutation($id: ID!, $head: GitObjectID!, $method: PullRequestMergeMethod!) {
  enablePullRequestAutoMerge(input: {pullRequestId: $id, expectedHeadOid: $head, mergeMethod: $method}) {
    clientMutationId
  }
}`

func githubEnableAutoMerge(ctx context.Context, client *http.Client, r Request, head, base, token string,
) (AutoMergeResult, error) {
	var settings struct {
		AllowAutoMerge   bool `json:"allow_auto_merge"`
		AllowMergeCommit bool `json:"allow_merge_commit"`
		AllowSquashMerge bool `json:"allow_squash_merge"`
		AllowRebaseMerge bool `json:"allow_rebase_merge"`
	}

	if err := getJSON(ctx, client, githubURL(r.Repo, ""), token, &settings); err != nil {
		return AutoMergeResult{}, err
	}

	if !settings.AllowAutoMerge {
		return AutoMergeResult{Reason: "auto-merge is off in the repository's settings"}, nil
	}

	required, err := githubRequiresChecks(ctx, client, r.Repo, base, token)
	if err != nil {
		return AutoMergeResult{}, err
	}

	if !required {
		return AutoMergeResult{Reason: "no required check on " + base}, nil
	}

	method := "MERGE"
	switch {
	case settings.AllowMergeCommit:
	case settings.AllowSquashMerge:
		method = "SQUASH"
	case settings.AllowRebaseMerge:
		method = "REBASE"
	}

	id, err := githubPullRequestID(ctx, client, r, token)
	if err != nil {
		return AutoMergeResult{}, err
	}

	refusal, err := githubGraphQL(ctx, client, r.Repo.Host, token, enableAutoMergeGraphQL,
		map[string]any{"id": id, "head": head, "method": method}, nil)
	if err != nil {
		return AutoMergeResult{}, err
	}

	if refusal != "" {
		// Such as "Pull request is in clean status": its checks passed already and nothing waits for one.
		return AutoMergeResult{Reason: "GitHub refused it: " + refusal}, nil
	}

	return AutoMergeResult{On: true}, nil
}

// githubRequiresChecks reads whether base requires a status check: a ruleset's rule of type required_status_checks
// (GET /repos/{r}/rules/branches/{base}), or the branch protection's required checks (GET /repos/{r}/branches/{base},
// whose protection.required_status_checks a read token sees). A branch that does not exist requires none.
func githubRequiresChecks(ctx context.Context, client *http.Client, repo Repo, base, token string) (bool, error) {
	if base == "" {
		return false, nil
	}

	var rules []struct {
		Type string `json:"type"`
	}

	if err := getJSON(ctx, client, githubURL(repo, "/rules/branches/"+url.PathEscape(base)), token, &rules); err != nil &&
		!errors.Is(err, errNotFound) {
		return false, err
	}

	for _, rule := range rules {
		if rule.Type == "required_status_checks" {
			return true, nil
		}
	}

	var branch struct {
		Protection *struct {
			RequiredStatusChecks *struct {
				Contexts []string          `json:"contexts"`
				Checks   []json.RawMessage `json:"checks"`
			} `json:"required_status_checks"`
		} `json:"protection"`
	}

	err := getJSON(ctx, client, githubURL(repo, "/branches/"+url.PathEscape(base)), token, &branch)

	switch {
	case errors.Is(err, errNotFound):
		return false, nil
	case err != nil:
		return false, err
	case branch.Protection == nil || branch.Protection.RequiredStatusChecks == nil:
		return false, nil
	}

	checks := branch.Protection.RequiredStatusChecks

	return len(checks.Contexts) > 0 || len(checks.Checks) > 0, nil
}

// githubPullRequestID is the pull request's node id, which GitHub's auto-merge mutations take.
func githubPullRequestID(ctx context.Context, client *http.Client, r Request, token string) (string, error) {
	owner, name, ok := strings.Cut(r.Repo.Path, "/")
	if !ok || strings.Contains(name, "/") {
		return "", fmt.Errorf("%s is not owner/name", r.Repo.Path)
	}

	var answer struct {
		Repository struct {
			PullRequest *struct {
				ID string `json:"id"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}

	refusal, err := githubGraphQL(ctx, client, r.Repo.Host, token, `query($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) { pullRequest(number: $number) { id } }
}`, map[string]any{"owner": owner, "name": name, "number": r.Number}, &answer)
	if err != nil {
		return "", err
	}

	if refusal != "" || answer.Repository.PullRequest == nil || answer.Repository.PullRequest.ID == "" {
		return "", fmt.Errorf("GitHub answered no pull request %s#%d: %s", r.Repo.Path, r.Number, refusal)
	}

	return answer.Repository.PullRequest.ID, nil
}

// githubGraphQL sends one GraphQL request and decodes its data into out, when given; GraphQL's errors come back as
// refusal, joined, and an HTTP failure as err.
func githubGraphQL(ctx context.Context, client *http.Client, host, token, query string, variables map[string]any,
	out any,
) (string, error) {
	endpoint := "https://api.github.com/graphql"
	if host != GitHubHost {
		endpoint = (&url.URL{Scheme: "https", Host: host, Path: "/api/graphql"}).String()
	}

	status, body, err := call(ctx, client, http.MethodPost, endpoint, token,
		map[string]any{"query": query, "variables": variables})
	if err != nil {
		return "", err
	}

	if status != http.StatusOK {
		return "", fmt.Errorf("%s answered HTTP %d to a GraphQL request", host, status)
	}

	var answer struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}

	if err := json.Unmarshal(body, &answer); err != nil {
		return "", fmt.Errorf("reading %s's GraphQL answer: %w", host, err)
	}

	if len(answer.Errors) > 0 {
		messages := make([]string, 0, len(answer.Errors))
		for _, e := range answer.Errors {
			messages = append(messages, e.Message)
		}

		return strings.Join(messages, "; "), nil
	}

	if out != nil && len(answer.Data) > 0 {
		if err := json.Unmarshal(answer.Data, out); err != nil {
			return "", fmt.Errorf("reading %s's GraphQL answer: %w", host, err)
		}
	}

	return "", nil
}

func gitlabEnableAutoMerge(ctx context.Context, client *http.Client, r Request, head, token string,
) (AutoMergeResult, error) {
	var project struct {
		PipelinesMustSucceed bool `json:"only_allow_merge_if_pipeline_succeeds"`
	}

	if err := getJSON(ctx, client, gitlabURL(r.Repo, ""), token, &project); err != nil {
		return AutoMergeResult{}, err
	}

	if !project.PipelinesMustSucceed {
		return AutoMergeResult{Reason: "\"Pipelines must succeed\" is off in the project's settings"}, nil
	}

	st, err := ReadRequest(ctx, client, GitLab, r, token)
	if err != nil {
		return AutoMergeResult{}, err
	}

	if st.Checks == 0 {
		return AutoMergeResult{Reason: "the merge request has no pipeline"}, nil
	}

	status, body, err := call(ctx, client, http.MethodPut,
		gitlabURL(r.Repo, "/merge_requests/"+strconv.Itoa(r.Number)+"/merge"), token,
		map[string]any{"sha": head, "merge_when_pipeline_succeeds": true, "auto_merge": true})
	if err != nil {
		return AutoMergeResult{}, err
	}

	if status < 200 || status > 299 {
		var refused struct {
			Message any `json:"message"`
		}

		_ = json.Unmarshal(body, &refused)

		reason := fmt.Sprintf("GitLab refused it: HTTP %d", status)
		if refused.Message != nil {
			reason += fmt.Sprintf(" (%v)", refused.Message)
		}

		return AutoMergeResult{Reason: reason}, nil
	}

	return AutoMergeResult{On: true}, nil
}

// githubURL takes path already escaped, such as a branch's name through url.PathEscape: a slash in a branch's name
// is sent as %2F, which is where GitHub finds the branch.
func githubURL(repo Repo, path string) string {
	host, prefix := "api.github.com", "/repos/"
	if repo.Host != GitHubHost {
		host, prefix = repo.Host, "/api/v3/repos/"
	}

	unescaped, err := url.PathUnescape(path)
	if err != nil {
		unescaped = path
	}

	return (&url.URL{
		Scheme: "https", Host: host,
		Path:    prefix + repo.Path + unescaped,
		RawPath: prefix + repo.Path + path,
	}).String()
}

func gitlabURL(repo Repo, path string) string {
	return (&url.URL{
		Scheme: "https", Host: repo.Host,
		Path:    "/api/v4/projects/" + repo.Path + path,
		RawPath: "/api/v4/projects/" + url.PathEscape(repo.Path) + path,
	}).String()
}

// errNotFound is a host's 404.
var errNotFound = errors.New("not found")

func getJSON(ctx context.Context, client *http.Client, endpoint, token string, out any) error {
	status, body, err := call(ctx, client, http.MethodGet, endpoint, token, nil)

	switch {
	case err != nil:
		return err
	case status == http.StatusNotFound:
		return errNotFound
	case status != http.StatusOK:
		u, _ := url.Parse(endpoint)

		return fmt.Errorf("%s answered HTTP %d", u.Host, status)
	}

	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("reading the host's answer: %w", err)
	}

	return nil
}

// call sends one request with token and answers its status and body; as PostStatus, no redirect is followed, so the
// token goes nowhere else, and an error says only what failed, never what the host answered.
func call(ctx context.Context, client *http.Client, method, endpoint, token string, body any) (int, []byte, error) {
	return callUpTo(ctx, client, method, endpoint, token, body, maxRequestBytes)
}

// callUpTo is call for an answer of at most limit bytes; what is longer is cut.
func callUpTo(ctx context.Context, client *http.Client, method, endpoint, token string, body any, limit int64,
) (int, []byte, error) {
	var reader io.Reader

	if body != nil {
		sent, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}

		reader = bytes.NewReader(sent)
	}

	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return 0, nil, err
	}

	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")

	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	once := *client
	once.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	resp, err := once.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("asking %s: %w", req.URL.Host, transportError(err))
	}
	defer resp.Body.Close() //nolint:errcheck // the answer is read below

	answer, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return 0, nil, fmt.Errorf("reading %s's answer: %w", req.URL.Host, transportError(err))
	}

	return resp.StatusCode, answer, nil
}
