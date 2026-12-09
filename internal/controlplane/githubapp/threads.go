package githubapp

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// reviewComment is a review comment of a pull request, as GET /repos/{owner}/{repo}/pulls/{n}/comments lists it:
// a reply names its thread's first comment in in_reply_to_id.
type reviewComment struct {
	ID        int64  `json:"id"`
	Body      string `json:"body"`
	User      User   `json:"user"`
	InReplyTo int64  `json:"in_reply_to_id"`
}

// findingMarker finds the id orchestration.FindingMarker puts in a finding's line comment.
var findingMarker = regexp.MustCompile(`<!-- hypomnema-finding ([0-9a-f]+) -->`)

// closeFindings replies to and resolves the thread of each finding a review said was fixed or withdrawn (issue
// #2503, rows 3 and 4): "Fixed in <sha>" or the reason it was withdrawn, then GraphQL resolveReviewThread, as
// CodeRabbit resolves a thread "Addressed in commit …" and pr-agent resolves one through GraphQL
// (pr_agent/git_providers/github_provider.py resolve_comment_thread). Only a thread whose first comment bot made,
// carrying the finding's marker, and in which nobody else wrote, is touched: reviewdog keeps a comment that has a
// reply (service/github/github.go, outdated comments "with replies"), pr-agent resolves a thread only when every
// note is its own (docs/docs/usage-guide/additional_configurations.md, "Resolve outdated GitLab inline threads"),
// and CodeRabbit resolves only its own. A thread already resolved is left as it is, and a reply carrying
// orchestration.FindingClosedMarker is not made twice. A failure is logged, not returned: the next round's post
// carries every closed finding again and catches up, and the verdict's status is not held for it.
func (a *App) closeFindings(ctx context.Context, token, repo string, number int, bot string,
	rc orchestration.ReviewComments,
) {
	c := a.client
	if len(rc.Closed) == 0 {
		return
	}

	closed := map[string]orchestration.ClosedFinding{}
	for _, f := range rc.Closed {
		closed[f.ID] = f
	}

	comments, err := c.lineComments(ctx, token, repo, number)
	if err != nil {
		a.closeFailed(ctx, repo, number, rc.TaskID, hideToken(err, token))

		return
	}

	roots := map[int64]string{} // the App's first comment of each closed finding's thread, to its finding's id
	for _, cm := range comments {
		if m := findingMarker.FindStringSubmatch(cm.Body); m != nil && cm.InReplyTo == 0 &&
			strings.EqualFold(cm.User.Login, bot) && closed[m[1]].ID != "" {
			roots[cm.ID] = m[1]
		}
	}

	if len(roots) == 0 {
		return
	}

	replied, others := map[int64]bool{}, map[int64]bool{}

	for _, cm := range comments {
		id, ok := roots[cm.InReplyTo]

		switch {
		case !ok:
		case !strings.EqualFold(cm.User.Login, bot):
			others[cm.InReplyTo] = true
		case strings.Contains(cm.Body, orchestration.FindingClosedMarker(id)):
			replied[cm.InReplyTo] = true
		}
	}

	threads, err := c.reviewThreads(ctx, token, repo, number)
	if err != nil {
		a.closeFailed(ctx, repo, number, rc.TaskID, hideToken(err, token))

		return
	}

	for root, id := range roots {
		t, ok := threads[root]
		if !ok || t.resolved || others[root] {
			continue
		}

		if !replied[root] {
			path := "/repos/" + repo + "/pulls/" + strconv.Itoa(number) + "/comments/" +
				strconv.FormatInt(root, 10) + "/replies"
			if err := c.do(ctx, http.MethodPost, path, token, map[string]string{
				"body": closingReply(closed[id]),
			}, nil); err != nil {
				a.closeFailed(ctx, repo, number, rc.TaskID, hideToken(fmt.Errorf("replying to finding %s: %w", id, err), token))

				continue
			}
		}

		if err := c.resolveThread(ctx, token, t.id); err != nil {
			a.closeFailed(ctx, repo, number, rc.TaskID, hideToken(fmt.Errorf("resolving finding %s: %w", id, err), token))
		}
	}

}

func (a *App) closeFailed(ctx context.Context, repo string, number int, task string, err error) {
	a.logger.WarnContext(ctx, "the review's earlier findings could not all be closed on GitHub",
		slog.String("event", "githubapp.review_findings_not_closed"), slog.String("repository", repo),
		slog.Int("number", number), slog.String("task", task), slog.String("error", err.Error()))
}

// closingReply is the App's reply in a closed finding's thread.
func closingReply(f orchestration.ClosedFinding) string {
	text := "Withdrawn by the Hypomnema review (Task " + f.TaskID + "): " + f.Reason
	if f.State == orchestration.FindingFixed {
		sha := f.Head
		if len(sha) > 12 {
			sha = sha[:12]
		}

		text = "Fixed in `" + sha + "`, as the Hypomnema review (Task " + f.TaskID + ") found."
	}

	return text + "\n\n" + orchestration.FindingClosedMarker(f.ID)
}

// lineComments are a pull request's review comments (GET /repos/{owner}/{repo}/pulls/{n}/comments).
func (c Client) lineComments(ctx context.Context, token, repo string, number int) ([]reviewComment, error) {
	ctx, cancel := context.WithTimeout(ctx, gitHubRead)
	defer cancel()

	list := "/repos/" + repo + "/pulls/" + strconv.Itoa(number) + "/comments?per_page=100&page="

	var out []reviewComment

	for page := 1; page <= reviewPages; page++ {
		var comments []reviewComment
		if err := c.do(ctx, http.MethodGet, list+strconv.Itoa(page), token, nil, &comments); err != nil {
			return nil, fmt.Errorf("reading the review comments of %s#%d: %w", repo, number, err)
		}

		out = append(out, comments...)

		if len(comments) < 100 {
			break
		}
	}

	return out, nil
}

// reviewThread is a pull request's review thread: its node id and whether it is resolved.
type reviewThread struct {
	id       string
	resolved bool
}

const reviewThreadsGraphQL = `query($owner: String!, $name: String!, $number: Int!, $cursor: String) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      reviewThreads(first: 100, after: $cursor) {
        pageInfo { hasNextPage endCursor }
        nodes {
          id
          isResolved
          comments(first: 1) { nodes { databaseId } }
        }
      }
    }
  }
}`

// reviewThreads are a pull request's review threads by their first comment's id, as pr-agent maps a comment to its
// thread (pr_agent/git_providers/github_provider.py _review_thread_nodes with root_only).
func (c Client) reviewThreads(ctx context.Context, token, repo string, number int) (map[int64]reviewThread, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" {
		return nil, fmt.Errorf("%s is not owner/name", repo)
	}

	out := map[int64]reviewThread{}

	var cursor *string

	for range reviewPages {
		var data struct {
			Repository struct {
				PullRequest *struct {
					ReviewThreads struct {
						PageInfo struct {
							HasNextPage bool   `json:"hasNextPage"`
							EndCursor   string `json:"endCursor"`
						} `json:"pageInfo"`
						Nodes []struct {
							ID         string `json:"id"`
							IsResolved bool   `json:"isResolved"`
							Comments   struct {
								Nodes []struct {
									DatabaseID int64 `json:"databaseId"`
								} `json:"nodes"`
							} `json:"comments"`
						} `json:"nodes"`
					} `json:"reviewThreads"`
				} `json:"pullRequest"`
			} `json:"repository"`
		}

		vars := map[string]any{"owner": owner, "name": name, "number": number, "cursor": cursor}
		if err := c.graphQL(ctx, token, reviewThreadsGraphQL, vars, &data); err != nil {
			return nil, fmt.Errorf("reading the review threads of %s#%d: %w", repo, number, err)
		}

		pr := data.Repository.PullRequest
		if pr == nil {
			return nil, fmt.Errorf("reading the review threads of %s#%d: pull request not found", repo, number)
		}

		for _, t := range pr.ReviewThreads.Nodes {
			if len(t.Comments.Nodes) > 0 {
				out[t.Comments.Nodes[0].DatabaseID] = reviewThread{id: t.ID, resolved: t.IsResolved}
			}
		}

		if !pr.ReviewThreads.PageInfo.HasNextPage {
			break
		}

		next := pr.ReviewThreads.PageInfo.EndCursor
		cursor = &next
	}

	return out, nil
}

const resolveThreadGraphQL = `mutation($id: ID!) {
  resolveReviewThread(input: {threadId: $id}) { thread { isResolved } }
}`

// resolveThread resolves a review thread by its node id.
func (c Client) resolveThread(ctx context.Context, token, id string) error {
	var data struct {
		ResolveReviewThread struct {
			Thread struct {
				IsResolved bool `json:"isResolved"`
			} `json:"thread"`
		} `json:"resolveReviewThread"`
	}

	if err := c.graphQL(ctx, token, resolveThreadGraphQL, map[string]any{"id": id}, &data); err != nil {
		return err
	}

	if !data.ResolveReviewThread.Thread.IsResolved {
		return fmt.Errorf("thread %s is still not resolved", id)
	}

	return nil
}

// graphQL asks GitHub's GraphQL API, decoding the answer's data into out; an answer with errors is an error.
func (c Client) graphQL(ctx context.Context, token, query string, vars map[string]any, out any) error {
	ctx, cancel := context.WithTimeout(ctx, gitHubRead)
	defer cancel()

	var answer struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
		Data json.RawMessage `json:"data"`
	}

	if err := c.do(ctx, http.MethodPost, "/graphql", token, map[string]any{"query": query, "variables": vars},
		&answer); err != nil {
		return err
	}

	if len(answer.Errors) > 0 {
		msgs := make([]string, 0, len(answer.Errors))
		for _, e := range answer.Errors {
			msgs = append(msgs, e.Message)
		}

		return fmt.Errorf("graphql: %s", strings.Join(msgs, "; "))
	}

	if len(answer.Data) == 0 || string(answer.Data) == "null" {
		return fmt.Errorf("graphql: no data")
	}

	if err := json.Unmarshal(answer.Data, out); err != nil {
		return fmt.Errorf("reading GitHub's answer: %w", err)
	}

	return nil
}
