package orchestration

import "strings"

// CanceledByControlPlane names the control plane as the one that canceled a Task; the owner and the coordinator are
// named by their Addressee.
const CanceledByControlPlane = "control_plane"

// Why a Task was canceled, said in its canceled task.status event (issue #2782).
const (
	// CancelTaskAsked is a cancel of the Task itself, by the owner or the coordinator.
	CancelTaskAsked = "task_canceled"
	// CancelRunCanceled is a cancel of every unfinished Task of a Run that was canceled.
	CancelRunCanceled = "run_canceled"
	// CancelReviewSuperseded is a review of an older head the control plane canceled for a newer one.
	CancelReviewSuperseded = "review_superseded"
	// CancelReviewNotNeeded is an automatic review of a merge request no worker made that no longer applies: the merge
	// request changed or closed, a worker took it, or its repository's switch went off (issue #2930).
	CancelReviewNotNeeded = "review_not_needed"
	// CancelDispatchCanceled is a Task whose Dispatch ended canceled though no cancel of the Task was asked.
	CancelDispatchCanceled = "dispatch_canceled"
	// CancelStopEnded is a stop no cancel asked for (the loop guard's, the reaper's) that could not be confirmed and the
	// owner ended.
	CancelStopEnded = "stop_ended"
)

// cancelCause is who canceled a Task and why.
type cancelCause struct {
	by, why string
}

func canceledBy(by Addressee, why string) cancelCause { return cancelCause{by: string(by), why: why} }

func canceledByControlPlane(why string) cancelCause {
	return cancelCause{by: CanceledByControlPlane, why: why}
}

// cancelStopPrefix marks a Dispatch's stop_reason that holds the cause of its Task's cancel, kept there while the
// worker stops so the cancel that follows still says it.
const cancelStopPrefix = "cancel:"

func (c cancelCause) stopReason() string { return cancelStopPrefix + c.by + ":" + c.why }

// causeOfStop is the cancel cause a Dispatch's stop_reason holds; any other stop is the control plane's.
func causeOfStop(stopReason string) cancelCause {
	if rest, ok := strings.CutPrefix(stopReason, cancelStopPrefix); ok {
		if by, why, ok := strings.Cut(rest, ":"); ok {
			return cancelCause{by: by, why: why}
		}
	}

	if stopReason != "" {
		return canceledByControlPlane(stopReason)
	}

	return canceledByControlPlane(CancelDispatchCanceled)
}
