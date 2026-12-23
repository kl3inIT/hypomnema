package orchestration

import (
	"context"
	"time"

	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

const (
	// outsideQuiet is how long a head stands before it is reviewed, so that fixup pushes get one review.
	outsideQuiet = 10 * time.Minute
	// maxOutsideReviews is how many completed reviews a merge request gets, as CodeRabbit pauses after 5 reviewed
	// commits; here for good.
	maxOutsideReviews = 5
	// maxOutsideStarts is how many reviews of a repository start in outsideStartsWindow.
	maxOutsideStarts    = 5
	outsideStartsWindow = time.Hour
	// maxOutsideLive is how many run at once, over all repositories.
	maxOutsideLive = 2
	// outsideRefusedWait is when a repository whose token was refused is asked again.
	outsideRefusedWait = 10 * time.Minute
)

// OutsideEvery is how often the merge requests are listed.
const OutsideEvery = 2 * time.Minute

const (
	noteLastReview = "This was the last automatic review of this merge request."
	noteDiffCut    = "The diff is too long to review in full: only its first part was reviewed."
)

// OutsideHost reads the merge requests of a GitLab repository with its Connection's token; ErrCannotFollow for a
// repository without one.
type OutsideHost struct {
	List func(ctx context.Context, repo githost.Repo, page int) (githost.RequestPage, error)
	Read func(ctx context.Context, r githost.Request) (githost.OpenRequest, error)
	Diff func(ctx context.Context, r githost.Request) (diff string, cut bool, err error)
}

// OutsideReviews is where the automatic review of a repository's merge requests is, as the CLI and settings show it.
type OutsideReviews struct {
	// Initializing: nothing starts until the first complete listing.
	Initializing bool
	// WaitingQuiet are those whose last push is too recent, WaitingCapacity those that wait for a free place or for a
	// worker that may have made them, and Stopped those that had their last automatic review.
	WaitingQuiet, WaitingCapacity, Stopped int
	// Error is why the last listing failed, since ErrorAt.
	Error   string
	ErrorAt *time.Time
	// LastNote is the outcome of the newest review's note, "waiting" until it has one, "" when there is none.
	LastNote      string
	LastNoteAt    *time.Time
	LastNoteError string
}

// ReviewOutsideRequests is one pass over the merge requests no worker made. It does nothing yet (issue #2930).
func (s *Service) ReviewOutsideRequests(context.Context, OutsideHost) error { return nil }
