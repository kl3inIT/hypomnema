package orchestration

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/secretmask"
)

const (
	threadBase  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	threadStart = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// loadDiff changes internal/load.go: old line 41 is removed, new lines 41 and 42 are added, new line 43 is old line 42.
const loadDiff = "@@ -40,4 +40,5 @@ func load() {\n a\n-b\n+B\n+C\n c\n d\n"

type gitLabPosition struct {
	BaseSHA  string `json:"base_sha"`
	StartSHA string `json:"start_sha"`
	HeadSHA  string `json:"head_sha"`
	Type     string `json:"position_type"`
	OldPath  string `json:"old_path"`
	NewPath  string `json:"new_path"`
	OldLine  int    `json:"old_line"`
	NewLine  int    `json:"new_line"`
}

type gitLabSent struct {
	Body     string          `json:"body"`
	Note     string          `json:"note"`
	Position *gitLabPosition `json:"position"`
	Resolved *bool           `json:"resolved"`
	IDs      []int64         `json:"ids"`
}

type gitLabDraft struct {
	ID       int64           `json:"id"`
	Note     string          `json:"note"`
	LineCode *string         `json:"line_code"`
	Position *gitLabPosition `json:"position"`
}

type gitLabThread struct {
	ID    string       `json:"id"`
	Notes []gitLabNote `json:"notes"`
	at    *gitLabPosition
}

type gitLabFile struct {
	OldPath string `json:"old_path"`
	NewPath string `json:"new_path"`
	Renamed bool   `json:"renamed_file"`
	Deleted bool   `json:"deleted_file"`
	Diff    string `json:"diff"`
}

// gitLabThreads is the merge request's diff versions, draft notes and threads. It keeps GitLab's own rules: only the
// token's drafts are listed, a draft off the diff is made without a line_code, and before 19.7 a bulk publish ignores
// ids and publishes every draft of the account.
type gitLabThreads struct {
	files    []gitLabFile
	versions []string // heads, the newest first
	drafts   []gitLabDraft
	threads  []gitLabThread
	nextID   int64
	// version is GitLab's own, "" when the token may not read it; takesIDs is whether its bulk publish knows ids.
	version  string
	takesIDs bool
	// bot is an access token's or a service account, not a person's.
	bot bool
	// offDiff holds lines GitLab does not find in the diff although the diff shows them.
	offDiff map[int]bool
	// writes are the calls that changed something, in order: "draft", "undraft", "bulk", "publish", "reply", "resolve".
	writes []string
	// lose loses the answer of the next write of that name after it was done, and fail answers it with a status before.
	lose string
	fail map[string]int
	// before runs once, as the call of that name arrives; reads are "discussions", "discussion", "drafts", "versions".
	before map[string]func()
}

func (g *gitLabThreads) id() int64 {
	g.nextID++

	return 1000 + g.nextID
}

// threadCall answers a call about threads; status 0 is a lost answer.
func (g *gitLabThreads) threadCall(method, path string, query url.Values, sent gitLabSent) (int, any, bool) {
	part := strings.Split(strings.TrimPrefix(path, "/"), "/")
	at := func(i int) string {
		if i < len(part) {
			return part[i]
		}

		return ""
	}

	name := map[string]string{
		"GET versions": "versions", "GET discussions": "discussions", "GET draft_notes": "drafts",
		"POST draft_notes": "draft", "DELETE draft_notes": "undraft", "PUT draft_notes": "publish",
		"POST discussions": "reply", "PUT discussions": "resolve",
	}[method+" "+at(0)]

	switch {
	case name == "":
		return 0, nil, false
	case name == "discussions" && at(1) != "":
		name = "discussion"
	case at(1) == "bulk_publish":
		name = "bulk"
	}

	if f := g.before[name]; f != nil {
		delete(g.before, name)
		f()
	}

	if status := g.fail[name]; status != 0 {
		return status, map[string]string{"message": "no"}, true
	}

	if method != http.MethodGet {
		g.writes = append(g.writes, name)
	}

	status, body := g.do(name, at(1), query, sent)
	if g.lose == name {
		g.lose = ""

		return 0, nil, true
	}

	return status, body, true
}

func (g *gitLabThreads) do(name, id string, query url.Values, sent gitLabSent) (int, any) {
	page, _ := strconv.Atoi(query.Get("page"))
	page = max(page, 1)

	switch name {
	case "versions":
		if id == "" {
			out := []map[string]any{}
			for i, head := range g.versions {
				out = append(out, version(len(g.versions)-i, head))
			}

			return http.StatusOK, out[min((page-1)*100, len(out)):min(page*100, len(out))]
		}

		n, _ := strconv.Atoi(id)
		v := version(n, g.versions[len(g.versions)-n])
		v["diffs"] = g.files

		return http.StatusOK, v
	case "discussions":
		return http.StatusOK, append([]gitLabThread{},
			g.threads[min((page-1)*100, len(g.threads)):min(page*100, len(g.threads))]...)
	case "drafts":
		// GitLab does not page these.
		return http.StatusOK, append([]gitLabDraft{}, g.drafts...)
	case "draft":
		d := gitLabDraft{ID: g.id(), Note: sent.Note, Position: sent.Position}
		if sent.Position != nil && !g.offDiff[max(sent.Position.NewLine, sent.Position.OldLine)] {
			d.LineCode = new("code")
		}

		g.drafts = append(g.drafts, d)

		return http.StatusCreated, d
	case "undraft", "publish":
		i := slices.IndexFunc(g.drafts, func(d gitLabDraft) bool { return strconv.FormatInt(d.ID, 10) == id })
		if i < 0 {
			return http.StatusNotFound, nil
		}

		d := g.drafts[i]
		g.drafts = slices.Delete(g.drafts, i, i+1)

		if name == "publish" {
			g.open(d)
		}

		return http.StatusNoContent, nil
	case "bulk":
		var kept []gitLabDraft

		for _, d := range g.drafts {
			if g.takesIDs && !slices.Contains(sent.IDs, d.ID) {
				kept = append(kept, d)
			} else {
				g.open(d)
			}
		}

		g.drafts = kept

		return http.StatusNoContent, nil
	}

	i := slices.IndexFunc(g.threads, func(t gitLabThread) bool { return t.ID == id })
	if i < 0 {
		return http.StatusNotFound, nil
	}

	switch name {
	case "reply":
		g.say(i, noteAuthor, sent.Body)

		return http.StatusCreated, g.threads[i].Notes[len(g.threads[i].Notes)-1]
	case "resolve":
		g.resolve(i, *sent.Resolved)
	}

	return http.StatusOK, g.threads[i]
}

func version(id int, head string) map[string]any {
	return map[string]any{
		"id": id, "head_commit_sha": head, "base_commit_sha": threadBase, "start_commit_sha": threadStart,
	}
}

// open makes a draft a thread; GitLab makes no diff thread of a draft without a line.
func (g *gitLabThreads) open(d gitLabDraft) {
	if d.Position != nil && d.LineCode == nil {
		return
	}

	id := g.id()
	g.threads = append(g.threads, gitLabThread{ID: fmt.Sprintf("d%d", id), at: d.Position, Notes: []gitLabNote{{
		ID: id, Body: strings.TrimSpace(d.Note), Author: map[string]int{"id": noteAuthor}, Resolvable: true,
	}}})
}

func (g *gitLabThreads) say(i, author int, body string) {
	g.threads[i].Notes = append(g.threads[i].Notes, gitLabNote{
		ID: g.id(), Body: strings.TrimSpace(body), Author: map[string]int{"id": author}, Resolvable: true,
	})
}

func (g *gitLabThreads) resolve(i int, resolved bool) {
	for n := range g.threads[i].Notes {
		g.threads[i].Notes[n].Resolved = resolved
	}
}

func (g *gitLabThreads) count(write string) int {
	n := 0

	for _, w := range g.writes {
		if w == write {
			n++
		}
	}

	return n
}

// threadWorld is noteWorld with the switch on and a diff of internal/load.go at the head.
func threadWorld(t *testing.T) (*world, *noteGitLab) {
	t.Helper()

	w, g := noteWorld(t, true)
	g.versions = []string{statusHead}
	g.files = []gitLabFile{{OldPath: "internal/load.go", NewPath: "internal/load.go", Diff: loadDiff}}
	g.fail, g.before = map[string]int{}, map[string]func(){}
	g.version, g.takesIDs = "19.7.1-ee", true

	return w, g
}

func (g *noteGitLab) push() {
	g.head = statusNewHead
	g.versions = append([]string{statusNewHead}, g.versions...)
}

const loadFinding = "## Findings\n\n- P1 `internal/load.go:42` a retry drops the row.\n  The second line says why."

func (w *world) post(g *noteGitLab) error {
	w.t.Helper()

	return w.s.PostGitLabNotes(w.t.Context(), g.host())
}

// Scenario: a P0 or P1 on the diff opens one thread at its line, placed on the version reviewed, and is one short line
// in the note; one off the diff, and every P2 and P3, stay in the note with their text.
func TestASeriousGitLabFindingOpensAThreadAtItsLine(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name, place string
		files       []gitLabFile
		want        *gitLabPosition
	}{
		{"an added line", "internal/load.go:42", nil,
			&gitLabPosition{OldPath: "internal/load.go", NewPath: "internal/load.go", NewLine: 42}},
		{"an unchanged line", "internal/load.go:43", nil,
			&gitLabPosition{OldPath: "internal/load.go", NewPath: "internal/load.go", OldLine: 42, NewLine: 43}},
		{"a line of a deleted file", "internal/gone.go:2",
			[]gitLabFile{{OldPath: "internal/gone.go", NewPath: "internal/gone.go", Deleted: true,
				Diff: "@@ -1,3 +0,0 @@\n-a\n--- b\n-c\n"}},
			&gitLabPosition{OldPath: "internal/gone.go", NewPath: "internal/gone.go", OldLine: 2}},
		{"a renamed file", "internal/new.go:2",
			[]gitLabFile{{OldPath: "internal/old.go", NewPath: "internal/new.go", Renamed: true,
				Diff: "@@ -1,2 +1,3 @@\n a\n+++ b\n c\n\\ No newline at end of file\n"}},
			&gitLabPosition{OldPath: "internal/old.go", NewPath: "internal/new.go", NewLine: 2}},
		{"a removed line under a renamed file's old name", "internal/old.go:2",
			[]gitLabFile{{OldPath: "internal/old.go", NewPath: "internal/new.go", Renamed: true,
				Diff: "@@ -1,3 +1,2 @@\n a\n-b\n c\n"}},
			&gitLabPosition{OldPath: "internal/old.go", NewPath: "internal/new.go", OldLine: 2}},
		{"the second hunk", "internal/load.go:91",
			[]gitLabFile{{OldPath: "internal/load.go", NewPath: "internal/load.go",
				Diff: "@@ -1 +1,2 @@\n a\n+b\n@@ -89,2 +90,2 @@ x\n a\n-b\n+B\n"}},
			&gitLabPosition{OldPath: "internal/load.go", NewPath: "internal/load.go", NewLine: 91}},
		{"a line outside the hunks", "internal/load.go:400", nil, nil},
		{"a removed line's number in a file that still exists", "internal/load.go:2",
			[]gitLabFile{{OldPath: "internal/load.go", NewPath: "internal/load.go", Diff: "@@ -2,1 +1,0 @@\n-b\n"}}, nil},
		{"a file not in the diff", "internal/other.go:42", nil, nil},
		{"a file whose diff is left out", "internal/load.go:42",
			[]gitLabFile{{OldPath: "internal/load.go", NewPath: "internal/load.go"}}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			w, g := threadWorld(t)
			if c.files != nil {
				g.files = c.files
			}

			w.reviewMR("one", "incorrect", statusHead, "## Findings\n\n- P1 `"+c.place+"` drops the row.\n"+
				"  The second line says why.\n- P2 `internal/load.go:42` slow.\n- P3 `internal/load.go:41` a typo.")
			require.NoError(t, w.post(g))
			require.NoError(t, w.post(g))
			require.Len(t, g.notes, 1)
			assert.Empty(t, g.drafts)

			body := g.notes[0].Body
			assert.Contains(t, body, "**Open findings (3)**")
			assert.Contains(t, body, "slow.")
			assert.Contains(t, body, "a typo.")

			if c.want == nil {
				assert.Empty(t, g.threads)
				assert.Contains(t, body, "drops the row.\n  The second line says why.")

				return
			}

			c.want.BaseSHA, c.want.StartSHA, c.want.HeadSHA, c.want.Type = threadBase, threadStart, statusHead, "text"

			require.Len(t, g.threads, 1)
			assert.Equal(t, c.want, g.threads[0].at)
			assert.Equal(t, []string{"draft", "bulk"}, g.writes)

			opener := g.threads[0].Notes[0]
			assert.True(t, strings.HasPrefix(opener.Body, FindingMarker(w.findingIDs()[0])+"\n"))
			assert.Contains(t, opener.Body, "drops the row.\nThe second line says why.")
			assert.NotContains(t, opener.Body, "tsk_")
			assert.Contains(t, body, fmt.Sprintf("([thread](%s#note_%d))", noteMR, opener.ID))
			assert.NotContains(t, body, "\n  The second line")
		})
	}
}

// Scenario: GitLab takes the draft but cannot place it, refuses it, or refuses to publish it: the finding stays in the
// note with its text, the others get their threads, and no draft is left.
func TestAGitLabFindingWhosePositionIsRefusedStaysInTheNote(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name    string
		set     func(g *noteGitLab)
		threads int
	}{
		{"made without a line", func(g *noteGitLab) { g.offDiff = map[int]bool{42: true} }, 1},
		{"refused", func(g *noteGitLab) { g.fail["draft"] = http.StatusBadRequest }, 0},
		{"no draft notes on this GitLab", func(g *noteGitLab) { g.fail["drafts"] = http.StatusNotFound }, 0},
		{"the version cannot be read", func(g *noteGitLab) { g.fail["versions"] = http.StatusNotFound }, 0},
		{"the version is not listed", func(g *noteGitLab) { g.versions = []string{statusNewHead} }, 0},
		{"the batch is refused", func(g *noteGitLab) { g.fail["bulk"] = http.StatusInternalServerError }, 2},
		{"each is refused", func(g *noteGitLab) {
			g.fail["bulk"], g.fail["publish"] = http.StatusInternalServerError, http.StatusInternalServerError
		}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			w, g := threadWorld(t)
			c.set(g)
			w.reviewMR("one", "incorrect", statusHead, loadFinding+"\n- P0 `internal/load.go:41` loses data.\n  Always.")
			require.NoError(t, w.post(g))

			assert.Len(t, g.threads, c.threads)
			assert.Empty(t, g.drafts)
			require.Len(t, g.notes, 1)
			assert.Equal(t, 2-c.threads, strings.Count(g.notes[0].Body, "\n  The second line says why.")+
				strings.Count(g.notes[0].Body, "\n  Always."))
			assert.Equal(t, c.threads, strings.Count(g.notes[0].Body, "([thread]("))

			outcome, _ := w.noteOutcome(statusHead)
			assert.Equal(t, notePosted, outcome)
		})
	}
}

// Scenario: a finding keeps its one thread while reviews say it is open, also when a person resolved it; once a review
// says fixed or withdrawn, our untouched thread gets one sentence and is resolved, once.
func TestAGitLabFindingHasOneThreadThroughItsReviews(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name, status, reply string
		between             func(g *noteGitLab)
		inNote              string
	}{
		{"still open", "open", "", nil, "([thread]("},
		{"resolved by a person while open", "open", "", func(g *noteGitLab) { g.resolve(0, true) },
			"([thread, resolved]("},
		{"fixed", "fixed " + statusNewHead, "Fixed in `" + short(statusNewHead) + "`.", nil, "**Fixed since (1)**"},
		{"fixed, with a system note", "fixed " + statusNewHead, "Fixed in `" + short(statusNewHead) + "`.",
			func(g *noteGitLab) {
				g.say(0, 8, "changed this line in version 2 of the diff")
				g.threads[0].Notes[1].System = true
			}, "**Fixed since (1)**"},
		{"withdrawn", "withdrawn: it is @dat's design.\n", "Withdrawn: it is @" + zeroWidthSpace + "dat's design.", nil,
			"**Withdrawn (1)**"},
		{"fixed after a person wrote", "fixed " + statusNewHead, "", func(g *noteGitLab) { g.say(0, 8, "I disagree") },
			"**Fixed since (1)**"},
		{"fixed after the account's own person wrote", "fixed " + statusNewHead, "",
			func(g *noteGitLab) { g.say(0, noteAuthor, "I disagree") }, "**Fixed since (1)**"},
		{"fixed after a person resolved", "fixed " + statusNewHead, "", func(g *noteGitLab) { g.resolve(0, true) },
			"**Fixed since (1)**"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			w, g := threadWorld(t)
			w.reviewMR("one", "incorrect", statusHead, loadFinding)
			require.NoError(t, w.post(g))
			require.Len(t, g.threads, 1)

			if c.between != nil {
				c.between(g)
			}

			before := slices.Clone(g.threads[0].Notes)
			g.writes = nil
			g.push()
			w.reviewMR("two", "correct", statusNewHead,
				"## Earlier findings\n\n- `"+w.findingIDs()[0]+"`: "+c.status+"\n\n## Findings\n\nNone.")
			require.NoError(t, w.post(g))
			require.NoError(t, w.post(g))

			require.Len(t, g.threads, 1)
			assert.Contains(t, g.notes[0].Body, c.inNote)

			if c.reply == "" {
				assert.Empty(t, g.writes)
				assert.Equal(t, before, g.threads[0].Notes)

				return
			}

			assert.Equal(t, []string{"reply", "resolve"}, g.writes)

			last := g.threads[0].Notes[len(g.threads[0].Notes)-1]
			assert.Equal(t, FindingClosedMarker(w.findingIDs()[0])+"\n"+c.reply, last.Body)
			assert.True(t, g.threads[0].Notes[0].Resolved)
		})
	}
}

// Scenario: a person writes in the thread between our reading it and our reply, or between our reply and resolving it:
// nothing more is written over them.
func TestAPersonWritingInAGitLabThreadWhileItIsClosedIsLeftAlone(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name   string
		set    func(g *noteGitLab, f func())
		author int
		writes []string
	}{
		{"before the reply", func(g *noteGitLab, f func()) { g.before["discussion"] = f }, 8, nil},
		{"before it is resolved", func(g *noteGitLab, f func()) { g.before["reply"] = f }, 8, []string{"reply"}},
		{"with the account, before it is resolved", func(g *noteGitLab, f func()) { g.before["reply"] = f }, noteAuthor,
			[]string{"reply"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			w, g := threadWorld(t)
			w.reviewMR("one", "incorrect", statusHead, loadFinding)
			require.NoError(t, w.post(g))
			require.Len(t, g.threads, 1)

			g.writes = nil
			g.push()
			w.reviewMR("two", "correct", statusNewHead,
				"## Earlier findings\n\n- `"+w.findingIDs()[0]+"`: fixed "+statusNewHead)
			c.set(g, func() { g.say(0, c.author, "wait") })
			require.NoError(t, w.post(g))

			assert.Equal(t, c.writes, g.writes)
			assert.False(t, g.threads[0].Notes[0].Resolved)
		})
	}
}

// Scenario: a finding whose review never reached the merge request, as a push overtook it, gets its thread from the
// next review that says it is open, on the version it was found in.
func TestAnOpenGitLabFindingWithoutAThreadGetsOneOnItsOwnVersion(t *testing.T) {
	t.Parallel()

	w, g := threadWorld(t)
	w.reviewMR("one", "incorrect", statusHead, loadFinding)
	g.push()
	require.NoError(t, w.post(g))
	require.Empty(t, g.threads)

	w.reviewMR("two", "incorrect", statusNewHead, "## Earlier findings\n\n- `"+w.findingIDs()[0]+"`: open")
	require.NoError(t, w.post(g))
	require.Len(t, g.threads, 1)
	assert.Equal(t, statusHead, g.threads[0].at.HeadSHA)
}

// Scenario: the account is a person's and it holds a draft they are writing: ours are published one by one and theirs
// stays a draft, whenever they start it. One batch is used where it cannot take theirs: GitLab 19.7 takes ids, and
// nobody writes in a bot's account.
func TestAPersonsGitLabDraftIsNeverPublished(t *testing.T) {
	t.Parallel()

	const theirs = "I am still writing <!-- hypomnema-finding 00000000 -->"

	write := func(g *noteGitLab) {
		g.drafts = append(g.drafts, gitLabDraft{ID: 5, Note: theirs, LineCode: new("x")})
	}

	single, batch := []string{"draft", "draft", "publish", "publish"}, []string{"draft", "draft", "bulk"}

	for _, c := range []struct {
		name, version string
		takesIDs, bot bool
		// at is the call their draft appears at, "" before all of them, "never" for none.
		at     string
		writes []string
	}{
		{"old, there before", "18.5.0-ee", false, false, "", single},
		{"old, while ours are made", "18.5.0-ee", false, false, "draft", single},
		{"old, as ours are published", "18.5.0-ee", false, false, "publish", single},
		{"old, as a batch would arrive", "19.6.2", false, false, "bulk", single},
		{"before the release that takes ids", "19.7.0-pre", false, false, "bulk", single},
		{"unknown version", "", false, false, "bulk", single},
		{"old, a bot's account", "18.5.0-ee", false, true, "never", batch},
		{"old, a bot's account with another draft", "18.5.0-ee", false, true, "", single},
		{"19.7, there before", "19.7.1-ee", true, false, "", batch},
		{"19.7, as the batch arrives", "19.7.1-ee", true, false, "bulk", batch},
		{"20.0, as the batch arrives", "20.0.0-pre", true, false, "bulk", batch},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			w, g := threadWorld(t)
			g.version, g.takesIDs, g.bot = c.version, c.takesIDs, c.bot

			switch c.at {
			case "never":
			case "":
				write(g)
			default:
				g.before[c.at] = func() { write(g) }
			}

			w.reviewMR("one", "incorrect", statusHead, loadFinding+"\n- P0 `internal/load.go:41` loses data.")
			require.NoError(t, w.post(g))

			assert.Equal(t, c.writes, g.writes)
			assert.Len(t, g.threads, 2)

			for _, d := range g.drafts {
				assert.Equal(t, theirs, d.Note)
			}
		})
	}
}

// Scenario: someone pushes during the last read before a write that can be seen: it is not written.
func TestAPushDuringTheLastReadStopsAGitLabWrite(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name, version string
		// after is the write whose next read of the name at sees the push.
		after, at string
		writes    []string
	}{
		{"listing the drafts before a batch", "19.7.1-ee", "draft", "drafts", []string{"draft", "undraft"}},
		{"listing the drafts before each", "18.5.0-ee", "draft", "drafts", []string{"draft", "undraft"}},
		{"reading the thread before the reply", "19.7.1-ee", "bulk", "discussion", []string{"draft", "bulk"}},
		{"reading the thread before resolving", "19.7.1-ee", "reply", "discussion", []string{"draft", "bulk", "reply"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			w, g := threadWorld(t)
			w.reviewMR("one", "incorrect", statusHead, loadFinding)
			require.NoError(t, w.post(g))
			require.Len(t, g.threads, 1)

			g.push()
			g.version, g.takesIDs, g.writes = c.version, c.version == "19.7.1-ee", nil
			w.reviewMR("two", "incorrect", statusNewHead, "## Earlier findings\n\n- `"+w.findingIDs()[0]+
				"`: fixed "+statusNewHead+"\n\n## Findings\n\n- P1 `internal/load.go:41` new.")

			g.before[c.after] = func() { g.before[c.at] = func() { g.head = threadBase } }
			require.NoError(t, w.post(g))

			assert.Equal(t, c.writes, g.writes)
			assert.Empty(t, g.drafts)
			assert.False(t, g.threads[0].Notes[0].Resolved)

			outcome, _ := w.noteOutcome(statusNewHead)
			assert.Equal(t, noteMoved, outcome)
		})
	}
}

// Scenario: someone pushes while the first of two drafts is made: the second is not.
func TestAPushWhileAGitLabDraftIsMadeStopsTheNext(t *testing.T) {
	t.Parallel()

	w, g := threadWorld(t)
	w.reviewMR("one", "incorrect", statusHead, loadFinding+"\n- P0 `internal/load.go:41` loses data.")

	g.before["draft"] = func() { g.head = threadBase }
	require.NoError(t, w.post(g))

	assert.Equal(t, []string{"draft", "undraft"}, g.writes)
	assert.Empty(t, g.drafts)

	outcome, _ := w.noteOutcome(statusHead)
	assert.Equal(t, noteMoved, outcome)
}

// Scenario: the control plane stops, or an answer is lost, after any write: the next pass ends in the same state, with
// one thread a finding, one reply and one note, and no draft left.
func TestAGitLabReviewStoppedAfterAnyStepEndsRight(t *testing.T) {
	t.Parallel()

	for _, step := range []string{"draft", "bulk", "publish", "undraft", "note", "reply", "resolve"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()

			w, g := threadWorld(t)
			w.reviewMR("one", "incorrect", statusHead, loadFinding)
			require.NoError(t, w.post(g))
			require.Len(t, g.threads, 1)

			first := w.findingIDs()[0]

			g.push()
			w.reviewMR("two", "incorrect", statusNewHead, "## Earlier findings\n\n- `"+first+"`: fixed "+statusNewHead+
				"\n\n## Findings\n\n- P1 `internal/load.go:41` new.\n- P0 `internal/load.go:43` loses data.")

			drafts := 0

			switch step {
			case "publish":
				g.version, g.takesIDs = "18.5.0-ee", false
				g.drafts, drafts = []gitLabDraft{{ID: 5, Note: "a person's"}}, 1
			case "undraft":
				// A stopped attempt's draft, which the next one deletes.
				g.drafts = []gitLabDraft{{ID: 5, Note: FindingMarker(w.findingIDs()[1]) + "\nold", LineCode: new("x")}}
			}

			if step == "note" {
				g.notes[0].Body = ReviewSummaryMarker + "\nold"
				g.onList = func() { g.status = http.StatusBadGateway }
			} else {
				g.lose = step
			}

			require.Error(t, w.post(g))

			g.status = 0

			restarted := New(w.db, w.clock, func(p string) string { return p + "_after" })
			require.NoError(t, restarted.PostGitLabNotes(t.Context(), g.host()))
			require.NoError(t, restarted.PostGitLabNotes(t.Context(), g.host()))

			require.Len(t, g.threads, 3)
			assert.Len(t, g.drafts, drafts)
			assert.Len(t, g.notes, 1)
			assert.Contains(t, g.notes[0].Body, "**Open findings (2)**")
			assert.Equal(t, 2, strings.Count(g.notes[0].Body, "([thread]("))
			assert.Len(t, g.threads[0].Notes, 2)
			assert.True(t, g.threads[0].Notes[0].Resolved)
			assert.Equal(t, 1, g.count("reply"))

			outcome, _ := w.noteOutcome(statusNewHead)
			assert.Equal(t, notePosted, outcome)
		})
	}
}

// Scenario: between two steps the switch goes off, a newer verdict replaces this one, someone pushes, or the merge
// request is closed: nothing more that can be seen is written, and our drafts do not stay in the account.
func TestAGitLabReviewThatStopsApplyingBetweenStepsWritesNoMore(t *testing.T) {
	t.Parallel()

	for _, step := range []string{"versions", "draft", "note", "reply"} {
		for _, c := range []struct {
			name, outcome string
			change        func(w *world, g *noteGitLab)
		}{
			{"off", noteSwitchedOff, func(w *world, _ *noteGitLab) { w.switchNotes(false) }},
			{"a newer verdict", "", func(w *world, _ *noteGitLab) { w.reviewMR("three", "correct", statusNewHead, "") }},
			{"a push", noteMoved, func(_ *world, g *noteGitLab) { g.head = threadBase }},
			{"closed", noteClosed, func(_ *world, g *noteGitLab) { g.state = "closed" }},
		} {
			t.Run(c.name+" at "+step, func(t *testing.T) {
				t.Parallel()

				w, g := threadWorld(t)
				w.reviewMR("one", "incorrect", statusHead, loadFinding)
				require.NoError(t, w.post(g))
				require.Len(t, g.threads, 1)

				g.push()
				w.reviewMR("two", "blocked", statusNewHead, "## Earlier findings\n\n- `"+w.findingIDs()[0]+
					"`: fixed "+statusNewHead+"\n\n## Findings\n\n- P1 `internal/load.go:41` new.")

				g.writes = nil
				change := func() { c.change(w, g) }

				if step == "note" {
					g.onList = change
				} else {
					g.before[step] = change
				}

				require.NoError(t, w.post(g))

				assert.Equal(t, step == "note" || step == "reply", g.count("bulk") == 1)
				assert.Equal(t, step == "reply", g.count("reply") == 1)
				assert.Zero(t, g.count("publish")+g.count("resolve"))
				assert.Empty(t, g.drafts)
				assert.Equal(t, step == "reply", g.puts == 1)
				assert.False(t, g.threads[0].Notes[0].Resolved)

				outcome, _ := w.noteOutcome(statusNewHead)
				assert.Equal(t, c.outcome, outcome)
			})
		}
	}
}

// Scenario: the control plane stops with drafts made, and the head moves before it is back: the drafts are deleted, so
// the account's owner does not publish them with their own review.
func TestDraftsOfAnOvertakenGitLabReviewAreDeleted(t *testing.T) {
	t.Parallel()

	w, g := threadWorld(t)
	w.reviewMR("one", "incorrect", statusHead, loadFinding)
	g.lose = "draft"
	require.Error(t, w.post(g))
	require.Len(t, g.drafts, 1)

	g.push()

	g.fail["undraft"] = http.StatusBadGateway
	require.Error(t, w.post(g))

	outcome, _ := w.noteOutcome(statusHead)
	assert.Empty(t, outcome)

	g.fail["undraft"] = 0
	require.NoError(t, w.post(g))
	assert.Empty(t, g.drafts)
	assert.Empty(t, g.threads)

	outcome, _ = w.noteOutcome(statusHead)
	assert.Equal(t, noteMoved, outcome)
}

// Scenario: the account may comment but not resolve: the note is posted, the reason is kept, and it is not tried
// again until the next review.
func TestAGitLabThreadThatMayNotBeResolvedKeepsItsReason(t *testing.T) {
	t.Parallel()

	w, g := threadWorld(t)
	w.reviewMR("one", "incorrect", statusHead, loadFinding)
	require.NoError(t, w.post(g))
	require.Len(t, g.threads, 1)

	g.push()
	w.reviewMR("two", "correct", statusNewHead, "## Earlier findings\n\n- `"+w.findingIDs()[0]+"`: fixed "+statusNewHead)

	g.fail["resolve"] = http.StatusForbidden
	require.ErrorContains(t, w.post(g), "HTTP 403")
	require.NoError(t, w.post(g))

	outcome, failure := w.noteOutcome(statusNewHead)
	assert.Equal(t, notePosted, outcome)
	assert.Contains(t, failure, "HTTP 403")
	assert.Equal(t, 1, g.count("reply"))
	assert.Contains(t, g.notes[0].Body, "**Fixed since (1)**")
}

// Scenario: more serious findings than one review opens threads for, and more to close than one pass takes: the rest
// stay in the note, and every thread is closed over the next passes. Threads past the first page are found.
func TestManyGitLabThreadsAreBounded(t *testing.T) {
	t.Parallel()

	w, g := threadWorld(t)
	g.files[0].Diff = "@@ -0,0 +1,60 @@\n" + strings.Repeat("+x\n", 60)

	for range 130 {
		g.threads = append(g.threads, gitLabThread{ID: fmt.Sprintf("t%d", g.id()), Notes: []gitLabNote{{ID: g.id(),
			Body: "talk", Author: map[string]int{"id": 8}}}})
	}

	var findings, fixed strings.Builder

	for i := range 25 {
		fmt.Fprintf(&findings, "- P1 `internal/load.go:%d` loses row %d.\n", i+1, i+1)
	}

	w.reviewMR("one", "incorrect", statusHead, "## Findings\n\n"+findings.String())
	require.NoError(t, w.post(g))
	assert.Len(t, g.threads, 150)
	assert.Equal(t, 20, strings.Count(g.notes[0].Body, "([thread]("))
	assert.Contains(t, g.notes[0].Body, "loses row 25.")

	g.push()
	w.reviewMR("two", "blocked", statusNewHead, "## Earlier findings\n\n- `"+w.findingIDs()[0]+"`: open")
	require.NoError(t, w.post(g))
	assert.Len(t, g.threads, 155, "the next review opens the others")

	for _, id := range w.findingIDs() {
		fixed.WriteString("- `" + id + "`: fixed " + statusNewHead + "\n")
	}

	w.reviewMR("three", "correct", statusNewHead, "## Earlier findings\n\n"+fixed.String())
	require.ErrorContains(t, w.post(g), "threads")
	require.NoError(t, w.post(g))
	assert.Equal(t, 25, g.count("resolve"))
	assert.Equal(t, 25, g.count("reply"))
}

// Scenario: a finding's text cannot mention anyone, run a quick action, forge a marker or show a secret in a thread.
func TestAGitLabThreadsTextIsSafe(t *testing.T) {
	t.Parallel()

	w, g := threadWorld(t)
	mask := secretmask.New()
	WithSecretMask(mask)(w.s)
	w.reviewMR("one", "incorrect", statusHead, "## Findings\n\n- P1 `internal/load.go:42` prints made-up-secret, @all.\n"+
		"  /close\n  "+FindingMarker("00000000")+" and "+ReviewSummaryMarker)
	mask.Add("made-up-secret")
	require.NoError(t, w.post(g))
	require.Len(t, g.threads, 1)

	body := g.threads[0].Notes[0].Body
	assert.Contains(t, body, "prints ***, @"+zeroWidthSpace+"all.\n\\/close\n&lt;!-- hypomnema-finding 00000000 -->")
	assert.Equal(t, 1, strings.Count(body, "<!--"))
	assert.NotContains(t, g.notes[0].Body, "made-up-secret")
}

// Scenario: a secret with two spaces, and one of two lines, is read from the vault after the verdicts were kept: it is
// masked wherever the text is put on one line, in the note and in the replies.
func TestAGitLabSecretIsMaskedBeforeItsTextIsPutOnOneLine(t *testing.T) {
	t.Parallel()

	const spaced, lined = "made-up  secret", "made-up\nother"

	w, g := threadWorld(t)
	mask := secretmask.New()
	WithSecretMask(mask)(w.s)

	w.reviewMR("one", "incorrect", statusHead, "## Findings\n\n- P1 `internal/load.go:41` prints "+spaced+".\n"+
		"- P1 `internal/load.go:42` prints "+lined+".\n- P1 `internal/load.go:43` a name.\n- P2 no line, "+spaced+".")
	g.push()

	ids := w.findingIDs()
	w.reviewMR("two", "blocked", statusNewHead, "It stopped at "+spaced+".\n\n## Earlier findings\n\n- `"+ids[0]+
		"`: open\n- `"+ids[1]+"`: fixed "+statusNewHead+"\n- `"+ids[2]+"`: withdrawn: it is "+spaced+".")
	mask.Add(spaced)
	mask.Add(lined)

	// The closed findings' threads are there already.
	for _, id := range ids[1:] {
		g.open(gitLabDraft{Note: FindingMarker(id) + "\nx"})
	}

	require.NoError(t, w.post(g))
	require.Len(t, g.threads, 3)

	texts := []string{g.notes[0].Body}
	for _, thread := range g.threads {
		for _, n := range thread.Notes {
			texts = append(texts, n.Body)
		}
	}

	for _, text := range texts {
		assert.NotContains(t, strings.Join(strings.Fields(text), " "), "made-up")
	}

	assert.Contains(t, texts[0], "The review said: It stopped at ***.")
	assert.Contains(t, texts[0], "prints ***. ([thread](")
	assert.Contains(t, texts[0], "it is ***.")
	assert.Contains(t, texts[0], "P2 no line, ***.")
	assert.Contains(t, strings.Join(texts[1:], "\n"), "Withdrawn: it is ***.")
}

// Scenario: another account's thread with our marker is not ours: the finding gets its own, and theirs is left alone.
func TestAGitLabThreadOfAnotherAuthorIsNotOurs(t *testing.T) {
	t.Parallel()

	w, g := threadWorld(t)
	w.reviewMR("one", "incorrect", statusHead, loadFinding)
	g.threads = []gitLabThread{{ID: "copied", Notes: []gitLabNote{{ID: 1, Body: FindingMarker(w.findingIDs()[0]) + "\nx",
		Author: map[string]int{"id": 8}, Resolvable: true}}}}
	require.NoError(t, w.post(g))
	require.Len(t, g.threads, 2)

	g.push()
	w.reviewMR("two", "correct", statusNewHead, "## Earlier findings\n\n- `"+w.findingIDs()[0]+"`: fixed "+statusNewHead)
	require.NoError(t, w.post(g))
	assert.Len(t, g.threads[0].Notes, 1)
	assert.False(t, g.threads[0].Notes[0].Resolved)
	assert.True(t, g.threads[1].Notes[0].Resolved)
}

// Scenario (issue #2932, item 2): a review given another merge request names one of this one's findings as fixed. It
// closes nothing here, and the review that was given it still can.
func TestAGitLabReviewClosesFindingsOnlyOfTheMergeRequestItWasGiven(t *testing.T) {
	t.Parallel()

	w, g := threadWorld(t)
	w.reviewMR("one", "incorrect", statusHead, loadFinding)
	require.NoError(t, w.post(g))
	require.Len(t, g.threads, 1)

	closing := "## Earlier findings\n\n- `" + w.findingIDs()[0] + "`: fixed " + statusHead

	stray := w.tasks(NewTask{Ref: "stray", Profile: "reviewer",
		Spec: "Review merge request: " + noteRepoURL + "/-/merge_requests/48\nHead: " + statusHead})[0]
	finishReview(w, stray.ID, "Review pull request: "+noteMR+"\nVerdict: correct\nHead: "+statusHead+"\n\n"+closing, nil)

	g.push()
	w.reviewMR("two", "blocked", statusNewHead, "## Earlier findings\n\n- `"+w.findingIDs()[0]+"`: open")
	require.NoError(t, w.post(g))
	assert.Contains(t, g.notes[0].Body, "**Open findings (1)**")
	assert.False(t, g.threads[0].Notes[0].Resolved)

	w.reviewMR("three", "correct", statusNewHead, closing)
	require.NoError(t, w.post(g))
	assert.True(t, g.threads[0].Notes[0].Resolved)
}

// Scenario (issue #2932, item 3): the merge request closes, or its head moves, while its notes are listed: no note.
func TestAGitLabNoteIsNotWrittenAfterAChangeDuringTheListing(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		outcome string
		change  func(g *noteGitLab)
	}{
		{noteClosed, func(g *noteGitLab) { g.state = "merged" }},
		{noteMoved, func(g *noteGitLab) { g.head = statusNewHead }},
	} {
		t.Run(c.outcome, func(t *testing.T) {
			t.Parallel()

			w, g := noteWorld(t, true)
			w.reviewMR("one", "correct", statusHead, "")
			g.onList = func() { c.change(g) }
			require.NoError(t, w.post(g))
			assert.Empty(t, g.notes)

			outcome, _ := w.noteOutcome(statusHead)
			assert.Equal(t, c.outcome, outcome)
		})
	}
}
