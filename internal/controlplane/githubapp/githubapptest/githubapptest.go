// Package githubapptest is a GitHub that answers the owner's GitHub App in memory (issue #1262): the manifest's code
// exchange, the App's installations and their tokens, the checks of a pull request, and a redelivery; and for the
// calls of issue #1232 a collaborator's permission, a reaction and a comment posted. Tests give its Transport to the
// App's HTTP client; nothing reaches the network.
package githubapptest

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The App the fake registers, and its one installation.
const (
	AppID        = 4242
	BotUserID    = 4343
	OwnerUserID  = 164090677
	Slug         = "hypomnema-owner"
	Installation = 77
	Head         = "abc1234def5678"
)

// GitHub answers the App's requests.
type GitHub struct {
	// PEM is the App's private key and Secret its webhook secret, as the code exchange gives them.
	PEM    string
	Secret string
	// Repositories are those the installation covers, owner/name.
	Repositories []string
	// TokenLife is how long an installation token it mints lives; zero is GitHub's hour.
	TokenLife time.Duration

	mu sync.Mutex
	// checks is the conclusion of the head's one required check: "" while it runs. queued says the CI workflow's
	// run waits for a runner (Queue): its check suite is QUEUED and it has no check run yet. side says the quick
	// side workflow's required status is on the head, from the first Queue on.
	checks       string
	reviewStatus string
	queued       bool
	side         bool
	// completedAt is when the head's required check ended, as GitHub says it; state is the pull request's, OPEN,
	// CLOSED or MERGED.
	completedAt string
	state       string
	// updatedAt is when the pull request last changed, as GitHub says it; "" says nothing of it (SetStateAt).
	updatedAt string
	// reads counts the reads of the pull request's checks, minted the installation tokens made; asked holds the
	// Authorization of each read.
	reads    int
	botReads int
	minted   int
	asked    []string
	// scopes holds the repository_ids each token was asked for, nil for a token of the whole installation;
	// tokenBodies each token request's body as sent, and reach the scope of each token minted, by its value.
	scopes      [][]int64
	tokenBodies []string
	reach       map[string][]int64
	// requests are every request's method, path and Authorization, in order.
	requests []Request
	// head is the pull request's head.
	head string
	// held are the next reads of the checks held back, in order (HoldNextRead).
	held []*heldRead
	// permissions are the collaborators' permissions by login in lower case (SetPermission); posted is what the App
	// posted, in order (Posted).
	permissions map[string]collaborator
	posted      []Post
	// refused are the paths a POST is refused at, with the status (Refuse); reviews the reviews made (POST
	// .../pulls/{n}/reviews), in order.
	refused map[string]int
	reviews []Made
	// heldReviews are the next answers to a review made held back, in order (HoldNextReview).
	heldReviews []*heldRead
	// parents are main's commits, each by its parent (MainCommit); commitCI the workflow runs of each commit (MainCI);
	// commitCheckRuns overrides the REST check-runs?filter=all list for a commit (MainCheckRuns); commitReads and
	// compares count the reads of a commit's checks and the comparisons of two commits.
	parents         map[string]string
	commitCI        map[string][]Run
	commitCheckRuns map[string][]CheckRun
	commitReads     int
	compares        int
	// branchHeads maps branch name to its head SHA (BranchHead, MainHead); "" answers that the branch is not found.
	branchHeads map[string]string
	// conversation is every comment of the pull requests' and issues' conversations, in order, and edits counts their
	// edits (PATCH .../issues/comments/{id}); diffs are the pull requests' diffs by number (SetDiff).
	conversation []ConversationComment
	edits        int
	diffs        map[int]string
	// onDiff runs once, without g.mu, when a diff is next read (OnDiff).
	onDiff func()
	// nextReadStatus, when nonzero, is the HTTP status the next GraphQL pull request read answers once (FailNextRead).
	nextReadStatus int
	// outside are the places off every pull request's diff, "path:line" (OutsideDiff).
	outside map[string]bool
	// prContexts holds optional linked issues, comments and review threads for GraphQL review context reads.
	prContexts map[int]PRContext
	// Auto-merge (issue #2510): noAutoMerge says the repository's "Allow auto-merge" is off, required the contexts
	// main's branch protection requires, draft that the pull request is a draft, refuseAutoMerge what GitHub answers
	// enablePullRequestAutoMerge with when set, autoMerge the head auto-merge is armed for ("" off), and
	// autoMerges each change of it, in order.
	noAutoMerge     bool
	required        []string
	draft           bool
	refuseAutoMerge string
	autoMerge       string
	autoMerges      []string
	// threads are the review threads of the pull requests, in order: each a review's line comment and its replies
	// (Threads, Reply).
	threads []*Thread
}

// RequireChecks makes main's branch protection require contexts, as GET /repos/{owner}/{repo}/branches/main answers
// it (protection.required_status_checks).
func (g *GitHub) RequireChecks(contexts ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.required = contexts
}

// DisallowAutoMerge turns the repository's "Allow auto-merge" off (allow_auto_merge).
func (g *GitHub) DisallowAutoMerge() {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.noAutoMerge = true
}

// SetDraft makes the pull request a draft, or ready for review.
func (g *GitHub) SetDraft(draft bool) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.draft = draft
}

// Draft says whether the pull request is a draft.
func (g *GitHub) Draft() bool {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.draft
}

// RefuseAutoMerge makes enablePullRequestAutoMerge answer a GraphQL error with message, as GitHub refuses a pull
// request whose checks passed already ("Pull request is in clean status").
func (g *GitHub) RefuseAutoMerge(message string) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.refuseAutoMerge = message
}

// AutoMerge is the head auto-merge is armed for, "" when it is off.
func (g *GitHub) AutoMerge() string {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.autoMerge
}

// AutoMerges are the changes of auto-merge asked, in order: "enable <expectedHeadOid> <mergeMethod> <author>" or
// "disable <author>".
func (g *GitHub) AutoMerges() []string {
	g.mu.Lock()
	defer g.mu.Unlock()

	return append([]string(nil), g.autoMerges...)
}

// Thread is a review thread on a line of a pull request, as the fake keeps it: its comments, the first one the line
// comment that started it, and whether it was resolved.
type Thread struct {
	ID       string
	Number   int
	Resolved bool
	Comments []ThreadComment
}

// ThreadComment is a comment of a review thread.
type ThreadComment struct {
	ID   int64
	By   Person
	Body string
}

// Threads are the review threads of pull request number, copied.
func (g *GitHub) Threads(number int) []Thread {
	g.mu.Lock()
	defer g.mu.Unlock()

	var out []Thread

	for _, t := range g.threads {
		if t.Number == number {
			c := *t
			c.Comments = slices.Clone(t.Comments)
			out = append(out, c)
		}
	}

	return out
}

// Reply adds by's reply to the review thread whose first comment is root, as a person answering on GitHub does.
func (g *GitHub) Reply(by Person, root int64, body string) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if t := g.threadOf(root); t != nil {
		t.Comments = append(t.Comments, ThreadComment{ID: g.commentID(), By: by, Body: body})
	}
}

// threadOf is the thread whose first comment is root, or nil. g.mu is held.
func (g *GitHub) threadOf(root int64) *Thread {
	for _, t := range g.threads {
		if t.Comments[0].ID == root {
			return t
		}
	}

	return nil
}

// commentID is the id of the next review comment. g.mu is held.
func (g *GitHub) commentID() int64 {
	n := int64(0)
	for _, t := range g.threads {
		n += int64(len(t.Comments))
	}

	return 5000 + n
}

// PRContext is the extra GraphQL pull request context served by the fake GitHub (issue #2477).
type PRContext struct {
	LinkedIssues  []map[string]any
	Comments      []map[string]any
	ReviewThreads []map[string]any
}

// SetPRContext configures the GraphQL linked issues, comments and review threads returned for pull request number.
func (g *GitHub) SetPRContext(number int, rc PRContext) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.prContexts == nil {
		g.prContexts = map[int]PRContext{}
	}

	g.prContexts[number] = rc
}

// ConversationComment is a comment of a pull request's or issue's conversation, as the fake keeps it.
type ConversationComment struct {
	ID     int64
	Number int
	By     Person
	Body   string
}

// Conversation is every comment of the conversations, as they are now, in order of their making.
func (g *GitHub) Conversation() []ConversationComment {
	g.mu.Lock()
	defer g.mu.Unlock()

	return append([]ConversationComment(nil), g.conversation...)
}

// Edits counts the comments edited.
func (g *GitHub) Edits() int {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.edits
}

// SetDiff makes the diff of pull request number, as GET /repos/{owner}/{repo}/pulls/{n} answers it with the diff
// media type.
func (g *GitHub) SetDiff(number int, diff string) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.diffs == nil {
		g.diffs = map[int]string{}
	}

	g.diffs[number] = diff
}

// author is who GitHub takes a request to be made by: the App's account for an installation's token, else the
// owner's.
func author(auth string) Person {
	if strings.HasPrefix(auth, "Bearer ghs_installation_token_") {
		return Person{Login: Slug + "[bot]", ID: BotUserID, Type: "Bot"}
	}

	return Person{Login: "kl3inIT", ID: OwnerUserID}
}

// OnDiff runs fn once, when a pull request's diff is next read and before it is answered: what GitHub receives while
// the control plane waits for a diff, such as a push and its delivery.
func (g *GitHub) OnDiff(fn func()) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.onDiff = fn
}

// FailNextRead makes the next GraphQL pull request read answer with HTTP status once.
func (g *GitHub) FailNextRead(status int) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.nextReadStatus = status
}

// OutsideDiff makes path:line a place off the diff: a review with a line comment there is refused whole, with 422, as
// GitHub refuses one ("Line could not be resolved").
func (g *GitHub) OutsideDiff(path string, line int) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.outside == nil {
		g.outside = map[string]bool{}
	}

	g.outside[path+":"+strconv.Itoa(line)] = true
}

// BranchHead moves branch to sha, as GET /repos/{owner}/{repo}/branches/{branch} answers it.
func (g *GitHub) BranchHead(branch, sha string) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.branchHeads == nil {
		g.branchHeads = map[string]string{}
	}

	g.branchHeads[branch] = sha
}

// MainHead moves main to sha, as GET /repos/{owner}/{repo}/branches/main answers it.
func (g *GitHub) MainHead(sha string) {
	g.BranchHead("main", sha)
}

// Run is a workflow's run on a commit: its workflow's name, GitHub's id of it, and its conclusion in GitHub's words,
// SUCCESS or FAILURE; "" while it runs.
type Run struct {
	Name       string
	ID         int64
	Conclusion string
}

// RunURL is the page of run id of kl3inIT/hypomnema.
func RunURL(id int64) string {
	return fmt.Sprintf("https://github.com/kl3inIT/hypomnema/actions/runs/%d", id)
}

// MainCommit makes sha a commit of main whose parent is parent ("" for none).
func (g *GitHub) MainCommit(sha, parent string) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.parents == nil {
		g.parents = map[string]string{}
	}

	g.parents[sha] = parent
}

// MainCI sets the workflow runs of commit sha, each with a check run of the same name; a run with no conclusion
// runs.
func (g *GitHub) MainCI(sha string, runs ...Run) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.commitCI == nil {
		g.commitCI = map[string][]Run{}
	}

	g.commitCI[sha] = runs
}

// CommitReads is how many times a commit's checks were read, and Compares how many times two commits were compared.
func (g *GitHub) CommitReads() (int, int) {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.commitReads, g.compares
}

// contains says whether main's commit head is base or a descendant of it. g.mu is held.
func (g *GitHub) contains(base, head string) bool {
	for at, ok := head, true; ok && at != ""; at, ok = g.parents[at] {
		if at == base {
			return true
		}
	}

	return false
}

// CheckRun is one REST check-run attempt on a commit (GET /repos/{owner}/{repo}/commits/{sha}/check-runs?filter=all).
type CheckRun struct {
	ID         int64
	Name       string
	Conclusion string
	StartedAt  string
	SuiteID    int64
}

// MainCheckRuns sets the REST check-run attempts returned for commit sha on check-runs?filter=all (issue #1788).
func (g *GitHub) MainCheckRuns(sha string, runs ...CheckRun) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.commitCheckRuns == nil {
		g.commitCheckRuns = map[string][]CheckRun{}
	}

	g.commitCheckRuns[sha] = runs
}

// commitCheckRunsAnswer answers REST GET /repos/{owner}/{repo}/commits/{sha}/check-runs?filter=all. g.mu is held.
func (g *GitHub) commitCheckRunsAnswer(sha string) (*http.Response, error) {
	var list []any

	if custom, ok := g.commitCheckRuns[sha]; ok {
		for _, c := range custom {
			status, conclusion, completed := "in_progress", any(nil), any(nil)
			if c.Conclusion != "" {
				status, conclusion, completed = "completed", strings.ToLower(c.Conclusion), "2026-12-03T06:22:00Z"
			}

			started := c.StartedAt
			if started == "" {
				started = "2026-12-03T06:16:03Z"
			}

			list = append(list, map[string]any{
				"id": c.ID, "name": c.Name, "status": status, "conclusion": conclusion,
				"started_at": started, "completed_at": completed,
				"check_suite": map[string]any{"id": c.SuiteID},
			})
		}

		return answer(http.StatusOK, map[string]any{"total_count": len(list), "check_runs": list})
	}

	for _, r := range g.commitCI[sha] {
		status, conclusion, completed := "in_progress", any(nil), any(nil)
		if r.Conclusion != "" {
			status, conclusion, completed = "completed", strings.ToLower(r.Conclusion), "2026-12-03T06:22:00Z"
		}

		list = append(list, map[string]any{
			"id": r.ID, "name": r.Name, "status": status, "conclusion": conclusion,
			"started_at": "2026-12-03T06:16:03Z", "completed_at": completed,
			"check_suite": map[string]any{"id": r.ID},
		})
	}

	return answer(http.StatusOK, map[string]any{"total_count": len(list), "check_runs": list})
}

// commit answers the GraphQL read of a commit's checks: each workflow run's check suite and check run, and the
// suite an installed App without a run of its own leaves QUEUED for ever. g.mu is held.
func (g *GitHub) commit(sha string) (*http.Response, error) {
	g.commitReads++

	runs, ok := g.commitCI[sha]
	if _, known := g.parents[sha]; !ok && !known {
		return answer(http.StatusOK, map[string]any{"data": map[string]any{"repository": map[string]any{"object": nil}}})
	}

	suites := []any{map[string]any{"status": "QUEUED", "conclusion": nil, "workflowRun": nil}}
	contexts := []any{}

	for _, r := range runs {
		status, conclusion, completed := "IN_PROGRESS", any(nil), any(nil)
		if r.Conclusion != "" {
			status, conclusion, completed = "COMPLETED", r.Conclusion, "2026-12-03T06:22:00Z"
		}

		suites = append(suites, map[string]any{
			"databaseId": r.ID, "status": status, "conclusion": conclusion, "workflowRun": map[string]any{
				"databaseId": r.ID, "event": "push", "url": RunURL(r.ID), "workflow": map[string]any{"name": r.Name},
			},
		})
		contexts = append(contexts, map[string]any{
			"__typename": "CheckRun", "name": r.Name, "status": status, "conclusion": conclusion,
			"startedAt": "2026-12-03T06:16:03Z", "completedAt": completed,
			"checkSuite": map[string]any{"workflowRun": map[string]any{
				"event": "push", "workflow": map[string]any{"name": r.Name},
			}},
		})
	}

	return answer(http.StatusOK, map[string]any{"data": map[string]any{"repository": map[string]any{
		"object": map[string]any{
			"statusCheckRollup": map[string]any{"contexts": map[string]any{
				"pageInfo": map[string]any{"hasNextPage": false}, "nodes": contexts,
			}},
			"checkSuites": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": suites},
		},
	}}})
}

// HoldNextReview makes the next review made be made when its POST arrives, but its answer be given only once release
// is called; arrived is closed when the review is made, as GitHub may make a review and answer late.
func (g *GitHub) HoldNextReview() (<-chan struct{}, func()) {
	g.mu.Lock()
	defer g.mu.Unlock()

	h := &heldRead{arrived: make(chan struct{}), release: make(chan struct{})}
	g.heldReviews = append(g.heldReviews, h)

	return h.arrived, sync.OnceFunc(func() { close(h.release) })
}

// Made is a review made on a pull request through the API: by whom GitHub took it to be, from the token that made
// it (an installation's token is the App's account, any other the owner's), and the delivery GitHub then sends.
type Made struct {
	By    Person
	URL   string
	Event []byte
	// Number is the pull request's, Body, CommitID and Comments what was asked: its line comments, each a path, a
	// line and a body.
	Number   int
	Body     string
	CommitID string
	Comments []LineComment
}

// LineComment is a review's comment on a line of a file.
type LineComment struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Side string `json:"side"`
	Body string `json:"body"`
}

// Refuse makes every POST to path answer status, and nothing is posted; 0 lets it through again.
func (g *GitHub) Refuse(path string, status int) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.refused == nil {
		g.refused = map[string]int{}
	}

	g.refused[path] = status
}

// Reviews are the reviews made through the API, in order.
func (g *GitHub) Reviews() []Made {
	g.mu.Lock()
	defer g.mu.Unlock()

	return append([]Made(nil), g.reviews...)
}

type collaborator struct {
	id         int64
	permission string
}

// Post is a request the App posted to a repository: a reaction or a comment, its path, the Authorization it carried
// and its body as JSON.
type Post struct {
	Path string
	Auth string
	Body map[string]any
}

// SetPermission makes login, GitHub's user id, a collaborator of every repository with permission: admin, write,
// read or none, as GET /repos/{owner}/{repo}/collaborators/{username}/permission answers it. A login never set is
// not found.
func (g *GitHub) SetPermission(login string, id int64, permission string) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.permissions == nil {
		g.permissions = map[string]collaborator{}
	}

	g.permissions[strings.ToLower(login)] = collaborator{id: id, permission: permission}
}

// Posted is every reaction and comment the App posted, in order.
func (g *GitHub) Posted() []Post {
	g.mu.Lock()
	defer g.mu.Unlock()

	return append([]Post(nil), g.posted...)
}

type heldRead struct {
	arrived chan struct{}
	release chan struct{}
}

// HoldNextRead makes the next read of the checks answer as GitHub is when it arrives, but give that answer only once
// release is called; arrived is closed when the answer is made, so a test can change GitHub meanwhile. Called again
// before that read comes, it holds the read after it.
func (g *GitHub) HoldNextRead() (<-chan struct{}, func()) {
	g.mu.Lock()
	defer g.mu.Unlock()

	h := &heldRead{arrived: make(chan struct{}), release: make(chan struct{})}
	g.held = append(g.held, h)

	return h.arrived, sync.OnceFunc(func() { close(h.release) })
}

// RepositoryID is the id GitHub gives a repository of the installation: 1000 and its place in Repositories.
func (g *GitHub) RepositoryID(fullName string) int64 {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.repositoryID(fullName)
}

func (g *GitHub) repositoryID(fullName string) int64 {
	for i, name := range g.Repositories {
		if strings.EqualFold(name, fullName) {
			return int64(1000 + i)
		}
	}

	return 0
}

// Request is a request GitHub was sent: its method, path and Authorization.
type Request struct {
	Method, Path, Auth string
}

// Requests are the requests GitHub was sent, in order.
func (g *GitHub) Requests() []Request {
	g.mu.Lock()
	defer g.mu.Unlock()

	return append([]Request(nil), g.requests...)
}

// TokenBodies are the bodies of the installation token requests, as sent, in order.
func (g *GitHub) TokenBodies() []string {
	g.mu.Lock()
	defer g.mu.Unlock()

	return append([]string(nil), g.tokenBodies...)
}

// Scopes is the repository_ids each installation token was asked for, in order; nil for one of the whole
// installation.
func (g *GitHub) Scopes() [][]int64 {
	g.mu.Lock()
	defer g.mu.Unlock()

	return append([][]int64(nil), g.scopes...)
}

// Push moves the pull request's head to sha, whose required check runs.
func (g *GitHub) Push(sha string) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.head, g.checks, g.queued = sha, "", false
}

// Queue makes the head's CI workflow run wait for a runner, as GitHub has it before its first job starts (issue
// #1456): the run's check suite is QUEUED and none of its check runs, the required one among them, exists yet. The
// quick side workflow's required status is there and green from then on. Conclude ends it.
func (g *GitHub) Queue() {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.checks, g.queued, g.side = "", true, true
}

// New returns a GitHub with a fresh App key, whose installation covers kl3inIT/hypomnema and kl3inIT/MemoryOS.
func New(t *testing.T) *GitHub {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	block := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})

	return &GitHub{ //nolint:gosec // G101: a test's made-up secret
		PEM: string(block), Secret: "whsec-the-webhook-secret",
		Repositories: []string{"kl3inIT/hypomnema", "kl3inIT/MemoryOS"}, head: Head,
	}
}

// Client is an HTTP client that reaches this GitHub.
func (g *GitHub) Client() *http.Client { return &http.Client{Transport: g, Timeout: time.Minute} }

// ReviewStatus adds the required Hypomnema review status to the pull request's rollup.
func (g *GitHub) ReviewStatus(state string) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.reviewStatus = state
}

// Conclude sets the conclusion of the head's required check: "" runs it again.
func (g *GitHub) Conclude(conclusion string) { g.ConcludeAt(conclusion, "2026-11-27T10:05:00Z") }

// ConcludeAt sets the conclusion of the head's required check and when it ended: a rerun of the same head ends later.
func (g *GitHub) ConcludeAt(conclusion, completedAt string) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.checks, g.completedAt, g.queued = conclusion, completedAt, false
}

// SetState sets the pull request's state: OPEN, CLOSED or MERGED.
func (g *GitHub) SetState(state string) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.state = state
}

// SetStateAt is SetState with when GitHub says the pull request last changed.
func (g *GitHub) SetStateAt(state string, updated time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.state, g.updatedAt = state, updated.UTC().Format(time.RFC3339)
}

// prState is the pull request's state as GitHub answers it. g.mu is held.
func (g *GitHub) prState() string {
	if g.state == "" {
		return "OPEN"
	}

	return g.state
}

// Reads is how many times the pull request's checks were read.
func (g *GitHub) Reads() int {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.reads
}

// Asked is the Authorization each read of the checks carried.
func (g *GitHub) Asked() []string {
	g.mu.Lock()
	defer g.mu.Unlock()

	return append([]string(nil), g.asked...)
}

// BotReads is how often GitHub was asked for the App's bot user.
func (g *GitHub) BotReads() int {
	g.mu.Lock()
	defer g.mu.Unlock()

	return g.botReads
}

// Token is the n-th installation token minted, from 1.
func Token(n int) string { return fmt.Sprintf("ghs_installation_token_%d", n) }

// RoundTrip answers one request.
func (g *GitHub) RoundTrip(r *http.Request) (*http.Response, error) {
	var sent []byte
	if r.Body != nil {
		sent, _ = io.ReadAll(r.Body)
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	auth := r.Header.Get("Authorization")
	path := r.URL.Path
	g.requests = append(g.requests, Request{Method: r.Method, Path: path, Auth: auth})

	switch {
	case r.Method == http.MethodPost && g.refused[path] != 0:
		return answer(g.refused[path], map[string]any{"message": "refused"})
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/app-manifests/") &&
		strings.HasSuffix(path, "/conversions"):
		return answer(http.StatusCreated, map[string]any{
			"id": AppID, "slug": Slug, "html_url": "https://github.com/apps/" + Slug,
			"owner": map[string]any{"login": "kl3inIT", "id": OwnerUserID}, "pem": g.PEM, "webhook_secret": g.Secret,
		})
	case r.Method == http.MethodGet && path == "/users/"+Slug+"[bot]":
		g.botReads++

		return answer(http.StatusOK, map[string]any{"id": BotUserID})
	case r.Method == http.MethodGet && path == "/users/kl3inIT":
		return answer(http.StatusOK, map[string]any{"id": OwnerUserID})
	case r.Method == http.MethodGet && path == "/app/installations":
		if !strings.HasPrefix(auth, "Bearer ey") {
			return answer(http.StatusUnauthorized, map[string]any{"message": "a JWT is required"})
		}

		return answer(http.StatusOK, []any{map[string]any{"id": Installation, "account": map[string]any{"login": "kl3inIT"}}})
	case r.Method == http.MethodPost && path == fmt.Sprintf("/app/installations/%d/access_tokens", Installation):
		g.minted++

		var asked struct {
			RepositoryIDs []int64 `json:"repository_ids"`
		}

		_ = json.Unmarshal(sent, &asked)
		g.scopes = append(g.scopes, asked.RepositoryIDs)
		g.tokenBodies = append(g.tokenBodies, string(sent))

		if g.reach == nil {
			g.reach = map[string][]int64{}
		}

		g.reach[Token(g.minted)] = asked.RepositoryIDs
		life := cmp.Or(g.TokenLife, time.Hour)

		return answer(http.StatusCreated, map[string]any{
			"token": Token(g.minted), "expires_at": time.Now().Add(life).UTC().Format(time.RFC3339),
		})
	case r.Method == http.MethodGet && path == "/installation/repositories":
		repos := make([]any, 0, len(g.Repositories))
		for i, name := range g.Repositories {
			repos = append(repos, map[string]any{"id": 1000 + i, "full_name": name})
		}

		return answer(http.StatusOK, map[string]any{"repositories": repos})
	case r.Method == http.MethodGet && path == "/app/hook/deliveries":
		return answer(http.StatusOK, []any{map[string]any{"id": 9, "guid": "guid-9", "event": "ping"}})
	case r.Method == http.MethodPost && path == "/app/hook/deliveries/9/attempts":
		return answer(http.StatusAccepted, map[string]any{})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/") && strings.HasSuffix(path, "/permission"):
		parts := strings.Split(path, "/")
		if len(parts) != 7 || parts[4] != "collaborators" {
			break
		}

		c, ok := g.permissions[strings.ToLower(parts[5])]
		if !ok {
			return answer(http.StatusNotFound, map[string]any{"message": "Not Found"})
		}

		return answer(http.StatusOK, map[string]any{
			"permission": c.permission, "user": map[string]any{"login": parts[5], "id": c.id},
		})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/") && strings.HasSuffix(path, "/comments") &&
		strings.Contains(path, "/issues/"):
		number, _ := strconv.Atoi(strings.Split(path, "/")[5])

		list := []any{}
		for _, c := range g.conversation {
			if c.Number == number {
				list = append(list, map[string]any{"id": c.ID, "body": c.Body, "user": person(c.By)})
			}
		}

		return answer(http.StatusOK, list)
	case r.Method == http.MethodPatch && strings.HasPrefix(path, "/repos/") && strings.Contains(path, "/issues/comments/"):
		parts := strings.Split(path, "/")
		id, _ := strconv.ParseInt(parts[len(parts)-1], 10, 64)

		var body struct {
			Body string `json:"body"`
		}

		_ = json.Unmarshal(sent, &body)

		for i, c := range g.conversation {
			if c.ID == id {
				if c.By != author(auth) {
					return answer(http.StatusForbidden, map[string]any{"message": "not the comment's author"})
				}

				g.conversation[i].Body = body.Body
				g.edits++

				return answer(http.StatusOK, map[string]any{"id": id})
			}
		}

		return answer(http.StatusNotFound, map[string]any{"message": "Not Found"})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/") && strings.HasSuffix(path, "/reviews"):
		number, _ := strconv.Atoi(strings.Split(path, "/")[5])

		list := []any{}
		for i, m := range g.reviews {
			if m.Number == number {
				list = append(list, map[string]any{"id": 880 + i, "body": m.Body, "user": person(m.By)})
			}
		}

		return answer(http.StatusOK, list)
	case r.Method == http.MethodGet && r.Header.Get("Accept") == "application/vnd.github.diff" &&
		strings.HasPrefix(path, "/repos/") && strings.Contains(path, "/pulls/"):
		number, _ := strconv.Atoi(strings.Split(path, "/")[5])

		if fn := g.onDiff; fn != nil {
			g.onDiff = nil

			g.mu.Unlock()
			fn()
			g.mu.Lock()
		}

		diff, ok := g.diffs[number]
		if !ok {
			return answer(http.StatusNotAcceptable, map[string]any{"message": "too large"})
		}

		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/plain"}},
			Body: io.NopCloser(strings.NewReader(diff))}, nil
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/repos/") && strings.HasSuffix(path, "/reviews"):
		return g.review(path, auth, sent, strings.Contains(r.Header.Get("Accept-Encoding"), "gzip"))
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/") && strings.HasSuffix(path, "/comments") &&
		strings.Contains(path, "/pulls/"):
		return g.lineComments(path)
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/repos/") && strings.Contains(path, "/pulls/") &&
		strings.HasSuffix(path, "/replies") && g.threadOf(replyRoot(path)) != nil:
		return g.reply(path, auth, sent)
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/repos/") &&
		(strings.HasSuffix(path, "/reactions") || strings.HasSuffix(path, "/comments") ||
			strings.HasSuffix(path, "/replies")):
		var body map[string]any
		_ = json.Unmarshal(sent, &body)
		g.posted = append(g.posted, Post{Path: path, Auth: auth, Body: body})

		if parts := strings.Split(path, "/"); len(parts) == 7 && parts[4] == "issues" && parts[6] == "comments" {
			number, _ := strconv.Atoi(parts[5])
			text, _ := body["body"].(string)
			g.conversation = append(g.conversation, ConversationComment{
				ID: int64(70000 + len(g.posted)), Number: number, By: author(auth), Body: text,
			})
		}

		if strings.HasSuffix(path, "/reactions") {
			return answer(http.StatusCreated, map[string]any{"id": len(g.posted), "content": body["content"]})
		}

		return answer(http.StatusCreated, map[string]any{
			"id": 70000 + len(g.posted), "html_url": fmt.Sprintf("https://github.com%s#issuecomment-%d",
				strings.TrimPrefix(strings.TrimSuffix(path, "/comments"), "/repos"), 70000+len(g.posted)),
		})
	case r.Method == http.MethodGet && strings.HasPrefix(strings.ToLower(path), "/repos/kl3init/hypomnema/compare/"):
		g.compares++

		base, head, ok := strings.Cut(path[len("/repos/kl3inIT/hypomnema/compare/"):], "...")

		switch {
		case !ok:
		case base == head:
			return answer(http.StatusOK, map[string]any{"status": "identical"})
		case g.contains(base, head):
			return answer(http.StatusOK, map[string]any{"status": "ahead"})
		case g.contains(head, base):
			return answer(http.StatusOK, map[string]any{"status": "behind"})
		default:
			return answer(http.StatusOK, map[string]any{"status": "diverged"})
		}
	case r.Method == http.MethodGet && strings.HasPrefix(strings.ToLower(path), "/repos/kl3init/hypomnema/commits/") &&
		strings.HasSuffix(path, "/check-runs"):
		sha := strings.TrimSuffix(path[len("/repos/kl3inIT/hypomnema/commits/"):], "/check-runs")

		return g.commitCheckRunsAnswer(sha)
	case r.Method == http.MethodGet && strings.HasPrefix(strings.ToLower(path), "/repos/kl3init/hypomnema/branches/"):
		branch := path[len("/repos/kl3inIT/hypomnema/branches/"):]

		head := g.branchHeads[branch]
		if head == "" {
			return answer(http.StatusNotFound, map[string]any{"message": "Branch not found"})
		}

		found := map[string]any{"name": branch, "commit": map[string]any{"sha": head}}
		if branch == "main" && len(g.required) > 0 {
			found["protected"] = true
			found["protection"] = map[string]any{"enabled": true, "required_status_checks": map[string]any{
				"enforcement_level": "non_admins", "contexts": g.required,
			}}
		}

		return answer(http.StatusOK, found)
	case r.Method == http.MethodPost && path == "/graphql" && strings.Contains(string(sent), "object(oid:"):
		var asked struct {
			Variables struct {
				OID string `json:"oid"`
			} `json:"variables"`
		}

		_ = json.Unmarshal(sent, &asked)

		return g.commit(asked.Variables.OID)
	case r.Method == http.MethodPost && path == "/graphql" && strings.Contains(string(sent), "PullRequestAutoMerge("):
		return g.autoMergeMutation(sent, auth)
	case r.Method == http.MethodPost && path == "/graphql" && strings.Contains(string(sent), "resolveReviewThread"):
		return g.resolve(sent)
	case r.Method == http.MethodPost && path == "/graphql" && strings.Contains(string(sent), "reviewThreads(first:"):
		return g.reviewThreads(sent)
	case r.Method == http.MethodPost && path == "/graphql":
		g.reads++
		g.asked = append(g.asked, auth)

		if status := g.nextReadStatus; status != 0 {
			g.nextReadStatus = 0

			return answer(status, map[string]any{"message": http.StatusText(status)})
		}

		status, conclusion, completed, suite := "IN_PROGRESS", any(nil), any(nil), "IN_PROGRESS"
		if g.checks != "" {
			status, conclusion, completed, suite = "COMPLETED", g.checks, g.completedAt, "COMPLETED"
		}

		// The rollup as this repository's has it: the side workflow's required status, green at once (once Queue
		// was called), and the CI workflow's required check run, absent while its run is queued.
		var contexts []any
		if g.side {
			contexts = append(contexts, map[string]any{
				"__typename": "StatusContext", "context": "migrations-current", "state": "SUCCESS",
				"createdAt": "2026-11-27T09:59:00Z", "isRequired": true,
			})
		}

		if g.reviewStatus != "" {
			contexts = append(contexts, map[string]any{
				"__typename": "StatusContext", "context": "hypomnema/review", "state": g.reviewStatus,
				"createdAt": "2026-11-27T09:58:00Z", "isRequired": true,
			})
		}

		if g.queued {
			suite = "QUEUED"
		} else {
			contexts = append(contexts, map[string]any{
				"__typename": "CheckRun", "name": "Required", "status": status, "conclusion": conclusion,
				"startedAt": "2026-11-27T10:00:00Z", "completedAt": completed, "isRequired": true,
			})
		}

		// The head's check suites: each workflow run's, and one an installed App without a run of its own leaves
		// QUEUED for ever, as GitHub makes one for every App with the checks permission.
		suites := []any{
			map[string]any{"status": "COMPLETED", "workflowRun": map[string]any{
				"workflow": map[string]any{"name": "Migration numbers on main"},
			}},
			map[string]any{"status": suite, "workflowRun": map[string]any{"workflow": map[string]any{"name": "CI"}}},
			map[string]any{"status": "QUEUED", "workflowRun": nil},
		}

		var askedPR struct {
			Variables struct {
				Number int `json:"number"`
			} `json:"variables"`
		}
		_ = json.Unmarshal(sent, &askedPR)
		prCtx := g.prContexts[askedPR.Variables.Number]

		resp, err := answer(http.StatusOK, map[string]any{"data": map[string]any{"repository": map[string]any{
			"pullRequest": map[string]any{
				"id": fmt.Sprintf("PR_node_%d", askedPR.Variables.Number), "isDraft": g.draft, "baseRefName": "main",
				"autoMergeRequest": g.autoMergeRequest(),
				"state":            g.prState(), "mergeable": "MERGEABLE", "headRefOid": g.head, "headRefName": "hyp/tsk_1",
				"updatedAt":               g.updatedAt,
				"closingIssuesReferences": map[string]any{"nodes": prCtx.LinkedIssues},
				"comments":                map[string]any{"nodes": prCtx.Comments},
				"reviewThreads":           map[string]any{"nodes": prCtx.ReviewThreads},
				"commits": map[string]any{"nodes": []any{map[string]any{"commit": map[string]any{
					"statusCheckRollup": map[string]any{"contexts": map[string]any{
						"pageInfo": map[string]any{"hasNextPage": false}, "nodes": contexts,
					}},
					"checkSuites": map[string]any{"nodes": suites},
				}}}},
			},
		}}})

		if len(g.held) > 0 {
			h := g.held[0]
			g.held = g.held[1:]

			g.mu.Unlock()
			close(h.arrived)
			<-h.release
			g.mu.Lock()
		}

		return resp, err
	}

	if parts := strings.Split(path, "/"); r.Method == http.MethodGet && len(parts) == 4 && parts[1] == "repos" {
		return g.repository(parts[2]+"/"+parts[3], auth)
	}

	// GET /repositories/{id}, which gh's --paginate follows (its Link header names repositories by id).
	if parts := strings.Split(path, "/"); r.Method == http.MethodGet && len(parts) == 3 && parts[1] == "repositories" {
		if id, err := strconv.ParseInt(parts[2], 10, 64); err == nil && id >= 1000 && id < 1000+int64(len(g.Repositories)) {
			return g.repository(g.Repositories[id-1000], auth)
		}
	}

	return answer(http.StatusNotFound, map[string]any{"message": "Not Found"})
}

// repository answers GET /repos/{owner}/{repo} as GitHub does for an installation token: the repository when the
// token reaches it, else 404, as GitHub hides a repository a token cannot see. Any other token reaches every one.
// g.mu is held.
func (g *GitHub) repository(name, auth string) (*http.Response, error) {
	token := strings.TrimPrefix(auth, "Bearer ")

	if scope, installation := g.reach[token]; installation {
		id := g.repositoryID(name)
		if id == 0 || (scope != nil && !slices.Contains(scope, id)) {
			return answer(http.StatusNotFound, map[string]any{"message": "Not Found"})
		}
	}

	return answer(http.StatusOK, map[string]any{
		"full_name": name, "allow_auto_merge": !g.noAutoMerge, "allow_merge_commit": true, "allow_squash_merge": true,
	})
}

// autoMergeRequest is the pull request's autoMergeRequest as GraphQL answers it: null when auto-merge is off. g.mu is
// held.
func (g *GitHub) autoMergeRequest() any {
	if g.autoMerge == "" {
		return nil
	}

	return map[string]any{"enabledAt": "2026-12-09T10:00:00Z"}
}

// autoMergeMutation answers enablePullRequestAutoMerge and disablePullRequestAutoMerge as GitHub does: the first is
// refused when RefuseAutoMerge says so, or when the pull request's head is not its expectedHeadOid. g.mu is held.
func (g *GitHub) autoMergeMutation(sent []byte, auth string) (*http.Response, error) {
	var asked struct {
		Query     string `json:"query"`
		Variables struct {
			Head   string `json:"head"`
			Method string `json:"method"`
		} `json:"variables"`
	}

	_ = json.Unmarshal(sent, &asked)
	by := author(auth).Login

	if strings.Contains(asked.Query, "disablePullRequestAutoMerge(") {
		g.autoMerge = ""
		g.autoMerges = append(g.autoMerges, "disable "+by)

		return answer(http.StatusOK, map[string]any{"data": map[string]any{
			"disablePullRequestAutoMerge": map[string]any{"clientMutationId": nil},
		}})
	}

	refusal := g.refuseAutoMerge
	if refusal == "" && asked.Variables.Head != g.head {
		refusal = "Head sha didn't match expected head sha"
	}

	if refusal != "" {
		return answer(http.StatusOK, map[string]any{
			"data":   map[string]any{"enablePullRequestAutoMerge": nil},
			"errors": []any{map[string]any{"type": "UNPROCESSABLE", "message": refusal}},
		})
	}

	g.autoMerge = asked.Variables.Head
	g.autoMerges = append(g.autoMerges, "enable "+asked.Variables.Head+" "+asked.Variables.Method+" "+by)

	return answer(http.StatusOK, map[string]any{"data": map[string]any{
		"enablePullRequestAutoMerge": map[string]any{"clientMutationId": nil},
	}})
}

// review makes a review on a pull request as GitHub's POST /repos/{owner}/{repo}/pulls/{n}/reviews does: by the
// App's account when an installation's token made it, else by the owner's; and the pull_request_review delivery
// GitHub sends the App for it. g.mu is held.
// The answer is gzipped when the request accepts it, as GitHub's API answers (Content-Encoding: gzip).
func (g *GitHub) review(path, auth string, sent []byte, gzipped bool) (*http.Response, error) {
	parts := strings.Split(path, "/")

	number, err := strconv.Atoi(parts[len(parts)-2])
	if err != nil || len(parts) != 7 {
		return answer(http.StatusNotFound, map[string]any{"message": "Not Found"})
	}

	var asked struct {
		Event    string        `json:"event"`
		Body     string        `json:"body"`
		CommitID string        `json:"commit_id"`
		Comments []LineComment `json:"comments"`
	}

	_ = json.Unmarshal(sent, &asked)

	for _, c := range asked.Comments {
		if g.outside[c.Path+":"+strconv.Itoa(c.Line)] {
			return answer(http.StatusUnprocessableEntity, map[string]any{
				"message": "Unprocessable Entity", "errors": []string{"Line could not be resolved"},
			})
		}
	}

	by := author(auth)

	id := int64(880 + len(g.reviews))
	state := map[string]string{"APPROVE": "approved", "REQUEST_CHANGES": "changes_requested"}[asked.Event]

	if state == "" {
		state = "commented"
	}

	for _, c := range asked.Comments {
		g.threads = append(g.threads, &Thread{
			ID: fmt.Sprintf("PRRT_%d", len(g.threads)+1), Number: number,
			Comments: []ThreadComment{{ID: g.commentID(), By: by, Body: c.Body}},
		})
	}

	made := Made{
		By: by, URL: ReviewURL(number, id), Event: ReviewAt(by, number, id, state, asked.Body, time.Now()),
		Number: number, Body: asked.Body, CommitID: asked.CommitID, Comments: asked.Comments,
	}
	g.reviews = append(g.reviews, made)

	resp, err := answer(http.StatusOK, map[string]any{
		"id": id, "html_url": made.URL, "state": strings.ToUpper(state), "user": person(by),
		"submitted_at": time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return nil, err
	}

	if gzipped {
		plain, _ := io.ReadAll(resp.Body)

		var packed bytes.Buffer

		zw := gzip.NewWriter(&packed)
		_, _ = zw.Write(plain)
		_ = zw.Close()

		resp.Body = io.NopCloser(bytes.NewReader(packed.Bytes()))
		resp.ContentLength = int64(packed.Len())
		resp.Header.Set("Content-Encoding", "gzip")
	}

	if len(g.heldReviews) > 0 {
		h := g.heldReviews[0]
		g.heldReviews = g.heldReviews[1:]

		g.mu.Unlock()
		close(h.arrived)
		<-h.release
		g.mu.Lock()
	}

	return resp, nil
}

// lineComments lists a pull request's review comments as GET /repos/{owner}/{repo}/pulls/{n}/comments does: every
// thread's comments, a reply naming its thread's first comment in in_reply_to_id. g.mu is held.
func (g *GitHub) lineComments(path string) (*http.Response, error) {
	number, _ := strconv.Atoi(strings.Split(path, "/")[5])

	list := []any{}

	for _, t := range g.threads {
		if t.Number != number {
			continue
		}

		for i, c := range t.Comments {
			comment := map[string]any{"id": c.ID, "body": c.Body, "user": person(c.By)}
			if i > 0 {
				comment["in_reply_to_id"] = t.Comments[0].ID
			}

			list = append(list, comment)
		}
	}

	return answer(http.StatusOK, list)
}

// replyRoot is the comment id a POST /repos/{owner}/{repo}/pulls/{n}/comments/{id}/replies answers, or 0.
func replyRoot(path string) int64 {
	parts := strings.Split(path, "/")
	if len(parts) != 9 || parts[6] != "comments" {
		return 0
	}

	root, _ := strconv.ParseInt(parts[7], 10, 64)

	return root
}

// reply answers a reply to a thread a review of the fake started; a reply to any other comment is only recorded
// (Posted), as the replies to a webhook's review comment are. g.mu is held.
func (g *GitHub) reply(path, auth string, sent []byte) (*http.Response, error) {
	root := replyRoot(path)
	t := g.threadOf(root)

	var body struct {
		Body string `json:"body"`
	}

	_ = json.Unmarshal(sent, &body)

	id := g.commentID()
	t.Comments = append(t.Comments, ThreadComment{ID: id, By: author(auth), Body: body.Body})

	return answer(http.StatusCreated, map[string]any{"id": id, "in_reply_to_id": root})
}

// reviewThreads answers the GraphQL read of a pull request's review threads: each thread's node id, whether it is
// resolved and its first comment's databaseId. g.mu is held.
func (g *GitHub) reviewThreads(sent []byte) (*http.Response, error) {
	var asked struct {
		Variables struct {
			Number int `json:"number"`
		} `json:"variables"`
	}

	_ = json.Unmarshal(sent, &asked)

	nodes := []any{}

	for _, t := range g.threads {
		if t.Number == asked.Variables.Number {
			nodes = append(nodes, map[string]any{
				"id": t.ID, "isResolved": t.Resolved,
				"comments": map[string]any{"nodes": []any{map[string]any{"databaseId": t.Comments[0].ID}}},
			})
		}
	}

	return answer(http.StatusOK, map[string]any{"data": map[string]any{"repository": map[string]any{
		"pullRequest": map[string]any{"reviewThreads": map[string]any{
			"pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil}, "nodes": nodes,
		}},
	}}})
}

// resolve answers the GraphQL mutation resolveReviewThread. g.mu is held.
func (g *GitHub) resolve(sent []byte) (*http.Response, error) {
	var asked struct {
		Variables struct {
			ID string `json:"id"`
		} `json:"variables"`
	}

	_ = json.Unmarshal(sent, &asked)

	for _, t := range g.threads {
		if t.ID == asked.Variables.ID {
			t.Resolved = true

			return answer(http.StatusOK, map[string]any{"data": map[string]any{
				"resolveReviewThread": map[string]any{"thread": map[string]any{"isResolved": true}},
			}})
		}
	}

	return answer(http.StatusOK, map[string]any{"errors": []any{map[string]any{"message": "no such thread"}}})
}

func answer(status int, body any) (*http.Response, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}

	return &http.Response{
		StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(string(raw))), ContentLength: int64(len(raw)),
	}, nil
}

// WorkflowRunCompleted is the body of a workflow_run delivery: the run on the head of pull request number of
// kl3inIT/hypomnema completed with conclusion.
func WorkflowRunCompleted(number int, conclusion string) []byte {
	raw, err := json.Marshal(map[string]any{
		"action": "completed", "installation": map[string]any{"id": Installation},
		"repository": map[string]any{"full_name": "kl3inIT/hypomnema"},
		"workflow_run": map[string]any{
			"head_sha": Head, "status": "completed", "conclusion": conclusion,
			"pull_requests": []any{map[string]any{"number": number, "head": map[string]any{"sha": Head}}},
		},
	})
	if err != nil {
		panic(err)
	}

	return raw
}

// PushWorkflowRunCompleted is the body of a workflow_run delivery for a run on a push to main of kl3inIT/hypomnema
// that completed at sha with conclusion (issue #1780). Its fields are those of CI's run 47048733681 on main's
// c124f205, as GitHub's API gave it on 2026-12-03: a push names no pull request.
func PushWorkflowRunCompleted(sha string, id int64, conclusion string) []byte {
	body := base()
	body["action"] = "completed"
	body["workflow_run"] = map[string]any{
		"id": id, "name": "CI", "node_id": "WFR_kwLOVk1e1c8AAAAK9FKz8Q", "head_branch": "main", "head_sha": sha,
		"path": ".github/workflows/ci.yml", "display_title": "Merge pull request #1778 from kl3inIT/hyp/tsk_1",
		"run_number": 2741, "event": "push", "status": "completed", "conclusion": conclusion,
		"workflow_id": 409993058, "check_suite_id": 127243652803, "url": fmt.Sprintf(
			"https://api.github.com/repos/kl3inIT/hypomnema/actions/runs/%d", id),
		"html_url": RunURL(id), "pull_requests": []any{}, "run_attempt": 1,
		"created_at": "2026-12-03T06:16:03Z", "updated_at": "2026-12-03T06:22:00Z",
		"head_commit": map[string]any{"id": sha, "message": "Merge pull request #1778"},
	}
	body["sender"] = person(Person{Login: "kl3inIT", ID: OwnerUserID})

	return encode(body)
}

// PushCheckSuiteCompleted is the body of a check_suite delivery for GitHub Actions' suite on a push to main of
// kl3inIT/hypomnema that completed at sha with conclusion (issue #1780), with the fields of suite 127243652803 on
// main's c124f205, as GitHub's API gave it on 2026-12-03.
func PushCheckSuiteCompleted(sha, before, conclusion string) []byte {
	body := base()
	body["action"] = "completed"
	body["check_suite"] = map[string]any{
		"id": 127243652803, "node_id": "CS_kwDOVk1e1c8AAAAdoFAOww", "head_branch": "main", "head_sha": sha,
		"status": "completed", "conclusion": conclusion, "before": before, "after": sha, "pull_requests": []any{},
		"app": map[string]any{"id": 15368, "slug": "github-actions"}, "latest_check_runs_count": 1,
		"created_at": "2026-12-03T06:16:03Z", "updated_at": "2026-12-03T06:22:00Z",
	}
	body["sender"] = person(Person{Login: "kl3inIT", ID: OwnerUserID})

	return encode(body)
}

// Person is who writes a comment or a review on GitHub: a login and GitHub's id of it, and the account's type, User
// or Bot.
type Person struct {
	Login string
	ID    int64
	Type  string
}

// Comment is an issue_comment or pull_request_review_comment created on kl3inIT/hypomnema: by whom, on which issue or
// pull request, its id and body, and the body of the issue or pull request it is on.
type Comment struct {
	By          Person
	Number      int
	PullRequest bool
	ID          int64
	Body        string
	IssueBody   string
	// Path and Line place a review comment in the diff; InReplyTo is the thread's first comment when it is a reply.
	Path      string
	Line      int
	InReplyTo int64
}

func person(p Person) map[string]any {
	if p.Type == "" {
		p.Type = "User"
	}

	return map[string]any{"login": p.Login, "id": p.ID, "type": p.Type}
}

func base() map[string]any {
	return map[string]any{
		"installation": map[string]any{"id": Installation},
		"repository":   map[string]any{"full_name": "kl3inIT/hypomnema", "id": 1000},
	}
}

func encode(body map[string]any) []byte {
	raw, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}

	return raw
}

// IssueComment is the body of an issue_comment delivery: c created on its issue or pull request.
func IssueComment(c Comment) []byte {
	body := base()
	issue := map[string]any{
		"number": c.Number, "title": "Make the store faster", "body": c.IssueBody,
		"html_url": fmt.Sprintf("https://github.com/kl3inIT/hypomnema/issues/%d", c.Number),
		"user":     person(Person{Login: "someone-else", ID: 999}),
	}

	if c.PullRequest {
		issue["pull_request"] = map[string]any{
			"html_url": fmt.Sprintf("https://github.com/kl3inIT/hypomnema/pull/%d", c.Number),
		}
		issue["html_url"] = fmt.Sprintf("https://github.com/kl3inIT/hypomnema/pull/%d", c.Number)
	}

	body["action"] = "created"
	body["issue"] = issue
	body["comment"] = map[string]any{
		"id": c.ID, "body": c.Body, "user": person(c.By),
		"html_url": fmt.Sprintf("%s#issuecomment-%d", issue["html_url"], c.ID),
	}
	body["sender"] = person(c.By)

	return encode(body)
}

// ReviewComment is the body of a pull_request_review_comment delivery: c created in the diff of its pull request.
func ReviewComment(c Comment) []byte {
	body := base()
	pr := pullRequest(c.Number, c.IssueBody)
	body["action"] = "created"
	body["pull_request"] = pr
	body["comment"] = map[string]any{
		"id": c.ID, "body": c.Body, "user": person(c.By), "path": c.Path, "line": c.Line, "in_reply_to_id": c.InReplyTo,
		"html_url": fmt.Sprintf("%s#discussion_r%d", pr["html_url"], c.ID),
	}
	body["sender"] = person(c.By)

	return encode(body)
}

// Review is the body of a pull_request_review delivery: a review submitted now by by on pull request number, with its
// id, state and body.
func Review(by Person, number int, id int64, state, text string) []byte {
	return ReviewAt(by, number, id, state, text, time.Now())
}

// ReviewAt is Review submitted at at.
func ReviewAt(by Person, number int, id int64, state, text string, at time.Time) []byte {
	body := base()
	pr := pullRequest(number, "")
	body["action"] = "submitted"
	body["pull_request"] = pr
	body["review"] = map[string]any{
		"id": id, "body": text, "state": state, "user": person(by),
		"html_url":     fmt.Sprintf("%s#pullrequestreview-%d", pr["html_url"], id),
		"submitted_at": at.UTC().Format(time.RFC3339),
	}
	body["sender"] = person(by)

	return encode(body)
}

// ReviewURL is the address of review id on pull request number of kl3inIT/hypomnema, as Review gives it.
func ReviewURL(number int, id int64) string {
	return fmt.Sprintf("https://github.com/kl3inIT/hypomnema/pull/%d#pullrequestreview-%d", number, id)
}

// PullRequestOpened is the body of a pull_request delivery: by opened pull request number with body.
func PullRequestOpened(by Person, number int, text string) []byte {
	body := base()
	pr := pullRequest(number, text)
	pr["user"] = person(by)
	body["action"] = "opened"
	body["pull_request"] = pr
	body["sender"] = person(by)

	return encode(body)
}

func pullRequest(number int, text string) map[string]any {
	return map[string]any{
		"number": number, "title": "Make the store faster", "body": text, "state": "open",
		"html_url": fmt.Sprintf("https://github.com/kl3inIT/hypomnema/pull/%d", number),
		"head":     map[string]any{"sha": Head, "ref": "hyp/tsk_1"},
	}
}
