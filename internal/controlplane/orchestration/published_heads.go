package orchestration

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// PublishedHead is a branch update accepted by the Git host and reported by the node.
type PublishedHead struct {
	Branch string
	SHA    string
}

// PublishedPRBody is a verified pull or merge request body update reported by the node (issue #2833).
type PublishedPRBody struct {
	PullRequest string
	SHA256      string
	UpdatedAt   string
}

// methodPublishedPRBody names the call in its receipt, which answers it at a later epoch too (receiptMatches).
const methodPublishedPRBody = "published_pr_body"

type publishedPRBodyPayload struct {
	SHA256    string `json:"sha256"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// RecordPublishedPRBody binds verified pull/merge request body update evidence to its Dispatch.
func (s *Service) RecordPublishedPRBody(ctx context.Context, call NodeCall, body PublishedPRBody) error {
	if strings.TrimSpace(body.PullRequest) == "" {
		return fmt.Errorf("%w: pull request URL is required", ErrInvalid)
	}

	if _, err := hex.DecodeString(body.SHA256); err != nil || len(body.SHA256) != 64 ||
		body.SHA256 != strings.ToLower(body.SHA256) {
		return fmt.Errorf("%w: expected a lowercase 64-char hex sha256", ErrInvalid)
	}

	raw, err := json.Marshal(publishedPRBodyPayload{SHA256: body.SHA256, UpdatedAt: body.UpdatedAt})
	if err != nil {
		return err
	}

	return nodeVoid(ctx, s, call, methodPublishedPRBody, body, func(q *store.Queries, now int64, d store.Dispatch) error {
		if err := checkEpoch(d, call); err != nil {
			return err
		}

		if DispatchStatus(d.Status).settled() {
			return fmt.Errorf("%w: dispatch %s is %s", ErrConflict, d.ID, d.Status)
		}

		task, err := q.GetTask(ctx, d.TaskID)
		if err != nil {
			return err
		}

		if d.NodeID == "" || !d.StartedAt.Valid {
			return fmt.Errorf("%w: pull request body update requires a started dispatch", ErrConflict)
		}

		run, err := q.GetRun(ctx, task.RunID)
		if err != nil {
			return err
		}

		if run.Repo.String == "" {
			return fmt.Errorf("%w: pull request body update requires a Run repository", ErrConflict)
		}

		return q.RecordPublishedPRBody(ctx, store.RecordPublishedPRBodyParams{
			DispatchID:  d.ID,
			PullRequest: body.PullRequest,
			Payload:     nullString(string(raw)),
			Now:         now,
		})
	})
}

// RecordPublishedHead binds first-hand Git push evidence to its Dispatch's Run. The node sends it again after a
// passing error, so it is taken after the Dispatch settled too, except when its node's silence ended it (issue #2929).
func (s *Service) RecordPublishedHead(ctx context.Context, call NodeCall, head PublishedHead) error {
	if _, err := hex.DecodeString(head.SHA); err != nil || len(head.SHA) != 40 || head.SHA != strings.ToLower(head.SHA) {
		return fmt.Errorf("%w: expected a GitHub commit SHA", ErrInvalid)
	}
	return nodeVoid(ctx, s, call, "published_head", head, func(q *store.Queries, now int64, d store.Dispatch) error {
		if err := checkEpoch(d, call); err != nil {
			return err
		}
		silent, err := endedByNodeSilence(d)
		if err != nil {
			return err
		}
		if silent {
			return fmt.Errorf("%w: dispatch %s ended as its node was silent", ErrConflict, d.ID)
		}
		task, err := q.GetTask(ctx, d.TaskID)
		if err != nil {
			return err
		}
		if d.NodeID == "" || !d.StartedAt.Valid || head.Branch != pushBranchOf(task) {
			return fmt.Errorf("%w: push must update the branch of a started dispatch", ErrConflict)
		}
		run, err := q.GetRun(ctx, task.RunID)
		if err != nil {
			return err
		}
		if run.RepoHost.String != githost.GitHubHost || run.Repo.String == "" {
			return fmt.Errorf("%w: push evidence requires a GitHub Run repository", ErrConflict)
		}
		return q.RecordPublishedHead(ctx, store.RecordPublishedHeadParams{
			DispatchID: d.ID, Branch: head.Branch, Sha: nullString(head.SHA), Now: now,
		})
	})
}

// ListPublishedHeads returns the push evidence of all Dispatches in a Run, not just the latest attempt.
func (s *Service) ListPublishedHeads(ctx context.Context, runID string) ([]PublishedHead, error) {
	rows, err := s.read().ListPublishedHeads(ctx, runID)
	if err != nil {
		return nil, err
	}
	heads := make([]PublishedHead, 0, len(rows))
	for _, row := range rows {
		heads = append(heads, PublishedHead{Branch: row.Branch, SHA: row.Sha})
	}
	return heads, nil
}
