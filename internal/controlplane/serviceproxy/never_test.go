package serviceproxy_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/serviceproxy"
)

// Scenario (issue #3089): the owner sets an action to never while a request for it waits on a chat's card, then
// approves the card. The request is refused as one made after he set it, and does not reach the service. With the
// answer left as it was, the approved request reaches it once.
func TestAnApprovalInAChatDoesNotOverrideANeverSetWhileItWaited(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		scope orchestration.ApprovalScope
		never bool
	}{
		"once":                {scope: orchestration.ScopeOnce, never: true},
		"for the session":     {scope: orchestration.ScopeSession, never: true},
		"the answer the same": {scope: orchestration.ScopeOnce},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t, time.Minute)
			ctx := t.Context()
			contentType, body := mail("minh@example.com", "One", "First.", 1)
			gmail := w.piTool("gmail.googleapis.com")

			answered := make(chan answer, 1)
			go func() { answered <- gmail.do(http.MethodPost, sendPath, contentType, body) }()

			asked := w.pending()

			if tc.never {
				require.NoError(t, w.svc.SetActionPolicy(ctx, "google", "work", "gmail.send", orchestration.PolicyNever))
			}

			_, err := w.proxy.Decide(ctx, asked.ID, true, tc.scope)
			require.NoError(t, err)

			got := <-answered

			if !tc.never {
				assert.Equal(t, http.StatusOK, got.Status)
				assert.Len(t, w.service.received(), 1)

				return
			}

			assert.Equal(t, http.StatusForbidden, got.Status)
			assert.Equal(t, serviceproxy.NeverMessage(asked.ActionName, "google:work"), got.message())
			assert.Empty(t, w.service.received())
			assert.Contains(t, w.logs.String(), "verdict="+serviceproxy.VerdictNever)
		})
	}
}

// Scenario (issue #3089): the same for a request held in a Routine's run.
func TestAnApprovalInARoutinesRunDoesNotOverrideANeverSetWhileItWaited(t *testing.T) {
	t.Parallel()

	for name, scope := range map[string]orchestration.ApprovalScope{
		"once": orchestration.ScopeOnce, "for the routine": orchestration.ScopeRoutine,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t, time.Minute)
			ctx := t.Context()

			routine, err := w.svc.Routines().PutRoutine(ctx, routinestore.RoutineSpec{
				Bot: orchestration.DefaultBotID, Name: "digest", Kind: routinestore.RoutineScript, Script: "digest.sh",
				ScriptText: "#!/bin/sh\ngws gmail +send\n", EveryMinutes: 60,
			}, routinestore.RoutineAuthor{})
			require.NoError(t, err)

			_, key := w.routineRun(routine.ID)

			gmail, refused := w.openAs("google", w.pi, "work", "gmail.googleapis.com", "", key)
			require.Zero(t, refused)

			contentType, body := mail("minh@example.com", "The digest", "Monday.", 1)
			answered := make(chan answer, 1)

			go func() { answered <- gmail.do(http.MethodPost, sendPath, contentType, body) }()

			asked := w.pending()
			require.Equal(t, routine.ID, asked.RoutineID)
			require.NoError(t, w.svc.SetActionPolicy(ctx, "google", "work", "gmail.send", orchestration.PolicyNever))

			// The run waits only runHold, and an answer after it finds the Approval expired.
			_, err = w.proxy.Decide(ctx, asked.ID, true, scope)
			require.NoError(t, err)

			got := <-answered
			assert.Equal(t, http.StatusForbidden, got.Status)
			assert.Equal(t, serviceproxy.NeverMessage(asked.ActionName, "google:work"), got.message())
			assert.Empty(t, w.service.received())
		})
	}
}

// Scenario (issue #3089): one GraphQL request comments and merges. The card asks for the merge, and while it waits
// the owner sets comments, the other action it names, to never. Approved, the request is still refused, whether the
// comment was allowed or asked about when it was made.
func TestAnApprovalDoesNotOverrideANeverSetForAnotherActionOfTheRequest(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		comments string
		scope    orchestration.ApprovalScope
	}{
		"the other allowed":   {comments: orchestration.PolicyAllow, scope: orchestration.ScopeOnce},
		"the other asks":      {comments: orchestration.PolicyAsk, scope: orchestration.ScopeOnce},
		"for the session too": {comments: orchestration.PolicyAsk, scope: orchestration.ScopeSession},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t, time.Minute)
			ctx := t.Context()

			_, err := w.svc.SetConnection(ctx, serviceproxy.GitHubID, "default", "", "conn-github-com-default", nil)
			require.NoError(t, err)
			_, err = w.svc.SetConnectionChats(ctx, serviceproxy.GitHubID, "default", true)
			require.NoError(t, err)

			set := func(action, policy string) {
				require.NoError(t, w.svc.SetActionPolicy(ctx, serviceproxy.GitHubID, "default", action, policy))
			}
			set("github.comments.create", tc.comments)

			gh, refused := w.openTo(serviceproxy.GitHubID, w.pi, "default", "api.github.com", w.chat)
			require.Zero(t, refused)

			both := graphqlBody(t, `mutation { addComment(input: {subjectId: "I_1", body: "hi"}) { clientMutationId } `+
				`mergePullRequest(input: {pullRequestId: "PR_1"}) { clientMutationId } }`)
			answered := make(chan answer, 1)

			go func() { answered <- gh.do(http.MethodPost, "/graphql", "application/json", both) }()

			asked := w.pending()

			other := "github.comments.create"
			if asked.Action == other {
				other = "github.pulls.merge"
			}

			action, ok := serviceproxy.CatalogOf(serviceproxy.GitHubID)
			require.True(t, ok)
			named, ok := action.Action(other)
			require.True(t, ok)
			set(other, orchestration.PolicyNever)

			_, err = w.proxy.Decide(ctx, asked.ID, true, tc.scope)
			require.NoError(t, err)

			got := <-answered
			assert.Equal(t, http.StatusForbidden, got.Status)
			connection := orchestration.Use(serviceproxy.GitHubID, "default")
			assert.Equal(t, serviceproxy.NeverMessage(named.Name, connection), got.message())
			assert.Empty(t, w.service.received())
		})
	}
}
