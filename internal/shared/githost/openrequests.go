package githost

import (
	"context"
	"errors"
	"fmt"
	"net/http"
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

var errNotYet = errors.New("not built yet")

// ListOpenRequests is one page of repo's open merge requests.
func ListOpenRequests(context.Context, *http.Client, Repo, int, string) (RequestPage, error) {
	return RequestPage{}, errNotYet
}

// ReadOpenRequest reads one merge request.
func ReadOpenRequest(context.Context, *http.Client, Request, string) (OpenRequest, error) {
	return OpenRequest{}, errNotYet
}

// RequestDiff is a merge request's diff.
func RequestDiff(context.Context, *http.Client, Request, string) (diff string, cut bool, err error) {
	return "", false, errNotYet
}

// GitLabBasicAuth is the form git's header carries a token in.
func GitLabBasicAuth(token string) string { return token }
