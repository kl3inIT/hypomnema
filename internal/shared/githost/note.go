package githost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// ErrNoteRefused says GitLab will not take the note however often it is asked: the token may not write it, the merge
// request is gone or the note is not valid.
var ErrNoteRefused = errors.New("the note was refused")

// maxNotePages bounds the pages read of each of a merge request's lists, 100 a page.
const maxNotePages = 30

// maxNoteAnswerBytes bounds one answer: a page of 100 threads, or every diff of a version.
const maxNoteAnswerBytes = 16 << 20

// ReviewNote is what a review keeps on a merge request of a GitLab host (issue #2930): one plain note, and a thread
// for each finding of Open.
type ReviewNote struct {
	Request Request
	// Marker starts the note, by which it is found again.
	Marker string
	// Open are the findings that hold one thread each, and Closed those whose thread is replied to and resolved.
	Open   []ReviewThread
	Closed []ClosedThread
	// Text is the note, starting with Marker, given the threads there are by their finding's marker.
	Text func(threads map[string]ThreadNote) (string, error)
	// Due is asked before each write others can see; its error stops everything after it.
	Due func(context.Context) error
	// Ended says that the review no longer applies: only the drafts a stopped attempt left are deleted.
	Ended bool
}

// ReviewThread is a finding at Line of Path, as the merge request was at Head. Body starts with Marker.
type ReviewThread struct {
	Marker, Body string
	Head, Path   string
	Line         int
}

// ClosedThread is a finding that is no longer open. Reply starts with ReplyMarker, so it is not said twice.
type ClosedThread struct {
	Marker, ReplyMarker, Reply string
}

// ThreadNote is a finding's thread: its first note, and whether it is resolved.
type ThreadNote struct {
	ID       int64
	Resolved bool
}

type gitlabNote struct {
	ID     int64  `json:"id"`
	Body   string `json:"body"`
	System bool   `json:"system"`
	Author struct {
		ID int64 `json:"id"`
	} `json:"author"`
	Resolved bool `json:"resolved"`
}

// noteClient writes on one merge request as the user me, whose token it holds.
type noteClient struct {
	client     *http.Client
	host       string
	api, token string
	me         int64
	// bot says that the account is an access token's or a service account: no person writes drafts in it.
	bot bool
}

// KeepReviewNote opens the threads that are missing, writes the note, and closes the threads whose finding is closed,
// in that order, so that the note names the threads there are. It reads everything anew each time and
// writes only what is missing, so a retry after a stop or a lost answer at any step ends the same. As PostStatus, an
// error says only the host's status.
func KeepReviewNote(ctx context.Context, client *http.Client, n ReviewNote, token string) error {
	if token == "" {
		return fmt.Errorf("writing a note on %s: there is no token", n.Request.Repo.Host)
	}

	var me struct {
		ID  int64 `json:"id"`
		Bot bool  `json:"bot"`
	}

	host := (&url.URL{Scheme: "https", Host: n.Request.Repo.Host, Path: "/api/v4"}).String()
	if err := noteCall(ctx, client, http.MethodGet, host+"/user", token, nil, &me); err != nil {
		return fmt.Errorf("reading whose token writes the note: %w", err)
	}

	if me.ID == 0 {
		return fmt.Errorf("%s did not say whose token writes the note", n.Request.Repo.Host)
	}

	c := &noteClient{client: client, host: host, token: token, me: me.ID, bot: me.Bot,
		api: gitlabURL(n.Request.Repo, "/merge_requests/"+strconv.Itoa(n.Request.Number))}

	if n.Ended {
		return c.dropDrafts(ctx, n)
	}

	var (
		threads []ownThread
		err     error
	)

	if len(n.Open)+len(n.Closed) > 0 {
		if threads, err = c.openThreads(ctx, n); err != nil {
			return err
		}
	}

	if err := c.keepNote(ctx, n, threads); err != nil {
		return err
	}

	return c.closeThreads(ctx, n, threads)
}

// keepNote edits the oldest note that the token's own user wrote and that starts with the marker, or makes it. Open
// Code Review finds its sticky note by a marker and does not post when it cannot list the notes
// (examples/gitlab_ci/post_review.py:1332-1377, b4f617a60f22); pr-agent also skips the notes of another author
// (pr_agent/git_providers/gitlab_provider.py:1202-1221, b35091629675). A note that already says it is not edited, so
// a retry after a lost answer changes nothing.
func (c *noteClient) keepNote(ctx context.Context, n ReviewNote, threads []ownThread) error {
	there := map[string]ThreadNote{}

	for _, t := range threads {
		if _, ok := there[t.marker]; !ok {
			there[t.marker] = ThreadNote{ID: t.Notes[0].ID, Resolved: t.Notes[0].Resolved}
		}
	}

	body, err := n.Text(there)
	if err != nil {
		return err
	}

	if !strings.HasPrefix(body, n.Marker) {
		return errors.New("a note starts with its marker")
	}

	own, err := c.ownNote(ctx, n.Marker)
	if err != nil {
		return err
	}

	if own != nil && strings.TrimSpace(own.Body) == strings.TrimSpace(body) {
		return nil
	}

	if err := n.Due(ctx); err != nil {
		return err
	}

	sent := map[string]string{"body": body}

	if own == nil {
		if err := c.do(ctx, http.MethodPost, "/notes", sent, nil); err != nil {
			return fmt.Errorf("writing the note: %w", err)
		}

		return nil
	}

	if err := c.do(ctx, http.MethodPut, "/notes/"+strconv.FormatInt(own.ID, 10), sent, nil); err != nil {
		return fmt.Errorf("editing the note: %w", err)
	}

	return nil
}

func (c *noteClient) ownNote(ctx context.Context, marker string) (*gitlabNote, error) {
	for page := 1; page <= maxNotePages; page++ {
		var found []gitlabNote

		list := "/notes?order_by=created_at&sort=asc&per_page=100&page=" + strconv.Itoa(page)
		if err := c.do(ctx, http.MethodGet, list, nil, &found); err != nil {
			return nil, fmt.Errorf("reading the merge request's notes: %w", err)
		}

		for i, n := range found {
			if c.wrote(n, marker) {
				return &found[i], nil
			}
		}

		if len(found) < 100 {
			return nil, nil //nolint:nilnil // none of ours is not an error
		}
	}

	// Posting now could make a second note.
	return nil, fmt.Errorf("%w: the merge request has more notes than are read to find ours", ErrNoteRefused)
}

// wrote reports whether n is a note of the token's own user that starts with marker.
func (c *noteClient) wrote(n gitlabNote, marker string) bool {
	return !n.System && n.Author.ID == c.me && strings.HasPrefix(n.Body, marker)
}

func (c *noteClient) do(ctx context.Context, method, path string, body, out any) error {
	return noteCall(ctx, c.client, method, c.api+path, c.token, body, out)
}

// hostStatusError is a status that says a call failed.
type hostStatusError int

func (e hostStatusError) Error() string { return fmt.Sprintf("the host answered HTTP %d", int(e)) }

func answered(err error, status int) bool {
	var got hostStatusError

	return errors.As(err, &got) && int(got) == status
}

func noteCall(ctx context.Context, client *http.Client, method, endpoint, token string, body, out any) error {
	status, answer, err := callUpTo(ctx, client, method, endpoint, token, body, maxNoteAnswerBytes)
	if err != nil {
		return err
	}

	want := http.StatusOK
	if method == http.MethodPost {
		want = http.StatusCreated
	}

	switch status {
	case want:
	case http.StatusNoContent:
		return nil
	case http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusUnprocessableEntity:
		// A note deleted between the list and the edit is a 404 too, and is written anew on the next pass.
		if method == http.MethodPut && status == http.StatusNotFound {
			return hostStatusError(status)
		}

		return fmt.Errorf("%w: %w", ErrNoteRefused, hostStatusError(status))
	default:
		return hostStatusError(status)
	}

	if out == nil {
		return nil
	}

	if err := json.Unmarshal(answer, out); err != nil {
		return fmt.Errorf("reading the host's answer: %w", err)
	}

	return nil
}
