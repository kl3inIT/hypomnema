package orchestration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/secretmask"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

const (
	noteRepoURL = "https://gitlab.company.example/data/platform"
	noteMR      = noteRepoURL + "/-/merge_requests/49"
	noteBearer  = "made-up"
	noteAuthor  = 7
)

type gitLabNote struct {
	ID         int64          `json:"id"`
	Body       string         `json:"body"`
	System     bool           `json:"system"`
	Author     map[string]int `json:"author"`
	Resolvable bool           `json:"resolvable"`
	Resolved   bool           `json:"resolved"`
}

// noteGitLab answers GitLab's API for one merge request, through the same client code production uses.
type noteGitLab struct {
	t           *testing.T
	state, head string
	notes       []gitLabNote
	posts, puts int
	reads       int
	// status answers every note write with it, before anything is written.
	status int
	// loseAnswer fails the next POST after the note was made.
	loseAnswer bool
	// onRead and onList run once, as the merge request is read and as its notes are listed.
	onRead, onList func()
	gitLabThreads
}

func (g *noteGitLab) RoundTrip(r *http.Request) (*http.Response, error) {
	assert.Equal(g.t, "gitlab.company.example", r.URL.Host)
	assert.Equal(g.t, "Bearer "+noteBearer, r.Header.Get("Authorization"))

	answer := func(status int, body any) (*http.Response, error) {
		raw, err := json.Marshal(body)
		require.NoError(g.t, err)

		return &http.Response{StatusCode: status, Header: http.Header{},
			Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
	}

	const mr = "/api/v4/projects/data%2Fplatform/merge_requests/49"

	var sent gitLabSent
	if r.Body != nil {
		require.NoError(g.t, json.NewDecoder(r.Body).Decode(&sent))
	}

	path := r.URL.EscapedPath()

	if rest, ok := strings.CutPrefix(path, mr); ok {
		if status, body, ok := g.threadCall(r.Method, rest, r.URL.Query(), sent); ok {
			if status == 0 {
				return nil, errors.New("connection reset by peer")
			}

			return answer(status, body)
		}
	}

	switch {
	case r.Method == http.MethodGet && path == "/api/v4/user":
		return answer(http.StatusOK, map[string]any{"id": noteAuthor, "bot": g.bot})
	case r.Method == http.MethodGet && path == "/api/v4/version":
		if g.version == "" {
			return answer(http.StatusForbidden, map[string]string{"message": "no"})
		}

		return answer(http.StatusOK, map[string]string{"version": g.version})
	case r.Method == http.MethodGet && path == mr:
		g.reads++
		runOnce(&g.onRead)

		return answer(http.StatusOK, map[string]any{"iid": 49, "state": g.state, "sha": g.head, "source_branch": "f"})
	case r.Method == http.MethodGet && path == mr+"/notes":
		runOnce(&g.onList)

		page, err := strconv.Atoi(r.URL.Query().Get("page"))
		require.NoError(g.t, err)

		from := min((page-1)*100, len(g.notes))

		return answer(http.StatusOK, append([]gitLabNote{}, g.notes[from:min(from+100, len(g.notes))]...))
	case g.status != 0:
		return answer(g.status, map[string]string{"message": "no"})
	case r.Method == http.MethodPost && path == mr+"/notes":
		g.posts++
		g.add(noteAuthor, strings.TrimSpace(sent.Body))

		if g.loseAnswer {
			g.loseAnswer = false

			return nil, errors.New("connection reset by peer")
		}

		return answer(http.StatusCreated, g.notes[len(g.notes)-1])
	case r.Method == http.MethodPut:
		for i := range g.notes {
			if path == fmt.Sprintf("%s/notes/%d", mr, g.notes[i].ID) {
				g.puts++
				g.notes[i].Body = strings.TrimSpace(sent.Body)

				return answer(http.StatusOK, g.notes[i])
			}
		}
	}

	return answer(http.StatusNotFound, map[string]string{"message": "404"})
}

func runOnce(f *func()) {
	if run := *f; run != nil {
		*f = nil

		run()
	}
}

func (g *noteGitLab) add(author int, body string) {
	g.notes = append(g.notes, gitLabNote{ID: int64(len(g.notes) + 1), Body: body, Author: map[string]int{"id": author}})
}

func (g *noteGitLab) host() ReviewStatusHost {
	client := &http.Client{Transport: g}

	return ReviewStatusHost{
		Read: func(ctx context.Context, k githost.Kind, r githost.Request) (githost.RequestState, error) {
			return githost.ReadRequest(ctx, client, k, r, noteBearer)
		},
		Post: func(context.Context, ReviewStatus) error {
			g.t.Error("no commit status is posted")

			return nil
		},
		Note: func(ctx context.Context, n githost.ReviewNote) error {
			return githost.KeepReviewNote(ctx, client, n, noteBearer)
		},
	}
}

func noteWorld(t *testing.T, on bool) (*world, *noteGitLab) {
	t.Helper()

	w := newWorld(t)
	_, err := w.s.AddGitHost(t.Context(), "gitlab.company.example", githost.GitLab)
	require.NoError(t, err)

	repo, err := w.s.AddRepo(t.Context(), "platform", noteRepoURL, "", "", "", "", nil, nil, nil)
	require.NoError(t, err)
	require.False(t, repo.GitLabReviewComments, "the switch is off by default")
	require.False(t, repo.ReviewStatus)

	if on {
		w.switchNotes(true)
	}

	return w, &noteGitLab{t: t, state: "opened", head: statusHead}
}

func (w *world) switchNotes(on bool) {
	w.t.Helper()

	repo, err := w.s.AddRepo(w.t.Context(), "platform", noteRepoURL, "", "", "", "", nil, nil, new(on))
	require.NoError(w.t, err)
	require.Equal(w.t, on, repo.GitLabReviewComments)
}

// reviewMR finishes a new review of the merge request at head with verdict and the rest of its result.
func (w *world) reviewMR(ref, verdict, head, rest string) Task {
	w.t.Helper()
	w.advance(time.Minute)

	task := w.tasks(NewTask{Ref: ref, Profile: "reviewer", Spec: "Review merge request: " + noteMR + "\nHead: " + head})[0]
	finishReview(w, task.ID, "Verdict: "+verdict+"\nHead: "+head+"\nEvidence: test-verified\n\n"+rest, nil)

	return task
}

func (w *world) noteOutcome(head string) (outcome, failure string) {
	w.t.Helper()
	require.NoError(w.t, w.db.QueryRowContext(w.t.Context(),
		`SELECT coalesce(outcome, ''), error FROM gitlab_review_notes WHERE head_sha = ?`, head).Scan(&outcome, &failure))

	return outcome, failure
}

func (w *world) findingIDs() []string {
	w.t.Helper()

	l, err := openFindings(w.t.Context(), w.s.read(), noteMR)
	require.NoError(w.t, err)

	var out []string
	for _, f := range l.findings {
		out = append(out, f.ID)
	}

	return out
}

// Scenario: with the switch off nothing is asked of GitLab, and turning it on later never posts that verdict.
func TestAGitLabVerdictRecordedWithTheSwitchOffIsNeverPosted(t *testing.T) {
	t.Parallel()

	w, g := noteWorld(t, false)
	w.reviewMR("one", "correct", statusHead, "")
	require.NoError(t, w.s.PostGitLabNotes(t.Context(), g.host()))

	w.switchNotes(true)
	require.NoError(t, w.s.PostGitLabNotes(t.Context(), g.host()))
	assert.Zero(t, g.reads)
	assert.Empty(t, g.notes)
}

// Scenario: the review status is off and the switch is on. The first verdict makes one note, in plain words, with
// every open finding by priority; the next edits it, saying what was fixed and keeping what is still open.
func TestAGitLabReviewKeepsOneNoteEditedInPlace(t *testing.T) {
	t.Parallel()

	w, g := noteWorld(t, true)
	first := w.reviewMR("one", "incorrect", statusHead, "## Execution\n\n- `go test ./...` failed: secret log\n\n"+
		"## Findings\n\n- P3: `web/a.ts:9` a typo.\n- **P1** `internal/load.go:42` a retry drops the row.\n"+
		"- P1 evidence missing: no test shows the fix.\n\n## Follow-ups\n\n- P2 `internal/load.go:50` slow on big files.")
	require.NoError(t, w.s.PostReviewStatuses(t.Context(), g.host()))
	require.NoError(t, w.s.PostGitLabNotes(t.Context(), g.host()))
	require.NoError(t, w.s.PostGitLabNotes(t.Context(), g.host()))

	require.Len(t, g.notes, 1)
	assert.Equal(t, 1, g.posts)
	assert.Equal(t, 0, g.puts)
	assert.Equal(t, strings.TrimSpace(`<!-- hypomnema-review -->
**Automated review** of `+"`"+short(statusHead)+"`"+`

Problems found that should be fixed.

**Open findings (4)**

*P1 · serious*

- `+"`internal/load.go:42`: **P1** `internal/load.go:42`"+` a retry drops the row.
- (no line given) P1 evidence missing: no test shows the fix.

*P2 · fix eventually*

- `+"`internal/load.go:50`: P2 `internal/load.go:50`"+` slow on big files.

*P3 · nice to have*

- `+"`web/a.ts:9`: P3: `web/a.ts:9`"+` a typo.

---

This note is written automatically and updated after each new review.`), g.notes[0].Body)
	assert.NotContains(t, g.notes[0].Body, first.ID)

	ids := w.findingIDs()
	require.Len(t, ids, 3)

	g.head = statusNewHead
	w.reviewMR("two", "correct", statusNewHead, "## Earlier findings\n\n- `"+ids[0]+"`: withdrawn: it is a name\n- `"+
		ids[1]+"`: fixed "+statusNewHead+"\n- `"+ids[2]+"`: open\n\n## Findings\n\nNone.")
	require.NoError(t, w.s.PostGitLabNotes(t.Context(), g.host()))

	require.Len(t, g.notes, 1, "the note is edited, not made again")
	assert.Equal(t, 1, g.puts)

	body := g.notes[0].Body
	assert.Contains(t, body, "`"+short(statusNewHead)+"`\n\nNo serious problems found.\n\n**Open findings (1)**")
	assert.Contains(t, body, "slow on big files")
	assert.Contains(t, body, "not tracked whether fixed (1)**\n\n- P1 evidence missing: no test shows the fix.")
	assert.Contains(t, body, "**Fixed since (1)**\n\n- `internal/load.go:42` in `"+short(statusNewHead)+"`: ")
	assert.Contains(t, body, "**Withdrawn (1)**\n\n- `web/a.ts:9`: it is a name")
	assert.NotContains(t, body, "None.")
}

// Scenario: a review that lists no finding still says what happened, without its commands and their output.
func TestAGitLabReviewWithoutFindingsSaysWhatHappened(t *testing.T) {
	t.Parallel()

	for _, c := range []struct{ name, verdict, rest, want, not string }{
		{"blocked", "blocked", "The test database would not start.\n\n## Execution\n\n- `make up`: exit 1",
			"The review could not be completed, so this version has not been fully checked.\n\n" +
				"The review said: The test database would not start.", "make up"},
		{"blocked with only commands", "blocked", "Execution: `make up` exit 1\n\n## Execution\n\n- `make up`: exit 1",
			"has not been fully checked.\n\n---", "make up"},
		{"incorrect in prose", "incorrect", "The retry loses rows when the file is empty.\n\n- `go test`: exit 1",
			"listed no separate findings.\n\nThe review said: The retry loses rows when the file is empty.", "go test"},
		{"a paragraph under findings", "incorrect", "## Findings\n\n**P1** `a.go:3` loses rows.\n\n## Execution\n\n- x",
			"*P1 · serious*\n\n- (no line given) **P1** `a.go:3` loses rows.", "listed no separate"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			w, g := noteWorld(t, true)
			w.reviewMR("one", c.verdict, statusHead, c.rest)
			require.NoError(t, w.s.PostGitLabNotes(t.Context(), g.host()))
			require.Len(t, g.notes, 1)
			assert.Contains(t, g.notes[0].Body, c.want)
			assert.NotContains(t, g.notes[0].Body, c.not)
		})
	}
}

// Scenario: others' notes, even with our marker, and the token owner's own words are left alone, also past the first
// page of notes.
func TestAGitLabNoteOfAnotherAuthorIsLeftAlone(t *testing.T) {
	t.Parallel()

	w, g := noteWorld(t, true)
	g.add(8, ReviewSummaryMarker+"\ncopied")
	g.add(9, ReviewSummaryMarker+"\ncopied too")
	g.add(noteAuthor, "I saw "+ReviewSummaryMarker+" in a note")

	for range 110 {
		g.add(8, "talk")
	}

	before := append([]gitLabNote{}, g.notes...)

	w.reviewMR("one", "correct", statusHead, "")
	require.NoError(t, w.s.PostGitLabNotes(t.Context(), g.host()))

	g.head = statusNewHead
	w.reviewMR("two", "correct", statusNewHead, "")
	require.NoError(t, w.s.PostGitLabNotes(t.Context(), g.host()))

	require.Len(t, g.notes, len(before)+1)
	assert.Equal(t, before, g.notes[:len(before)])
	assert.Equal(t, 1, g.posts)
	assert.Equal(t, 1, g.puts)
}

// Scenario: GitLab fails, the control plane restarts, and a POST's answer is lost after the note was made: one note.
func TestAGitLabNoteIsPostedOnceAcrossFailuresAndARestart(t *testing.T) {
	t.Parallel()

	w, g := noteWorld(t, true)
	w.reviewMR("one", "correct", statusHead, "")

	g.status = http.StatusBadGateway
	require.ErrorContains(t, w.s.PostGitLabNotes(t.Context(), g.host()), "HTTP 502")

	outcome, failure := w.noteOutcome(statusHead)
	assert.Empty(t, outcome)
	assert.Contains(t, failure, "HTTP 502")

	g.status, g.loseAnswer = 0, true
	require.Error(t, w.s.PostGitLabNotes(t.Context(), g.host()))
	require.Len(t, g.notes, 1)

	restarted := New(w.db, w.clock, func(p string) string { return p + "_after" })
	require.NoError(t, restarted.PostGitLabNotes(t.Context(), g.host()))
	require.NoError(t, restarted.PostGitLabNotes(t.Context(), g.host()))
	assert.Len(t, g.notes, 1)
	assert.Equal(t, 1, g.posts)
	assert.Zero(t, g.puts, "a note that already says it is not edited")

	outcome, _ = w.noteOutcome(statusHead)
	assert.Equal(t, notePosted, outcome)
}

// Scenario: each end of a queued note writes nothing and keeps its reason.
func TestAGitLabNoteThatNoLongerAppliesEndsWithItsReason(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name, outcome string
		change        func(w *world, g *noteGitLab)
	}{
		{"merged", noteClosed, func(_ *world, g *noteGitLab) { g.state = "merged" }},
		{"closed", noteClosed, func(_ *world, g *noteGitLab) { g.state = "closed" }},
		{"a new push", noteMoved, func(_ *world, g *noteGitLab) { g.head = statusNewHead }},
		{"off", noteSwitchedOff, func(w *world, _ *noteGitLab) { w.switchNotes(false) }},
		{"off and on again", noteSwitchedOff, func(w *world, _ *noteGitLab) {
			w.switchNotes(false)
			w.switchNotes(true)
		}},
		{"off while it is read", noteSwitchedOff, func(w *world, g *noteGitLab) {
			g.onRead = func() { w.switchNotes(false) }
		}},
		{"forgotten", noteSwitchedOff, func(w *world, _ *noteGitLab) {
			require.NoError(w.t, w.s.RemoveRepo(w.t.Context(), "platform"))
		}},
		{"another name with it off", noteSwitchedOff, func(w *world, _ *noteGitLab) {
			_, err := w.s.AddRepo(w.t.Context(), "alias",
				"https://gitlab.company.example/Data/Platform", "", "", "", "", nil, nil, nil)
			require.NoError(w.t, err)
		}},
		{"a day of failures", noteExpired, func(w *world, _ *noteGitLab) { w.advance(25 * time.Hour) }},
		{"refused", noteRefused, func(_ *world, g *noteGitLab) { g.status = http.StatusForbidden }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			w, g := noteWorld(t, true)
			w.reviewMR("one", "correct", statusHead, "")
			c.change(w, g)

			err := w.s.PostGitLabNotes(t.Context(), g.host())
			if c.outcome == noteRefused {
				require.ErrorIs(t, err, githost.ErrNoteRefused)
			} else {
				require.NoError(t, err)
			}

			outcome, _ := w.noteOutcome(statusHead)
			assert.Equal(t, c.outcome, outcome)
			assert.Empty(t, g.notes)

			reads := g.reads
			require.NoError(t, w.s.PostGitLabNotes(t.Context(), g.host()))
			assert.Equal(t, reads, g.reads, "it is not tried again")
		})
	}
}

// Scenario: a verdict that stops applying while GitLab is asked, before the note is written, is not published: the
// switch goes off, or off and on again, or a newer verdict on the same head takes its place and is posted next.
func TestAGitLabVerdictEndedWhileGitLabIsAskedIsNotPublished(t *testing.T) {
	t.Parallel()

	for _, during := range []struct {
		name string
		set  func(g *noteGitLab, f func())
	}{
		{"the merge request is read", func(g *noteGitLab, f func()) { g.onRead = f }},
		{"the notes are listed", func(g *noteGitLab, f func()) { g.onList = f }},
	} {
		for _, c := range []struct {
			name    string
			outcome string
			change  func(w *world)
		}{
			{"off", noteSwitchedOff, func(w *world) { w.switchNotes(false) }},
			{"off and on again", noteSwitchedOff, func(w *world) {
				w.switchNotes(false)
				w.switchNotes(true)
			}},
			{"a newer verdict", "", func(w *world) { w.reviewMR("two", "correct", statusHead, "") }},
		} {
			t.Run(c.name+" while "+during.name, func(t *testing.T) {
				t.Parallel()

				w, g := noteWorld(t, true)
				w.reviewMR("one", "blocked", statusHead, "No database.")
				during.set(g, func() { c.change(w) })

				require.NoError(t, w.s.PostGitLabNotes(t.Context(), g.host()))
				assert.Empty(t, g.notes)

				outcome, _ := w.noteOutcome(statusHead)
				assert.Equal(t, c.outcome, outcome)

				require.NoError(t, w.s.PostGitLabNotes(t.Context(), g.host()))

				if c.outcome != "" {
					assert.Empty(t, g.notes)

					return
				}

				require.Len(t, g.notes, 1)
				assert.Contains(t, g.notes[0].Body, noteCorrect)
			})
		}
	}
}

// Scenario: a review writes only on the merge request its Task was given. One given another, or none, posts nothing
// where its result says, and findings recorded there before issue #2932 stay out of that merge request's own note.
func TestAGitLabReviewWritesOnlyOnTheMergeRequestItWasGiven(t *testing.T) {
	t.Parallel()

	for _, c := range []struct{ name, spec string }{
		{"another", "Review pull request: https://github.com/owner/repo/pull/48\nHead: " + statusHead},
		{"none", "Review the change to the loader."},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			w, g := noteWorld(t, true)
			stray := w.tasks(NewTask{Ref: "stray", Profile: "reviewer", Spec: c.spec})[0]
			result := "Review pull request: " + noteMR + "\nVerdict: incorrect\nHead: " + statusHead +
				"\n\n## Findings\n\n- P1 `a.go:1` of another change."
			finishReview(w, stray.ID, result, nil)
			require.NoError(t, w.s.PostGitLabNotes(t.Context(), g.host()))
			assert.Zero(t, g.reads)
			assert.Empty(t, g.notes)

			require.NoError(t, w.s.write(t.Context(), func(q *store.Queries, now int64) error {
				return recordFindings(t.Context(), q, now, stray.ID, noteMR, statusHead, result)
			}))

			g.head = statusNewHead
			w.reviewMR("own", "correct", statusNewHead, "")
			require.NoError(t, w.s.PostGitLabNotes(t.Context(), g.host()))
			require.Len(t, g.notes, 1)
			assert.Contains(t, g.notes[0].Body, noteCorrect)
			assert.NotContains(t, g.notes[0].Body, "of another change")
		})
	}
}

// Scenario: the newest verdict on a head is the one posted, and a late verdict on an older head takes nothing from it.
func TestTheNewestGitLabVerdictOfTheHeadWins(t *testing.T) {
	t.Parallel()

	w, g := noteWorld(t, true)
	g.head = statusNewHead
	w.reviewMR("one", "blocked", statusNewHead, "No database.")
	w.reviewMR("two", "correct", statusNewHead, "")
	w.reviewMR("late", "incorrect", statusHead, "## Findings\n\n- P1 `a.go:1` old.")
	require.NoError(t, w.s.PostGitLabNotes(t.Context(), g.host()))

	require.Len(t, g.notes, 1)
	assert.Contains(t, g.notes[0].Body, "No serious problems found.")
	assert.NotContains(t, g.notes[0].Body, "No database")

	outcome, _ := w.noteOutcome(statusHead)
	assert.Equal(t, noteMoved, outcome)
}

// Scenario: a secret an agent read is hidden in the note, even one registered only after the result was kept.
func TestASecretIsMaskedInAGitLabNote(t *testing.T) {
	t.Parallel()

	w, g := noteWorld(t, true)
	mask := secretmask.New()
	WithSecretMask(mask)(w.s)
	mask.Add("made-up-first")

	w.reviewMR("one", "incorrect", statusHead, "## Findings\n\n- P1 `a.go:1` prints made-up-first and made-up-later.\n"+
		"- P1 logs made-up-later "+strings.Repeat("x", maxGitLabFindingBytes-14)+"made-up-later")
	mask.Add("made-up-later")
	require.NoError(t, w.s.PostGitLabNotes(t.Context(), g.host()))
	require.Len(t, g.notes, 1)
	assert.Contains(t, g.notes[0].Body, "prints *** and ***.")
	assert.NotContains(t, g.notes[0].Body, "made-up")
}

// Scenario: a review with very many findings says how many it left out, the least important ones.
func TestALongGitLabNoteCountsWhatItLeavesOut(t *testing.T) {
	t.Parallel()

	w, g := noteWorld(t, true)

	var rest strings.Builder
	rest.WriteString("## Findings\n\n")

	for i := range 60 {
		fmt.Fprintf(&rest, "- P%d `a.go:%d` %s\n", 3-i%3, i+1, strings.Repeat("long ", 400))
	}

	w.reviewMR("one", "incorrect", statusHead, rest.String())
	require.NoError(t, w.s.PostGitLabNotes(t.Context(), g.host()))
	require.Len(t, g.notes, 1)

	body := g.notes[0].Body
	assert.Less(t, len(body), maxGitLabNoteBytes+1000)
	assert.Contains(t, body, "**Open findings (60)**")
	assert.Regexp(t, `P3 · nice to have\*\n\n- 20 more not shown here\.`, body)
	assert.Contains(t, body, noteFooter)
}

// Scenario: the switch does nothing on GitHub: a verdict there queues no note and is posted as before.
func TestTheGitLabSwitchChangesNothingOnGitHub(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	_, err := w.s.AddRepo(t.Context(), "repo", "owner/repo", "", "", "", "", nil, nil, new(true))
	require.NoError(t, err)

	review := w.tasks(NewTask{Ref: "review", Profile: "reviewer", Spec: reviewSpec + "\nHead: " + statusHead})[0]
	finishReview(w, review.ID, "Verdict: correct\nHead: "+statusHead, nil)

	var reviews []ReviewComments

	h := &statusHost{state: githost.RequestState{Status: githost.RequestOpen, Head: statusHead}}
	host := h.host()
	host.Review = func(_ context.Context, c ReviewComments) error {
		reviews = append(reviews, c)

		return nil
	}
	host.Note = func(context.Context, githost.ReviewNote) error {
		t.Error("no note on GitHub")

		return nil
	}

	require.NoError(t, w.s.PostGitLabNotes(t.Context(), host))
	require.NoError(t, w.s.PostReviewStatuses(t.Context(), host))
	assert.Len(t, h.posted, 1)
	assert.Len(t, reviews, 1)
}

func TestNoteTextNeutralizesWhatGitLabActsOn(t *testing.T) {
	t.Parallel()

	const z = zeroWidthSpace

	for _, c := range []struct{ name, in, want string }{
		{"mention", "ask @dat, (@all) and _@team/data_", "ask @" + z + "dat, (@" + z + "all) and _@" + z + "team/data_"},
		{"entity mention", "&#64;all &commat;all", "&amp;#64;all &amp;commat;all"},
		{"mention split by a tag", "@<b></b>all", "@" + z + "&lt;b>&lt;/b>all"},
		{"code span kept", "use `@Override` and `a | b <T>`", "use `@Override` and `a | b <T>`"},
		{"longer code span", "``a ` @b``", "``a ` @b``"},
		{"unpaired backtick", "a ` b\n`@all`", "a \\` b\n  `@all`"},
		{"span over two lines", "a `b\n@all` c", "a \\`b\n  @" + z + "all\\` c"},
		{"escaped backtick", "\\`@all\\`", "\\`@" + z + "all\\`"},
		{"table splitting a span", "`a | @all` |\n-|-", "`a | @all` \\|\n  -\\|-"},
		{"quick action", "/close", `\/close`},
		{"quick action on a later line", "text\n/merge", "text\n  \\/merge"},
		{"after a bare return", "text\r/merge", "text\n  \\/merge"},
		{"in lists and quotes", "x\n- /close\n> /close\n1. > /close\n- [ ] /close",
			"x\n  - \\/close\n  > \\/close\n  1. > \\/close\n  - [ ] \\/close"},
		{"path inside a line", "see a/b and /tmp", "see a/b and /tmp"},
		{"forged marker", ReviewSummaryMarker + " x", "&lt;!-- hypomnema-review --> x"},
		{"forged marker in code", "`" + ReviewSummaryMarker + "`", "`<" + z + "!-- hypomnema-review -->`"},
		{"fence kept", "x\n```go\na := b // @all\n/close\n```\n/close",
			"x\n  ```go\n  a := b // @all\n  /close\n  ```\n  \\/close"},
		{"fence left open", "x\n~~~\n<!-- a\n@all", "x\n  ~~~\n  <" + z + "!-- a\n  @all\n  ~~~"},
		{"not a fence", "x\n```a`b\n@all", "x\n  \\`\\`\\`a\\`b\n  @" + z + "all"},
		{"ids of ours", "Task tsk_4hw72w7mffenalre46btruwnxa ran run_tests", "(internal id) ran run_tests"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, c.want, noteText(strings.Clone, c.in, 1000, "  "))
		})
	}

	assert.Equal(t, "a \\`b @"+z+"all…", noteText(strings.Clone, "a `b @all` c", 9, ""),
		"a cut that takes a span's end leaves no live mention")
	assert.Equal(t, "é…", noteText(strings.Clone, "ééé", 3, ""))
}
