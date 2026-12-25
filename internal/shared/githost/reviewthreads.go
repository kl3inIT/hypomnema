package githost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The threads of a review's serious findings on a GitLab merge request (issue #2930, rows 4, 5 and 8).
//
// They go out as pr-agent's do (pr_agent/git_providers/gitlab_provider.py:2694-2712 and :2831-2857, b35091629675):
// each is made as a draft note, which only its author sees, and one bulk publish makes them one review with one mail.
// Unlike pr-agent, a draft that is not ours is never published. GitLab's bulk publish takes every draft of the account
// before GitLab 19.7 and only those of `ids` since (doc/api/draft_notes.md), so before it a person's account, in which
// a draft may be started at any moment, has ours published one by one, each with its own mail
// (Note#skip_notification? is true only in a review).

// ErrThreadsNotClosed says that the note is written but GitLab refuses to have a thread replied to or resolved.
var ErrThreadsNotClosed = errors.New("a thread whose finding is closed could not be resolved")

// The most threads one review opens and one pass closes, and the most diff versions read to place them. A finding
// over the first stays in the note until the next review; a thread over the second is closed by the next pass.
const (
	maxNewThreads    = 20
	maxClosedThreads = 20
	maxDiffVersions  = 5
)

type discussion struct {
	ID    string       `json:"id"`
	Notes []gitlabNote `json:"notes"`
}

// ownThread is a thread whose first note is ours and carries marker.
type ownThread struct {
	discussion
	marker string
}

type draftNote struct {
	ID         int64   `json:"id"`
	Note       string  `json:"note"`
	Discussion *string `json:"discussion_id"`
	// LineCode is null for a draft GitLab could not place, and absent where GitLab does not say.
	LineCode json.RawMessage `json:"line_code"`
}

type diffPosition struct {
	BaseSHA  string `json:"base_sha"`
	StartSHA string `json:"start_sha"`
	HeadSHA  string `json:"head_sha"`
	Type     string `json:"position_type"`
	OldPath  string `json:"old_path"`
	NewPath  string `json:"new_path"`
	OldLine  int    `json:"old_line,omitempty"`
	NewLine  int    `json:"new_line,omitempty"`
}

// refuses reports whether err is GitLab's answer that it will not do this one thing. It answers a draft it cannot
// publish with 500 (lib/api/draft_notes.rb), so for threads a 500 is a refusal too: trying it for a day would hold
// back the note, which carries the finding's text.
func refuses(err error) bool {
	return errors.Is(err, ErrNoteRefused) || answered(err, http.StatusInternalServerError)
}

// openThreads gives each finding of n.Open without a thread one, and returns the threads there are then. A finding
// whose position is not in the diff, or is refused, has none.
func (c *noteClient) openThreads(ctx context.Context, n ReviewNote) ([]ownThread, error) {
	threads, err := c.ownThreads(ctx, n)
	if err != nil {
		return nil, err
	}

	left, _, err := c.drafts(ctx, n)
	if refuses(err) {
		return threads, nil
	}

	if err != nil {
		return nil, err
	}

	var missing []ReviewThread

	for _, f := range n.Open {
		if !slices.ContainsFunc(threads, func(t ownThread) bool { return t.marker == f.Marker }) {
			missing = append(missing, f)
		}
	}

	places, err := c.places(ctx, missing)
	if err != nil {
		return nil, err
	}

	if len(left)+len(places) == 0 {
		return threads, nil
	}

	// A stopped attempt's: their place and text may be out of date.
	if len(left) > 0 {
		if err := n.Due(ctx); err != nil {
			return nil, err
		}

		if err := c.deleteDrafts(ctx, left); err != nil {
			return nil, err
		}
	}

	made := map[int64]string{} // our drafts, by id, to their marker

	for _, f := range missing {
		at, ok := places[f.Marker]
		if !ok || len(made) == maxNewThreads {
			continue
		}

		if err := n.Due(ctx); err != nil {
			return nil, err
		}

		id, err := c.makeDraft(ctx, f.Body, at)
		if err != nil {
			return nil, err
		}

		if id != 0 {
			made[id] = f.Marker
		}
	}

	if err := c.publish(ctx, n, made); err != nil {
		return nil, err
	}

	// What GitLab did not publish it keeps as a draft, or drops without a word before 19.6: only the list says which
	// findings have a thread now.
	if threads, err = c.ownThreads(ctx, n); err != nil {
		return nil, err
	}

	return threads, c.dropDrafts(ctx, n)
}

// makeDraft makes a draft at a place and returns its id, 0 when GitLab refuses the place. GitLab takes a draft whose
// line it does not find, with a null line_code, and fails later on publishing it, so such a draft is deleted
// (pr-agent gitlab_provider.py:2703-2709 and :2810-2828, b35091629675).
func (c *noteClient) makeDraft(ctx context.Context, body string, at diffPosition) (int64, error) {
	var d draftNote

	err := c.do(ctx, http.MethodPost, "/draft_notes", map[string]any{"note": body, "position": at}, &d)

	switch {
	case refuses(err):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("making a draft of a thread: %w", err)
	case string(d.LineCode) == "null":
		return 0, c.deleteDrafts(ctx, []draftNote{d})
	}

	return d.ID, nil
}

// publish publishes the drafts made, together where that cannot take a draft that is not ours.
func (c *noteClient) publish(ctx context.Context, n ReviewNote, made map[int64]string) error {
	if len(made) == 0 {
		return nil
	}

	batch, err := c.takesIDs(ctx)
	if err != nil {
		return err
	}

	ours, others, err := c.drafts(ctx, n)
	if err != nil {
		return err
	}

	ids := []int64{}

	for _, d := range ours {
		if made[d.ID] == "" {
			others++
		} else {
			ids = append(ids, d.ID)
		}
	}

	if len(ids) == 0 {
		return nil
	}

	if batch || (c.bot && others == 0) {
		if err := n.Due(ctx); err != nil {
			return err
		}

		err := c.do(ctx, http.MethodPost, "/draft_notes/bulk_publish", map[string]any{"ids": ids}, nil)
		if err == nil {
			return nil
		}

		if !refuses(err) {
			return fmt.Errorf("publishing the drafts: %w", err)
		}

		// One draft fails the whole batch (pr-agent gitlab_provider.py:2843), maybe after others were published.
		threads, err := c.ownThreads(ctx, n)
		if err != nil {
			return err
		}

		ids = slices.DeleteFunc(ids, func(id int64) bool {
			return slices.ContainsFunc(threads, func(t ownThread) bool { return t.marker == made[id] })
		})
	}

	for _, id := range ids {
		if err := n.Due(ctx); err != nil {
			return err
		}

		err := c.do(ctx, http.MethodPut, "/draft_notes/"+strconv.FormatInt(id, 10)+"/publish", nil, nil)
		if err != nil && !refuses(err) && !answered(err, http.StatusNotFound) {
			return fmt.Errorf("publishing a draft: %w", err)
		}
	}

	return nil
}

// takesIDs reports whether GitLab's bulk publish publishes only the drafts it is given: since 19.7. One that will not
// say its version counts as older.
func (c *noteClient) takesIDs(ctx context.Context) (bool, error) {
	var at struct {
		Version string `json:"version"`
	}

	err := noteCall(ctx, c.client, http.MethodGet, c.host+"/version", c.token, nil, &at)
	if refuses(err) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("reading GitLab's version: %w", err)
	}

	var major, minor int
	if _, err := fmt.Sscanf(at.Version, "%d.%d", &major, &minor); err != nil {
		return false, nil //nolint:nilerr // an unknown version is an old one
	}

	if major == 19 && minor == 7 {
		// 19.7.0-pre is what GitLab.com ran while 19.7 was written, maybe before ids.
		return !strings.Contains(at.Version, "-pre"), nil
	}

	return major > 19 || (major == 19 && minor > 7), nil
}

// closeThreads replies to and resolves the thread of each finding of n.Closed, as githubapp's closeFindings does on
// GitHub: only one that is ours, still open, and in which nobody else wrote (pr-agent _eligible_own_inline_thread,
// gitlab_provider.py:191-215, b35091629675).
func (c *noteClient) closeThreads(ctx context.Context, n ReviewNote, threads []ownThread) error {
	var refused []error

	tried := 0

	for _, t := range threads {
		i := slices.IndexFunc(n.Closed, func(f ClosedThread) bool { return f.Marker == t.marker })
		if i < 0 || !c.untouched(t.discussion, n.Closed[i]) {
			continue
		}

		if tried == maxClosedThreads {
			if len(refused) == 0 {
				return errors.New("more threads wait to be closed than one pass closes")
			}

			break
		}

		tried++

		err := c.closeThread(ctx, n, t.ID, n.Closed[i])
		if errors.Is(err, ErrNoteRefused) {
			refused = append(refused, err)
		} else if err != nil {
			return err
		}
	}

	if len(refused) > 0 {
		return fmt.Errorf("%w: %w", ErrThreadsNotClosed, errors.Join(refused...))
	}

	return nil
}

func (c *noteClient) closeThread(ctx context.Context, n ReviewNote, id string, f ClosedThread) error {
	now, ok, err := c.stillUntouched(ctx, id, f)
	if err != nil || !ok {
		return err
	}

	path := "/discussions/" + id

	if !slices.ContainsFunc(now.Notes, func(note gitlabNote) bool { return c.wrote(note, f.ReplyMarker) }) {
		if err := n.Due(ctx); err != nil {
			return err
		}

		if err := c.do(ctx, http.MethodPost, path+"/notes", map[string]string{"body": f.Reply}, nil); err != nil {
			return fmt.Errorf("replying in a thread: %w", err)
		}

		if _, ok, err = c.stillUntouched(ctx, id, f); err != nil || !ok {
			return err
		}
	}

	if err := n.Due(ctx); err != nil {
		return err
	}

	if err := c.do(ctx, http.MethodPut, path, map[string]bool{"resolved": true}, nil); err != nil {
		return fmt.Errorf("resolving a thread: %w", err)
	}

	return nil
}

// stillUntouched reads a thread again before a write in it.
func (c *noteClient) stillUntouched(ctx context.Context, id string, f ClosedThread) (discussion, bool, error) {
	var d discussion

	err := c.do(ctx, http.MethodGet, "/discussions/"+id, nil, &d)
	if answered(err, http.StatusNotFound) {
		return discussion{}, false, nil
	}

	if err != nil {
		return discussion{}, false, fmt.Errorf("reading a thread: %w", err)
	}

	return d, c.untouched(d, f), nil
}

// untouched reports whether f's thread is open and holds only our opener and our reply. The account may be a person's,
// so a note of its own without our marker is that person's; GitLab's own system notes are nobody's.
func (c *noteClient) untouched(d discussion, f ClosedThread) bool {
	return len(d.Notes) > 0 && !d.Notes[0].Resolved && c.wrote(d.Notes[0], f.Marker) &&
		!slices.ContainsFunc(d.Notes[1:], func(n gitlabNote) bool { return !n.System && !c.wrote(n, f.ReplyMarker) })
}

// ownThreads are the threads of n's findings: those whose first note the token's own user wrote with the marker.
func (c *noteClient) ownThreads(ctx context.Context, n ReviewNote) ([]ownThread, error) {
	var out []ownThread

	for page := 1; page <= maxNotePages; page++ {
		var found []discussion
		if err := c.do(ctx, http.MethodGet, "/discussions?per_page=100&page="+strconv.Itoa(page), nil, &found); err != nil {
			return nil, fmt.Errorf("reading the merge request's threads: %w", err)
		}

		for _, d := range found {
			if len(d.Notes) == 0 {
				continue
			}

			if marker := n.markerOf(d.Notes[0].Body); marker != "" && c.wrote(d.Notes[0], marker) {
				out = append(out, ownThread{discussion: d, marker: marker})
			}
		}

		if len(found) < 100 {
			return out, nil
		}
	}

	// Opening one now could make a second.
	return nil, fmt.Errorf("%w: the merge request has more threads than are read to find ours", ErrNoteRefused)
}

// markerOf is the marker of n's finding that text starts with, "" for any other text.
func (n ReviewNote) markerOf(text string) string {
	for _, f := range n.Open {
		if strings.HasPrefix(text, f.Marker) {
			return f.Marker
		}
	}

	for _, f := range n.Closed {
		if strings.HasPrefix(text, f.Marker) {
			return f.Marker
		}
	}

	return ""
}

// drafts are the account's drafts on the merge request that are ours, and how many are not. GitLab lists only the
// token's own user's, all at once (lib/api/draft_notes.rb load_draft_notes).
func (c *noteClient) drafts(ctx context.Context, n ReviewNote) (ours []draftNote, others int, err error) {
	var found []draftNote
	if err := c.do(ctx, http.MethodGet, "/draft_notes?per_page=100", nil, &found); err != nil {
		return nil, 0, fmt.Errorf("reading the account's drafts: %w", err)
	}

	for _, d := range found {
		if d.Discussion == nil && n.markerOf(d.Note) != "" {
			ours = append(ours, d)
		} else {
			others++
		}
	}

	return ours, others, nil
}

// dropDrafts deletes our own drafts: left in a person's account, they would go out with that person's next review.
func (c *noteClient) dropDrafts(ctx context.Context, n ReviewNote) error {
	ours, _, err := c.drafts(ctx, n)
	if err != nil {
		return err
	}

	return c.deleteDrafts(ctx, ours)
}

func (c *noteClient) deleteDrafts(ctx context.Context, drafts []draftNote) error {
	for _, d := range drafts {
		err := c.do(ctx, http.MethodDelete, "/draft_notes/"+strconv.FormatInt(d.ID, 10), nil, nil)
		if err != nil && !errors.Is(err, ErrNoteRefused) {
			return fmt.Errorf("deleting a draft of ours: %w", err)
		}
	}

	return nil
}

type diffVersion struct {
	ID    int64      `json:"id"`
	Head  string     `json:"head_commit_sha"`
	Base  string     `json:"base_commit_sha"`
	Start string     `json:"start_commit_sha"`
	Diffs []fileDiff `json:"diffs"`
}

type fileDiff struct {
	OldPath string `json:"old_path"`
	NewPath string `json:"new_path"`
	Renamed bool   `json:"renamed_file"`
	Deleted bool   `json:"deleted_file"`
	Diff    string `json:"diff"`
}

// places are the positions of the findings that are in the merge request's diff, by marker. Each is on the newest
// version whose head the finding's review named, as Open Code Review picks it (post_review.py _pick_version:997-1021,
// b4f617a60f22), but with no other version in its place: its lines would be others.
func (c *noteClient) places(ctx context.Context, findings []ReviewThread) (map[string]diffPosition, error) {
	out := map[string]diffPosition{}
	if len(findings) == 0 {
		return out, nil
	}

	newest, err := c.versions(ctx)
	if refuses(err) {
		return out, nil
	}

	if err != nil {
		return nil, err
	}

	read := map[string]diffVersion{}

	for _, f := range findings {
		v, ok := read[f.Head]
		if !ok && newest[f.Head] != 0 && len(read) < maxDiffVersions {
			err := c.do(ctx, http.MethodGet, "/versions/"+strconv.FormatInt(newest[f.Head], 10), nil, &v)
			if tooLong := new(json.SyntaxError); errors.As(err, &tooLong) || refuses(err) {
				v = diffVersion{} // read once: nothing can be placed on it
			} else if err != nil {
				return nil, fmt.Errorf("reading the merge request's diff: %w", err)
			}

			read[f.Head] = v
		}

		if at, ok := v.place(f.Path, f.Line); ok {
			out[f.Marker] = at
		}
	}

	return out, nil
}

// versions are the ids of the merge request's newest diff version of each head.
func (c *noteClient) versions(ctx context.Context) (map[string]int64, error) {
	newest := map[string]int64{}

	for page := 1; page <= maxNotePages; page++ {
		var found []diffVersion
		if err := c.do(ctx, http.MethodGet, "/versions?per_page=100&page="+strconv.Itoa(page), nil, &found); err != nil {
			return nil, fmt.Errorf("reading the merge request's versions: %w", err)
		}

		for _, v := range found {
			newest[v.Head] = max(newest[v.Head], v.ID)
		}

		if len(found) < 100 {
			break
		}
	}

	return newest, nil
}

// place is where line of path is in the version's diff. A path:line names the head's file, so it is a line on the new
// side; only a path the head no longer has, a deleted file or a renamed one's old name, is read on the old side.
func (v diffVersion) place(path string, line int) (diffPosition, bool) {
	if v.Base == "" || v.Start == "" || v.Head == "" {
		return diffPosition{}, false
	}

	i := slices.IndexFunc(v.Diffs, func(f fileDiff) bool { return !f.Deleted && f.NewPath == path })
	oldSide := i < 0

	if oldSide {
		i = slices.IndexFunc(v.Diffs, func(f fileDiff) bool { return (f.Deleted || f.Renamed) && f.OldPath == path })
	}

	if i < 0 {
		return diffPosition{}, false
	}

	oldLine, newLine, ok := diffLine(v.Diffs[i].Diff, line, oldSide)

	return diffPosition{
		BaseSHA: v.Base, StartSHA: v.Start, HeadSHA: v.Head, Type: "text",
		OldPath: v.Diffs[i].OldPath, NewPath: v.Diffs[i].NewPath, OldLine: oldLine, NewLine: newLine,
	}, ok
}

var hunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// diffLine finds a line of one side in a file's diff and returns its numbers as GitLab wants them: an added line has
// only a new one, a removed line only an old one, and an unchanged line both (t3code
// packages/source-control-gitlab/src/server/GitLabPullRequestCli.ts gitLabReviewPositionLines, 9a810ecc7ccc; Open Code
// Review post_review.py build_new_line_positions:693-727, b4f617a60f22).
func diffLine(diff string, line int, oldSide bool) (oldLine, newLine int, ok bool) {
	var atOld, atNew, leftOld, leftNew int

	for text := range strings.SplitSeq(diff, "\n") {
		if leftOld <= 0 && leftNew <= 0 {
			m := hunkHeader.FindStringSubmatch(text)
			if m == nil {
				continue
			}

			atOld, leftOld = number(m[1]), length(m[2])
			atNew, leftNew = number(m[3]), length(m[4])

			continue
		}

		switch {
		case strings.HasPrefix(text, `\`):
		case strings.HasPrefix(text, "+"):
			if !oldSide && atNew == line {
				return 0, atNew, true
			}

			atNew++
			leftNew--
		case strings.HasPrefix(text, "-"):
			if oldSide && atOld == line {
				return atOld, 0, true
			}

			atOld++
			leftOld--
		default:
			if (oldSide && atOld == line) || (!oldSide && atNew == line) {
				return atOld, atNew, true
			}

			atOld++
			atNew++
			leftOld--
			leftNew--
		}
	}

	return 0, 0, false
}

func number(digits string) int {
	n, err := strconv.Atoi(digits)
	if err != nil {
		return 0
	}

	return n
}

// length is a hunk's count of lines, 1 when its header leaves it out.
func length(digits string) int {
	if digits == "" {
		return 1
	}

	return number(digits)
}
