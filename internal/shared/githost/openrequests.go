package githost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The open merge requests of a GitLab project (issue #2930), which the control plane lists instead of taking webhooks,
// as it may be unreachable from a private GitLab: Renovate, Coder's gitsync and Jenkins' branch sources poll too.

// OpenRequest is a merge request as GitLab lists it, or reads it alone.
type OpenRequest struct {
	Number int
	Status RequestStatus
	// Head is the full SHA of its last commit in lower case; "" when it has none.
	Head           string
	Draft          bool
	Target, Source string
	// Fork says that Source is a branch of another project.
	Fork   bool
	Author string
	// Bot is the author's `bot`, which not every GitLab lists.
	Bot bool
	// Created is zero when GitLab's time cannot be read.
	Created time.Time

	Title, Description string
	Conflict           bool
	// Pipeline is the state of the head's pipeline; only a read of the merge request alone has it.
	Pipeline string
}

// RequestPage is one page of a listing. Next is the page after it, 0 for none. Date is the host's clock as it answered,
// to the second, zero when it gave none that can be read.
type RequestPage struct {
	Requests []OpenRequest
	Next     int
	Date     time.Time
}

// AnswerError is an answer that says the call failed, and how long the host asks to wait, 0 when it does not.
type AnswerError struct {
	Host   string
	Status int
	Wait   time.Duration
}

func (e *AnswerError) Error() string { return fmt.Sprintf("%s answered HTTP %d", e.Host, e.Status) }

// The most bytes read of a page of merge requests, whose descriptions are in it, and of a page of a diff.
const (
	maxOpenRequestsBytes = 64 << 20
	maxDiffPageBytes     = 16 << 20
	requestsPerPage      = 100
)

// EnoughDiff is how many bytes of a diff a review is given: RequestDiff asks for no page past it.
const EnoughDiff = 200 << 10

type gitlabOpenRequest struct {
	IID            int    `json:"iid"`
	State          string `json:"state"`
	SHA            string `json:"sha"`
	Draft          bool   `json:"draft"`
	WorkInProgress bool   `json:"work_in_progress"`
	SourceBranch   string `json:"source_branch"`
	TargetBranch   string `json:"target_branch"`
	SourceProject  int64  `json:"source_project_id"`
	TargetProject  int64  `json:"target_project_id"`
	CreatedAt      string `json:"created_at"`
	Title          string `json:"title"`
	Description    string `json:"description"`
	HasConflicts   bool   `json:"has_conflicts"`
	Author         struct {
		Username string `json:"username"`
		Bot      bool   `json:"bot"`
	} `json:"author"`
	HeadPipeline struct {
		Status string `json:"status"`
	} `json:"head_pipeline"`
}

var fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

func (m gitlabOpenRequest) request() OpenRequest {
	r := OpenRequest{
		Number: m.IID, Status: RequestOpen, Head: strings.ToLower(m.SHA), Draft: m.Draft || m.WorkInProgress,
		Target: m.TargetBranch, Source: m.SourceBranch, Fork: m.SourceProject != m.TargetProject,
		Author: m.Author.Username, Bot: m.Author.Bot, Title: m.Title, Description: m.Description,
		Conflict: m.HasConflicts, Pipeline: m.HeadPipeline.Status,
	}

	switch m.State {
	case "merged":
		r.Status = RequestMerged
	case "closed":
		r.Status = RequestClosed
	}

	if !fullCommit.MatchString(r.Head) {
		r.Head = ""
	}

	if at, err := time.Parse(time.RFC3339, m.CreatedAt); err == nil {
		r.Created = at.UTC()
	}

	return r
}

// ListOpenRequests is one page of repo's open merge requests, the oldest first: an order no update changes, so a row
// leaves its page only when one before it is closed.
func ListOpenRequests(
	ctx context.Context, client *http.Client, repo Repo, page int, token string,
) (RequestPage, error) {
	query := url.Values{
		"state": {"opened"}, "scope": {"all"}, "order_by": {"created_at"}, "sort": {"asc"},
		"per_page": {strconv.Itoa(requestsPerPage)}, "page": {strconv.Itoa(page)},
	}

	var found []gitlabOpenRequest

	header, err := gitlabGet(ctx, client, repo, "/merge_requests?"+query.Encode(), token, maxOpenRequestsBytes, &found)
	if err != nil {
		return RequestPage{}, fmt.Errorf("listing the merge requests of %s: %w", repo.Path, err)
	}

	out := RequestPage{Next: nextPage(header, page, len(found))}
	if at, err := http.ParseTime(header.Get("Date")); err == nil {
		out.Date = at.UTC()
	}

	for _, m := range found {
		out.Requests = append(out.Requests, m.request())
	}

	return out, nil
}

// ReadOpenRequest reads one merge request; ErrRequestGone when GitLab has it no more.
func ReadOpenRequest(ctx context.Context, client *http.Client, r Request, token string) (OpenRequest, error) {
	var found gitlabOpenRequest

	_, err := gitlabGet(ctx, client, r.Repo, "/merge_requests/"+strconv.Itoa(r.Number), token, maxRequestBytes, &found)

	var answer *AnswerError
	if errors.As(err, &answer) && (answer.Status == http.StatusNotFound || answer.Status == http.StatusGone) {
		return OpenRequest{}, fmt.Errorf("%w: %w", ErrRequestGone, err)
	}

	if err != nil {
		return OpenRequest{}, fmt.Errorf("reading merge request %d of %s: %w", r.Number, r.Repo.Path, err)
	}

	return found.request(), nil
}

type gitlabDiffFile struct {
	Diff      string `json:"diff"`
	NewPath   string `json:"new_path"`
	OldPath   string `json:"old_path"`
	New       bool   `json:"new_file"`
	Renamed   bool   `json:"renamed_file"`
	Deleted   bool   `json:"deleted_file"`
	Collapsed bool   `json:"collapsed"`
	TooLarge  bool   `json:"too_large"`
}

// RequestDiff is a merge request's diff as a unified diff, page after page until it is whole or longer than EnoughDiff.
// cut says that there is more: files not asked for, or a file whose diff GitLab left out for its size.
func RequestDiff(ctx context.Context, client *http.Client, r Request, token string) (diff string, cut bool, err error) {
	var b strings.Builder

	for page := 1; page != 0; {
		var files []gitlabDiffFile

		path := fmt.Sprintf("/merge_requests/%d/diffs?per_page=%d&page=%d", r.Number, requestsPerPage, page)

		header, err := gitlabGet(ctx, client, r.Repo, path, token, maxDiffPageBytes, &files)
		if err != nil {
			return "", false, fmt.Errorf("reading the diff of merge request %d of %s: %w", r.Number, r.Repo.Path, err)
		}

		cut = writeDiff(&b, files) || cut

		next := nextPage(header, page, len(files))
		// A host that names no later page would never end.
		if next != 0 && (next <= page || b.Len() >= EnoughDiff) {
			return b.String(), true, nil
		}

		page = next
	}

	return b.String(), cut, nil
}

// writeDiff writes files as git does, and reports whether GitLab left the diff of one out.
func writeDiff(b *strings.Builder, files []gitlabDiffFile) (cut bool) {
	for _, f := range files {
		from, to := "a/"+f.OldPath, "b/"+f.NewPath
		fmt.Fprintf(b, "diff --git %s %s\n", from, to)

		if f.Renamed {
			fmt.Fprintf(b, "rename from %s\nrename to %s\n", f.OldPath, f.NewPath)
		}

		if f.New {
			from = "/dev/null"
		}

		if f.Deleted {
			to = "/dev/null"
		}

		switch {
		case f.Diff != "":
			fmt.Fprintf(b, "--- %s\n+++ %s\n%s", from, to, f.Diff)

			if !strings.HasSuffix(f.Diff, "\n") {
				b.WriteString("\n")
			}
		case f.Collapsed || f.TooLarge:
			cut = true

			b.WriteString("(GitLab left this file's diff out for its size.)\n")
		default:
			fmt.Fprintf(b, "--- %s\n+++ %s\n(no text change)\n", from, to)
		}
	}

	return cut
}

// nextPage is the page after page: GitLab names it, and a proxy that drops its header leaves a full page to say it.
func nextPage(header http.Header, page, found int) int {
	if named, ok := header["X-Next-Page"]; ok {
		next, _ := strconv.Atoi(strings.TrimSpace(strings.Join(named, "")))

		return next
	}

	if found == requestsPerPage {
		return page + 1
	}

	return 0
}

// gitlabGet reads path of repo's project into out and returns the answer's header. As call, it follows no redirect, and
// an error says only the host's status.
func gitlabGet(ctx context.Context, client *http.Client, repo Repo, path, token string, limit int64, out any,
) (http.Header, error) {
	if token == "" {
		return nil, fmt.Errorf("asking %s: there is no token", repo.Host)
	}

	path, query, _ := strings.Cut(path, "?")

	endpoint := gitlabURL(repo, path)
	if query != "" {
		endpoint += "?" + query
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("asking %s: %w", repo.Host, err)
	}

	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")

	once := *client
	once.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	resp, err := once.Do(req)
	if err != nil {
		return nil, fmt.Errorf("asking %s: %w", repo.Host, transportError(err))
	}
	defer resp.Body.Close() //nolint:errcheck // a read-only answer; nothing is left to report

	if resp.StatusCode != http.StatusOK {
		return nil, &AnswerError{Host: repo.Host, Status: resp.StatusCode, Wait: askedWait(resp.Header)}
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("reading %s's answer: %w", repo.Host, transportError(err))
	}

	if int64(len(body)) > limit {
		return nil, fmt.Errorf("%s's answer is longer than %d MiB", repo.Host, limit>>20)
	}

	if err := json.Unmarshal(body, out); err != nil {
		return nil, fmt.Errorf("reading %s's answer: %w", repo.Host, err)
	}

	return resp.Header, nil
}

// askedWait is how long an answer asks to wait: Retry-After, else until RateLimit-Reset, measured on the host's own
// clock (Renovate reads the same two, lib/util/http/gitlab.ts:108-109, 28a21a8c8569).
func askedWait(h http.Header) time.Duration {
	if seconds, err := strconv.ParseInt(strings.TrimSpace(h.Get("Retry-After")), 10, 32); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}

	now, err := http.ParseTime(h.Get("Date"))
	if err != nil {
		return 0
	}

	if at, err := http.ParseTime(h.Get("Retry-After")); err == nil {
		return max(at.Sub(now), 0)
	}

	if reset, err := strconv.ParseInt(strings.TrimSpace(h.Get("Ratelimit-Reset")), 10, 64); err == nil {
		return max(time.Unix(reset, 0).Sub(now), 0)
	}

	return 0
}
