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

// maxNotePages bounds the pages of a merge request's notes read to find our own, 100 a page.
const maxNotePages = 30

type gitlabNote struct {
	ID     int64  `json:"id"`
	Body   string `json:"body"`
	System bool   `json:"system"`
	Author struct {
		ID int64 `json:"id"`
	} `json:"author"`
}

// KeepNote keeps one plain note on merge request r of a GitLab host (issue #2930): it edits the oldest note that
// token's own user wrote and that starts with marker, or makes it. Open Code Review finds its sticky note by a marker
// and does not post when it cannot list the notes (examples/gitlab_ci/post_review.py:1332-1377, b4f617a60f22);
// pr-agent also skips the notes of another author (pr_agent/git_providers/gitlab_provider.py:1202-1221,
// b35091629675). A note that already says body is not edited, so a retry after a lost answer changes nothing.
// due is asked once everything is read, right before the write, and its error stops it. As PostStatus, an error says
// only the host's status.
func KeepNote(ctx context.Context, client *http.Client, r Request, marker, body, token string,
	due func(context.Context) error,
) error {
	if token == "" {
		return fmt.Errorf("writing a note on %s: there is no token", r.Repo.Host)
	}

	if !strings.HasPrefix(body, marker) {
		return errors.New("a note starts with its marker")
	}

	var me struct {
		ID int64 `json:"id"`
	}

	user := (&url.URL{Scheme: "https", Host: r.Repo.Host, Path: "/api/v4/user"}).String()
	if err := noteCall(ctx, client, http.MethodGet, user, token, nil, &me); err != nil {
		return fmt.Errorf("reading whose token writes the note: %w", err)
	}

	if me.ID == 0 {
		return fmt.Errorf("%s did not say whose token writes the note", r.Repo.Host)
	}

	notes := gitlabURL(r.Repo, "/merge_requests/"+strconv.Itoa(r.Number)+"/notes")

	own, err := ownNote(ctx, client, notes, marker, me.ID, token)
	if err != nil {
		return err
	}

	if own != nil && strings.TrimSpace(own.Body) == strings.TrimSpace(body) {
		return nil
	}

	if err := due(ctx); err != nil {
		return err
	}

	sent := map[string]string{"body": body}

	if own == nil {
		if err := noteCall(ctx, client, http.MethodPost, notes, token, sent, nil); err != nil {
			return fmt.Errorf("writing the note: %w", err)
		}

		return nil
	}

	edit := notes + "/" + strconv.FormatInt(own.ID, 10)
	if err := noteCall(ctx, client, http.MethodPut, edit, token, sent, nil); err != nil {
		return fmt.Errorf("editing the note: %w", err)
	}

	return nil
}

func ownNote(ctx context.Context, client *http.Client, notes, marker string, author int64, token string,
) (*gitlabNote, error) {
	for page := 1; page <= maxNotePages; page++ {
		var found []gitlabNote

		list := notes + "?order_by=created_at&sort=asc&per_page=100&page=" + strconv.Itoa(page)
		if err := noteCall(ctx, client, http.MethodGet, list, token, nil, &found); err != nil {
			return nil, fmt.Errorf("reading the merge request's notes: %w", err)
		}

		for i, n := range found {
			if !n.System && n.Author.ID == author && strings.HasPrefix(n.Body, marker) {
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

func noteCall(ctx context.Context, client *http.Client, method, endpoint, token string, body, out any) error {
	status, answer, err := call(ctx, client, method, endpoint, token, body)
	if err != nil {
		return err
	}

	want := http.StatusOK
	if method == http.MethodPost {
		want = http.StatusCreated
	}

	switch status {
	case want:
	case http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusUnprocessableEntity:
		// A note deleted between the list and the edit is a 404 too, and is written anew on the next pass.
		if method == http.MethodPut && status == http.StatusNotFound {
			return fmt.Errorf("the host answered HTTP %d", status)
		}

		return fmt.Errorf("%w: the host answered HTTP %d", ErrNoteRefused, status)
	default:
		return fmt.Errorf("the host answered HTTP %d", status)
	}

	if out == nil {
		return nil
	}

	if err := json.Unmarshal(answer, out); err != nil {
		return fmt.Errorf("reading the host's answer: %w", err)
	}

	return nil
}
