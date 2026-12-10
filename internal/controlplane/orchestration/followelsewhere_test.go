package orchestration

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
	"github.com/kl3inIT/hypomnema/internal/shared/githost"
)

// fakeGitLab answers the two GitLab calls the follower makes (githost.FindRequest): a merge request by its iid, and
// the open merge requests of a source branch.
type fakeGitLab struct {
	mu     sync.Mutex
	mrs    map[string]*fakeMR // by "<project path>!<iid>"
	asked  []string           // the project path of each read of a merge request
	tokens map[string]string  // the token each project takes, its Connection's; none takes any token
}

type fakeMR struct {
	branch, head, state, pipeline string
	author                        string
	createdAt                     time.Time
}

func (g *fakeGitLab) set(project string, iid int, mr fakeMR) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.mrs == nil {
		g.mrs = map[string]*fakeMR{}
	}

	g.mrs[project+"!"+strconv.Itoa(iid)] = &mr
}

// connect gives project a Connection whose token only it takes.
func (g *fakeGitLab) connect(project string) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.tokens == nil {
		g.tokens = map[string]string{}
	}

	g.tokens[project] = "token-of-" + project
}

// tokenOf is the token of the Connection of project, as the follower's RepoClient picks it by the followed
// repository; a project without a Connection gets the Run's repository's one.
func (g *fakeGitLab) tokenOf(project string) string {
	g.mu.Lock()
	defer g.mu.Unlock()

	if t, ok := g.tokens[project]; ok {
		return t
	}

	return "gl-token"
}

func (g *fakeGitLab) RoundTrip(r *http.Request) (*http.Response, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	answer := func(v any) (*http.Response, error) {
		body, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}

		return &http.Response{
			StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(string(body))),
		}, nil
	}

	project, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/v4/projects/"), "/merge_requests")
	if want, ok := g.tokens[project]; ok && r.Header.Get("Authorization") != "Bearer "+want {
		return &http.Response{StatusCode: http.StatusUnauthorized, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	}

	if iid := strings.TrimPrefix(rest, "/"); iid != "" {
		g.asked = append(g.asked, project)

		mr := g.mrs[project+"!"+iid]
		if mr == nil {
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		}

		resp := map[string]any{
			"state": mr.state, "has_conflicts": false, "sha": mr.head, "source_branch": mr.branch,
			"head_pipeline": map[string]any{"status": mr.pipeline},
		}
		if mr.author != "" {
			resp["author"] = map[string]any{"username": mr.author}
		}
		if !mr.createdAt.IsZero() {
			resp["created_at"] = mr.createdAt.UTC().Format(time.RFC3339)
		}

		return answer(resp)
	}

	found := []map[string]int{}

	for key, mr := range g.mrs {
		p, iid, _ := strings.Cut(key, "!")
		if p == project && mr.state == "opened" && mr.branch == r.URL.Query().Get("source_branch") {
			n, _ := strconv.Atoi(iid)
			found = append(found, map[string]int{"iid": n})
		}
	}

	return answer(found)
}

// gitLabWorld is a world whose Run is on a GitLab repository, read as the control plane's follower reads it
// (pullrequests.Follower.ReadPullRequest): by githost.FindRequest with the Task's branch and hint, and the token of
// the Connection of the repository the followed request names.
type gitLabWorld struct {
	*reviewWorld

	host *fakeGitLab
}

const (
	elsewhereHost = "git.example"
	cdpRepo       = "mobility/vmap-cdp"
	workerLogin   = "worker-bot"
)

func newGitLabWorld(t *testing.T) *gitLabWorld {
	t.Helper()

	w := &gitLabWorld{reviewWorld: newReviewWorld(t), host: &fakeGitLab{}}
	_, err := w.s.AddGitHost(t.Context(), elsewhereHost, githost.GitLab)
	require.NoError(t, err)
	_, err = w.s.SetConnection(t.Context(), elsewhereHost, DefaultConnection, workerLogin, "conn-"+elsewhereHost, nil)
	require.NoError(t, err)
	w.s.WithRepoAccess(repoAccessFunc(func(_ context.Context, _ githost.Kind, conn Connection, _ string) (bool, error) {
		return conn.Integration == elsewhereHost, nil
	}))

	w.run, err = w.s.CreateRun(t.Context(), NewRun{
		Objective: "Ship the BI design", CreatedBy: "pi", ChatID: w.chat, Repo: "https://" + elsewhereHost + "/" + cdpRepo,
	})
	require.NoError(t, err)

	return w
}

func (w *gitLabWorld) follow() {
	w.t.Helper()

	client := &http.Client{Transport: w.host}
	read := func(ctx context.Context, f FollowedRequest) (githost.Request, githost.RequestState, error) {
		return githost.FindRequest(ctx, client, f.Kind, f.Repo, f.Branch, f.Hint, w.host.tokenOf(f.Repo.Path))
	}
	require.NoError(w.t, w.s.FollowPullRequests(w.t.Context(), read, true))
}

func mrURL(project string, iid int) string {
	return "https://" + elsewhereHost + "/" + project + "/-/merge_requests/" + strconv.Itoa(iid)
}

// reviewsOf counts the reviewer Tasks of the Run that review url at head.
func (w *gitLabWorld) reviewsOf(url, head string) int {
	w.t.Helper()

	n := 0

	for _, r := range w.reviews() {
		if strings.HasPrefix(r.Spec, "Review pull request: "+url+"\nHead: "+head+"\n") {
			n++
		}
	}

	return n
}

// Scenario (issue #2278, case 2; zm, vmap-cdp!43): a narrow Task opens a merge request on a branch its worker named
// (docs/bi-design, not hyp/<task>), and a broad Task, with no push_branch and no continues, pushes to the same branch
// and names the same merge request. Its CI goes green. The merge request gets exactly one reviewer Task, and one more
// once a new head goes green, whichever Task's read sees it first.
func TestAMergeRequestTwoTasksPushedToGetsOneReviewerPerGreenHead(t *testing.T) {
	t.Parallel()

	w := newGitLabWorld(t)
	mr := mrURL(cdpRepo, 43)
	w.host.set(cdpRepo, 43, fakeMR{branch: "docs/bi-design", head: firstHead, state: "opened", pipeline: "running"})

	narrow := w.tasks(NewTask{Ref: "bi", Profile: "implementer", Kind: "narrow", Spec: "Write the BI design."})[0]
	_, c := w.start(narrow.ID)
	require.NoError(t, w.finish(c, withPR(success("Opened MR !43 on docs/bi-design."), mr)))

	w.advance(time.Minute)
	broad := w.tasks(NewTask{Ref: "bi-more", Profile: "implementer", Kind: "broad", Spec: "Apply the answers."})[0]
	_, c = w.start(broad.ID)
	require.NoError(t, w.finish(c, withPR(success("Pushed the answers to MR !43."), mr)))

	w.follow()
	assert.Empty(t, w.reviews(), "no review while its pipeline runs")

	w.host.set(cdpRepo, 43, fakeMR{branch: "docs/bi-design", head: firstHead, state: "opened", pipeline: "success"})

	// Past the window of a branch lookup too: the merge request named by the reports is still followed.
	for range 3 {
		w.follow()
		w.advance(lookUpWindow)
	}

	assert.Equal(t, 1, w.reviewsOf(mr, firstHead), "one reviewer Task for the green head")
	assert.Len(t, w.reviews(), 1)

	seen, err := w.s.read().ObservedHeadOfRequest(t.Context(), mr)
	require.NoError(t, err, "the head read is recorded")
	assert.Equal(t, firstHead, seen.Head)

	w.host.set(cdpRepo, 43, fakeMR{branch: "docs/bi-design", head: secondHead, state: "opened", pipeline: "success"})
	w.follow()
	w.follow()

	assert.Equal(t, 1, w.reviewsOf(mr, secondHead), "one reviewer Task for the new green head")
	assert.Equal(t, 1, w.reviewsOf(mr, firstHead))
}

// Scenario (issue #2278, case 1; zm, tsk_lzaxv5dn3khaas7cyte45s36le): a Task of a Run on mobility/vmap-cdp opens two
// merge requests in two other repositories of the same host and names both in its report. Each is read in its own
// repository with its own Connection's token, which no other repository takes, gets its reviewer Task once green, and is settled when it merges, as
// one in the Run's repository is.
func TestATasksMergeRequestsInOtherRepositoriesAreFollowedReviewedAndSettled(t *testing.T) {
	t.Parallel()

	const (
		infraRepo  = "mobility/infrastructure"
		deployRepo = "mobility/deployment"
	)

	w := newGitLabWorld(t)
	w.host.connect(cdpRepo)
	w.host.connect(infraRepo)
	w.host.connect(deployRepo)
	infra, deploy := mrURL(infraRepo, 57), mrURL(deployRepo, 1011)
	w.host.set(infraRepo, 57, fakeMR{branch: "feat/vault-nonprod-cdp-bi", head: firstHead, state: "opened",
		pipeline: "success"})
	w.host.set(deployRepo, 1011, fakeMR{branch: "feat/cdp-bi", head: secondHead, state: "opened",
		pipeline: "success"})

	task := w.tasks(NewTask{Ref: "vault", Profile: "implementer", Kind: "broad", Spec: "Add the Vault paths."})[0]
	_, c := w.start(task.ID)
	done := success("Both MRs are open and Ready.")
	done.Result.Evidence = []Evidence{{Kind: "merge_request", Ref: infra}, {Kind: "merge_request", Ref: deploy}}
	require.NoError(t, w.finish(c, done))

	w.follow()
	w.follow()

	assert.Equal(t, 1, w.reviewsOf(infra, firstHead), "the infrastructure MR gets its reviewer")
	assert.Equal(t, 1, w.reviewsOf(deploy, secondHead), "the deployment MR gets its reviewer")
	assert.Len(t, w.reviews(), 2)
	assert.Contains(t, w.host.asked, infraRepo, "read in its own repository")
	assert.Contains(t, w.host.asked, deployRepo, "read in its own repository")

	w.host.set(infraRepo, 57, fakeMR{branch: "feat/vault-nonprod-cdp-bi", head: firstHead, state: "merged",
		pipeline: "success"})
	w.follow()

	merged := func(url string) string {
		state, err := w.s.read().PullRequestLatestState(t.Context(), store.PullRequestLatestStateParams{
			RunID: nullString(w.run.ID), Url: url,
		})
		require.NoError(t, err)

		return state
	}
	assert.Equal(t, string(PullRequestMerged), merged(infra), "the merge is settled")
	assert.Empty(t, merged(deploy), "the other one is still followed")

	w.host.set(deployRepo, 1011, fakeMR{branch: "feat/cdp-bi", head: secondHead, state: "merged", pipeline: "success"})
	w.follow()
	assert.Equal(t, string(PullRequestMerged), merged(deploy))
}

// Scenario (review of PR #2290): a Task opens a merge request on its own branch in the Run's repository, the default
// the worker is told to use, and one in another repository of the host, and names only the second in its report.
// Both are found and each gets its reviewer once green.
func TestATasksBranchMergeRequestIsReviewedBesideOneItNamesInAnotherRepository(t *testing.T) {
	t.Parallel()

	const infraRepo = "mobility/infrastructure"

	w := newGitLabWorld(t)
	task := w.tasks(NewTask{Ref: "vault", Profile: "implementer", Kind: "broad", Spec: "Add the Vault paths."})[0]
	branch := TaskPushBranch(task.ID, "")
	here, infra := mrURL(cdpRepo, 44), mrURL(infraRepo, 57)
	w.host.set(cdpRepo, 44, fakeMR{branch: branch, head: firstHead, state: "opened", pipeline: "success"})
	w.host.set(infraRepo, 57, fakeMR{branch: "feat/vault", head: secondHead, state: "opened", pipeline: "success"})

	_, c := w.start(task.ID)
	done := success("Opened the CDP MR on my branch and " + infra + ".")
	done.Result.Evidence = []Evidence{{Kind: "merge_request", Ref: infra}}
	require.NoError(t, w.finish(c, done))

	w.follow()
	w.follow()

	assert.Equal(t, 1, w.reviewsOf(here, firstHead), "the merge request on the Task's branch gets its reviewer")
	assert.Equal(t, 1, w.reviewsOf(infra, secondHead), "the one in the other repository gets its reviewer")
	assert.Len(t, w.reviews(), 2)
}

// Scenario (issue #2278, case 1, as zm's stored reports look): a Task opens merge requests in two other repositories
// of the host during its dispatch under the worker's account and names them only in its finish summary, with no
// evidence. Even after the branch lookup window has expired with an empty lookup row, each gets its reviewer once
// green.
func TestMergeRequestsNamedOnlyInTheSummaryAreReviewed(t *testing.T) {
	t.Parallel()

	const (
		infraRepo  = "mobility/infrastructure"
		deployRepo = "mobility/deployment"
	)

	w := newGitLabWorld(t)
	infra, deploy := mrURL(infraRepo, 57), mrURL(deployRepo, 1011)

	task := w.tasks(NewTask{Ref: "vault", Profile: "implementer", Kind: "broad", Spec: "Add the Vault paths."})[0]
	d, c := w.start(task.ID)
	w.advance(time.Minute)
	w.host.set(infraRepo, 57, fakeMR{
		branch: "feat/vault", head: firstHead, state: "opened", pipeline: "success",
		author: workerLogin, createdAt: w.clock.Now(),
	})
	w.advance(time.Minute)
	w.host.set(deployRepo, 1011, fakeMR{
		branch: "feat/cdp-bi", head: secondHead, state: "opened", pipeline: "success",
		author: workerLogin, createdAt: w.clock.Now(),
	})
	w.advance(time.Minute)

	done := success("Both MRs are open and Ready: " + infra + " (Vault paths), and " + deploy + ".")
	done.Result.Evidence = nil
	require.NoError(t, w.finish(c, done))

	// Stored report shape on zm: an empty lookup row already exists from before the fix and is past lookUpWindow.
	require.NoError(t, w.s.write(t.Context(), func(q *store.Queries, now int64) error {
		return notePullRequestLookup(t.Context(), q, now, d.ID, "")
	}))
	w.advance(2 * lookUpWindow)

	w.follow()
	w.follow()

	assert.Equal(t, 1, w.reviewsOf(infra, firstHead))
	assert.Equal(t, 1, w.reviewsOf(deploy, secondHead))
	assert.Len(t, w.reviews(), 2)
}

// Scenario (review of PR #2290): a Task opens a merge request on its own branch, the default, and reports a commit
// as its evidence; its summary names its own and cites merge requests it did not open (another team's opened during
// the dispatch, and an older one opened by the same account before the Task started). Its own, found on its branch,
// gets a reviewer; the cited ones get none.
func TestAMergeRequestCitedInTheSummaryIsNotReviewed(t *testing.T) {
	t.Parallel()

	w := newGitLabWorld(t)
	const otherRepo = "mobility/other-team"

	own, citedOther, citedOld := mrURL(cdpRepo, 44), mrURL(otherRepo, 12), mrURL(otherRepo, 9)
	w.host.set(otherRepo, 9, fakeMR{
		branch: "feat/old", head: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", state: "opened", pipeline: "success",
		author: workerLogin, createdAt: w.clock.Now(),
	})
	w.advance(time.Hour)

	task := w.tasks(NewTask{Ref: "bi", Profile: "implementer", Kind: "broad", Spec: "Write the BI design."})[0]
	_, c := w.start(task.ID)
	w.advance(time.Minute)
	w.host.set(cdpRepo, 44, fakeMR{
		branch: TaskPushBranch(task.ID, ""), head: firstHead, state: "opened", pipeline: "success",
		author: workerLogin, createdAt: w.clock.Now(),
	})
	w.host.set(otherRepo, 12, fakeMR{
		branch: "team/other", head: secondHead, state: "opened", pipeline: "success",
		author: "teammate", createdAt: w.clock.Now(),
	})
	w.advance(time.Minute)

	done := success("Opened " + own + ", laid out as " + citedOther + " and " + citedOld + " are.")
	done.Result.Evidence = []Evidence{{Kind: "commit", Ref: firstHead}}
	require.NoError(t, w.finish(c, done))

	w.follow()
	w.follow()

	assert.Equal(t, 1, w.reviewsOf(own, firstHead))
	assert.Equal(t, 0, w.reviewsOf(citedOther, secondHead), "a teammate's MR cited in the summary is not reviewed")
	assert.Equal(t, 0, w.reviewsOf(citedOld, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"),
		"an older MR of the same account cited in the summary is not reviewed")
	assert.Len(t, w.reviews(), 1)
}

// Scenario (review of PR #2290): a stored report names a pre-existing merge request only in its summary, and reports
// the commit it pushed as evidence. Because the MR's head matches the Task's commit evidence, it is followed and
// reviewed even though the MR was created before the Task started by another author.
func TestSummaryOnlyMergeRequestMatchedByCommitEvidenceIsReviewed(t *testing.T) {
	t.Parallel()

	const infraRepo = "mobility/infrastructure"

	w := newGitLabWorld(t)
	infra := mrURL(infraRepo, 55)
	w.host.set(infraRepo, 55, fakeMR{
		branch: "feat/existing", head: firstHead, state: "opened", pipeline: "success",
		author: "teammate", createdAt: w.clock.Now(),
	})
	w.advance(time.Hour)

	task := w.tasks(NewTask{Ref: "infra", Profile: "implementer", Kind: "broad", Spec: "Update infra MR."})[0]
	_, c := w.start(task.ID)
	done := success("Pushed the fix to " + infra + ".")
	done.Result.Evidence = []Evidence{{Kind: "commit", Ref: firstHead}}
	require.NoError(t, w.finish(c, done))

	w.follow()
	w.follow()

	assert.Equal(t, 1, w.reviewsOf(infra, firstHead))
	assert.Len(t, w.reviews(), 1)
}

// Scenario (review of PR #2290): a report names two merge requests in its summary and one of them in its evidence.
// Only the evidence's is followed; finish refuses such a report, so the worker puts both in its evidence.
func TestOnlyTheEvidencesMergeRequestsAreReviewed(t *testing.T) {
	t.Parallel()

	const (
		infraRepo  = "mobility/infrastructure"
		deployRepo = "mobility/deployment"
	)

	w := newGitLabWorld(t)
	infra, deploy := mrURL(infraRepo, 57), mrURL(deployRepo, 1011)
	w.host.set(infraRepo, 57, fakeMR{branch: "feat/vault", head: firstHead, state: "opened", pipeline: "success"})
	w.host.set(deployRepo, 1011, fakeMR{branch: "feat/cdp-bi", head: secondHead, state: "opened", pipeline: "success"})

	task := w.tasks(NewTask{Ref: "vault", Profile: "implementer", Kind: "broad", Spec: "Add the Vault paths."})[0]
	_, c := w.start(task.ID)
	done := success("Both MRs are open and Ready: " + infra + " and " + deploy + ".")
	done.Result.Evidence = []Evidence{{Kind: "merge_request", Ref: infra}}
	require.NoError(t, w.finish(c, done))

	w.follow()
	w.follow()

	assert.Equal(t, 1, w.reviewsOf(infra, firstHead))
	assert.Equal(t, 0, w.reviewsOf(deploy, secondHead))
	assert.Len(t, w.reviews(), 1)
}

// Scenario (issue #2347, P1): two concurrent Tasks share one default GitLab Connection (same author) and overlap in
// time. Task A opens its own MR and cites Task B's MR (on B's push branch) and Task C's MR (on a custom branch C
// pushed via git_push) in its summary before B or C reports. Only A's own MR gets a reviewer under A; B's MR gets its
// reviewer only once B reports.
func TestConcurrentTaskCitedMergeRequestOnSharedAccountIsNotReviewed(t *testing.T) {
	t.Parallel()

	const (
		infraRepo  = "mobility/infrastructure"
		thirdHead  = "cccccccccccccccccccccccccccccccccccccccc"
		customHead = "feat/task-c-custom"
	)

	w := newGitLabWorld(t)
	tasks := w.tasks(
		NewTask{Ref: "task-a", Profile: "implementer", Kind: "broad", Spec: "Implement A."},
		NewTask{Ref: "task-b", Profile: "implementer", Kind: "broad", Spec: "Implement B."},
		NewTask{Ref: "task-c", Profile: "implementer", Kind: "broad", Spec: "Implement C."},
	)
	taskA, taskB, taskC := tasks[0], tasks[1], tasks[2]

	_, cA := w.start(taskA.ID)
	_, cB := w.start(taskB.ID)
	dC, _ := w.start(taskC.ID)

	w.advance(time.Minute)

	mrA := mrURL(cdpRepo, 101)
	mrB := mrURL(cdpRepo, 102)
	mrC := mrURL(infraRepo, 103)

	w.host.set(cdpRepo, 101, fakeMR{
		branch: TaskPushBranch(taskA.ID, ""), head: firstHead, state: "opened", pipeline: "success",
		author: workerLogin, createdAt: w.clock.Now(),
	})
	w.host.set(cdpRepo, 102, fakeMR{
		branch: TaskPushBranch(taskB.ID, ""), head: secondHead, state: "opened", pipeline: "success",
		author: workerLogin, createdAt: w.clock.Now(),
	})
	w.host.set(infraRepo, 103, fakeMR{
		branch: customHead, head: thirdHead, state: "opened", pipeline: "success",
		author: workerLogin, createdAt: w.clock.Now(),
	})

	// Task C pushed customHead at thirdHead via git_push before Task A finishes.
	require.NoError(t, w.s.write(t.Context(), func(q *store.Queries, now int64) error {
		return q.RecordPublishedHead(t.Context(), store.RecordPublishedHeadParams{
			DispatchID: dC.ID, Branch: customHead, Sha: nullString(thirdHead), Now: now,
		})
	}))

	w.advance(time.Minute)

	// Task A finishes before B or C reports, citing both B's and C's MRs in its summary.
	doneA := success("Opened " + mrA + "; depends on " + mrB + " and coordinates with " + mrC + ".")
	doneA.Result.Evidence = []Evidence{{Kind: "commit", Ref: firstHead}}
	require.NoError(t, w.finish(cA, doneA))

	w.follow()
	w.follow()

	assert.Equal(t, 1, w.reviewsOf(mrA, firstHead), "Task A's own MR gets a reviewer")
	assert.Equal(t, 0, w.reviewsOf(mrB, secondHead), "Task B's MR cited by A must not be reviewed under A")
	assert.Equal(t, 0, w.reviewsOf(mrC, thirdHead), "Task C's MR pushed by C and cited by A must not be reviewed under A")
	assert.Len(t, w.reviews(), 1)

	// Once Task B finishes and reports its own MR, it gets reviewed.
	doneB := success("Opened " + mrB + ".")
	doneB.Result.Evidence = []Evidence{{Kind: "commit", Ref: secondHead}}
	require.NoError(t, w.finish(cB, doneB))

	w.follow()
	w.follow()

	assert.Equal(t, 1, w.reviewsOf(mrB, secondHead), "Task B's MR gets its reviewer once B reports")
	assert.Len(t, w.reviews(), 2)
}
