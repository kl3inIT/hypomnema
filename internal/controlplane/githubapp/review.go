package githubapp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// ReviewPermissions are what a reviewer's token may do (issue #2262): read the repository, its pull requests, issues
// and CI, and write nothing, as ClawSweeper's reviewer gets a read-only one-repository token ("contents, issues, and
// pull requests read", docs/pr-review-comments.md). The control plane posts the review with its own token.
var ReviewPermissions = map[string]string{
	"contents": "read", "pull_requests": "read", "issues": "read", "checks": "read", "statuses": "read",
	"actions": "read", "metadata": "read",
}

// maxDiff bounds what is read of a pull request's diff; orchestration gives a fork's review less.
const maxDiff = 1 << 20

// findingsMarker marks the review that holds a reviewer Task's line comments, by which it is not made twice.
func findingsMarker(taskID string) string {
	return "<!-- hypomnema-review-findings " + taskID + " -->"
}

// PostReview posts a reviewer Task's verdict on its pull request with the installation's token (issue #2262): it
// edits the App's one summary comment, found by orchestration.ReviewSummaryMarker, or makes it; then makes one review
// holding a line comment for each finding, once for the Task. orchestration.ErrCannotFollow when the App does not
// cover the repository.
func (a *App) PostReview(ctx context.Context, c orchestration.ReviewComments) error {
	token, cred, ok, err := a.tokenFor(ctx, c.Request.Repo.Host, c.Request.Repo.Path)
	if err != nil {
		return err
	}

	if !ok {
		return orchestration.ErrCannotFollow
	}

	repo, number, bot := c.Request.Repo.Path, c.Request.Number, cred.Slug+"[bot]"

	if err := a.client.keepSummary(ctx, token.Value, repo, number, bot, c.Summary); err != nil {
		return hideToken(err, token.Value)
	}

	if len(c.Findings) == 0 {
		return nil
	}

	marker := findingsMarker(c.TaskID)

	made, err := a.client.reviewMade(ctx, token.Value, repo, number, bot, marker)
	if err != nil || made {
		return hideToken(err, token.Value)
	}

	findings := c.Findings

	// GitHub refuses a review whole when one line comment is off the diff (422), and a reviewer may name a caller
	// outside it: only the places on the diff's new side get a line comment, as reviewdog filters its comments to
	// the diff (filter-mode diff_context). The others stay in the summary. A diff that cannot be read, or that was
	// cut at maxDiff, filters none so findings past the cut are not dropped.
	if diff, truncated, err := a.client.diff(ctx, token.Value, repo, number); err == nil && !truncated {
		lines := diffLines(diff)
		findings = slices.DeleteFunc(slices.Clone(findings), func(f orchestration.ReviewFinding) bool {
			return !lines[f.Path][f.Line]
		})

		if len(findings) == 0 {
			return nil
		}
	}

	body := marker + "\nFindings of the Hypomnema review of `" + c.Head + "` (Task " + c.TaskID + "): " + c.Verdict +
		". The summary is in the conversation."

	err = a.client.findings(ctx, token.Value, repo, number, c.Head, body, findings)

	var refused *Error
	if errors.As(err, &refused) && refused.Status == http.StatusUnprocessableEntity {
		// A line outside the diff, or a head that moved: the findings stay in the summary.
		a.logger.WarnContext(ctx, "GitHub refused a review's line comments",
			slog.String("event", "githubapp.review_lines_refused"), slog.String("repository", repo),
			slog.Int("number", number), slog.String("task", c.TaskID), slog.String("error", refused.Message))

		return nil
	}

	return hideToken(err, token.Value)
}

// Diff reads a pull request's diff with the installation's token, for the review of a fork's pull request, which
// reads it instead of running its code (issue #2262).
func (a *App) Diff(ctx context.Context, r githost.Request) (string, error) {
	token, ok, err := a.TokenFor(ctx, r.Repo.Host, r.Repo.Path)
	if err != nil {
		return "", err
	}

	if !ok {
		return "", orchestration.ErrCannotFollow
	}

	diff, _, err := a.client.diff(ctx, token.Value, r.Repo.Path, r.Number)

	return diff, hideToken(err, token.Value)
}

// issueComment is a comment of an issue's or pull request's conversation, as GitHub lists it.
type issueComment struct {
	ID   int64  `json:"id"`
	Body string `json:"body"`
	User User   `json:"user"`
}

// reviewPages bounds the pages of a pull request's comments or reviews read to find the App's own.
const reviewPages = 10

// keepSummary edits the comment of bot that starts with the summary marker on the pull request, or posts body as a
// new one (GET, then PATCH /repos/{owner}/{repo}/issues/comments/{id} or POST .../issues/{n}/comments).
func (c Client) keepSummary(ctx context.Context, token, repo string, number int, bot, body string) error {
	ctx, cancel := context.WithTimeout(ctx, gitHubRead)
	defer cancel()

	list := "/repos/" + repo + "/issues/" + strconv.Itoa(number) + "/comments?per_page=100&page="

	for page := 1; page <= reviewPages; page++ {
		var comments []issueComment
		if err := c.do(ctx, http.MethodGet, list+strconv.Itoa(page), token, nil, &comments); err != nil {
			return fmt.Errorf("reading the comments of %s#%d: %w", repo, number, err)
		}

		for _, comment := range comments {
			if strings.EqualFold(comment.User.Login, bot) &&
				strings.HasPrefix(comment.Body, orchestration.ReviewSummaryMarker) {
				path := "/repos/" + repo + "/issues/comments/" + strconv.FormatInt(comment.ID, 10)
				if err := c.do(ctx, http.MethodPatch, path, token, map[string]string{"body": body}, nil); err != nil {
					return fmt.Errorf("editing the review summary of %s#%d: %w", repo, number, err)
				}

				return nil
			}
		}

		if len(comments) < 100 {
			break
		}
	}

	path := "/repos/" + repo + "/issues/" + strconv.Itoa(number) + "/comments"
	if err := c.do(ctx, http.MethodPost, path, token, map[string]string{"body": body}, nil); err != nil {
		return fmt.Errorf("posting the review summary of %s#%d: %w", repo, number, err)
	}

	return nil
}

// reviewMade says whether bot made a review on the pull request whose body holds marker.
func (c Client) reviewMade(ctx context.Context, token, repo string, number int, bot, marker string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, gitHubRead)
	defer cancel()

	list := "/repos/" + repo + "/pulls/" + strconv.Itoa(number) + "/reviews?per_page=100&page="

	for page := 1; page <= reviewPages; page++ {
		var reviews []issueComment
		if err := c.do(ctx, http.MethodGet, list+strconv.Itoa(page), token, nil, &reviews); err != nil {
			return false, fmt.Errorf("reading the reviews of %s#%d: %w", repo, number, err)
		}

		for _, r := range reviews {
			if strings.EqualFold(r.User.Login, bot) && strings.Contains(r.Body, marker) {
				return true, nil
			}
		}

		if len(reviews) < 100 {
			break
		}
	}

	return false, nil
}

// findings makes a review that only comments, at head, with a line comment for each finding (POST
// /repos/{owner}/{repo}/pulls/{n}/reviews).
func (c Client) findings(ctx context.Context, token, repo string, number int, head, body string,
	findings []orchestration.ReviewFinding,
) error {
	ctx, cancel := context.WithTimeout(ctx, gitHubRead)
	defer cancel()

	comments := make([]map[string]any, 0, len(findings))
	for _, f := range findings {
		comments = append(comments, map[string]any{"path": f.Path, "line": f.Line, "side": "RIGHT", "body": f.Body})
	}

	path := "/repos/" + repo + "/pulls/" + strconv.Itoa(number) + "/reviews"
	if err := c.do(ctx, http.MethodPost, path, token, map[string]any{
		"commit_id": head, "event": "COMMENT", "body": body, "comments": comments,
	}, nil); err != nil {
		return fmt.Errorf("posting the review's findings on %s#%d: %w", repo, number, err)
	}

	return nil
}

// diff reads a pull request's diff (GET /repos/{owner}/{repo}/pulls/{n}, Accept: application/vnd.github.diff),
// and reports whether it was cut at maxDiff.
func (c Client) diff(ctx context.Context, token, repo string, number int) (string, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, gitHubRead)
	defer cancel()

	base := c.API
	if base == "" {
		base = API
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		strings.TrimRight(base, "/")+"/repos/"+repo+"/pulls/"+strconv.Itoa(number), nil)
	if err != nil {
		return "", false, fmt.Errorf("asking GitHub: %w", err)
	}

	req.Header.Set("Accept", "application/vnd.github.diff")
	req.Header.Set("X-Github-Api-Version", apiVersion)
	req.Header.Set("User-Agent", "hypomnema")
	req.Header.Set("Authorization", "Bearer "+token)

	client := c.HTTP
	if client == nil {
		client = http.DefaultClient
	}

	resp, err := client.Do(req)
	if err != nil {
		return "", false, fmt.Errorf("asking GitHub: %w", err)
	}

	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxDiff+1))
	if err != nil {
		return "", false, fmt.Errorf("reading GitHub's answer: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		// GitHub refuses a diff too large to give (406): only its status is said.
		return "", false, &Error{Status: resp.StatusCode, Message: "the diff of " + repo + "#" + strconv.Itoa(number)}
	}

	truncated := len(raw) > maxDiff
	if truncated {
		raw = raw[:maxDiff]
	}

	return string(raw), truncated, nil
}

// diffLines are the lines of each file's new side a unified diff shows, added or context: the lines GitHub takes a
// line comment on (side RIGHT).
func diffLines(diff string) map[string]map[int]bool {
	out := map[string]map[int]bool{}

	var (
		file string
		line int
		in   bool
	)

	for text := range strings.SplitSeq(diff, "\n") {
		switch {
		case strings.HasPrefix(text, "diff --git "):
			file, in = "", false
		case !in && strings.HasPrefix(text, "+++ "):
			file = diffPath(strings.TrimPrefix(text, "+++ "))
		case strings.HasPrefix(text, "@@ "):
			in, line = false, 0

			// @@ -a,b +c,d @@: the hunk's new side starts at line c.
			fields := strings.Fields(text)
			if len(fields) < 3 || file == "" {
				continue
			}

			start, _, _ := strings.Cut(strings.TrimPrefix(fields[2], "+"), ",")
			if n, err := strconv.Atoi(start); err == nil {
				in, line = true, n
			}
		case !in:
		case strings.HasPrefix(text, "+"), strings.HasPrefix(text, " "):
			if out[file] == nil {
				out[file] = map[int]bool{}
			}

			out[file][line] = true
			line++
		}
	}

	return out
}

// diffPath is the path a diff's "+++ " line names, without git's b/ prefix: "" for a file deleted.
func diffPath(name string) string {
	if unquoted, err := strconv.Unquote(name); err == nil {
		name = unquoted
	}

	if name == "/dev/null" {
		return ""
	}

	return strings.TrimPrefix(name, "b/")
}
