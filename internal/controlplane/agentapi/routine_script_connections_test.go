package agentapi_test

import (
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/messaging"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/serviceproxy"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// Scenario (issue #2752, owner 2026-12-14): a script Routine runs no model, so no message it reads is an instruction:
// its token gets what its Bot has, the owner's own Zalo account included, for reads, files and sends. A prompt
// Routine's run and its check script, and a Bot without the Connection, get nothing of it. The send from the
// script waits for the owner's approval as the Bot's pi's send does.
func TestAScriptRoutineUsesItsBotsOwnAccountsAndAPromptRoutineDoesNot(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx := t.Context()

	photo := filepath.Join(t.TempDir(), "photo.txt")
	require.NoError(t, os.WriteFile(photo, []byte("hello"), 0o600))
	w.whatsapp.files = map[string]messaging.Media{"m1": {Path: photo, MimeType: "text/plain"}}

	integration := "zalo"
	w.connect(orchestration.Connection{
		Integration: integration, Label: "me", Account: "Owner", Secret: "conn-" + integration + "-me",
	})
	_, _, err := w.svc.AddToken(ctx, "pi", bearertoken.Coordinator)
	require.NoError(t, err)

	withZalo, err := w.svc.PutBot(ctx, orchestration.Bot{
		Name: "support", Connections: orchestration.AllowList{Limited: true, Names: []string{"zalo:me"}},
	})
	require.NoError(t, err)
	without, err := w.svc.PutBot(ctx, orchestration.Bot{
		Name: "plain", Connections: orchestration.AllowList{Limited: true, Names: []string{"notion:work"}},
	})
	require.NoError(t, err)

	// token starts a run of a Routine and gives the token of its script.
	token := func(bot string, spec routinestore.RoutineSpec) string {
		t.Helper()

		spec.Bot, spec.EveryMinutes = bot, 60
		routine, err := w.svc.Routines().PutRoutine(ctx, spec, routinestore.RoutineAuthor{})
		require.NoError(t, err)
		_, err = w.svc.RunRoutineNow(ctx, routine.ID)
		require.NoError(t, err)
		key, err := w.svc.AddRoutineToken(ctx, "pi", routine.ID)
		require.NoError(t, err)

		return key
	}
	script := routinestore.RoutineSpec{
		Name: "sync", Kind: routinestore.RoutineScript, Script: "sync.sh", ScriptText: "#!/bin/sh\n",
	}
	check := routinestore.RoutineSpec{
		Name: "triage", Kind: routinestore.RoutinePrompt, Prompt: "Triage.", Script: "check.sh", ScriptText: "#!/bin/sh\n",
	}

	run := token(withZalo.ID, script)
	assert.Subset(t, toolNames(w.tools(run)), []string{agenttool.ToolZaloMessages, agenttool.ToolZaloMedia})

	status, text, isError := w.use(run, agenttool.ToolZaloMessages, `{"chat":"120363@g.us"}`)
	require.Equal(t, http.StatusOK, status, text)
	require.False(t, isError, text)
	assert.Contains(t, text, `"ID": "m1"`)

	status, text, isError = w.use(run, agenttool.ToolZaloMedia, `{"chat":"120363@g.us","message":"m1"}`)
	require.Equal(t, http.StatusOK, status, text)
	require.False(t, isError, text)
	assert.Contains(t, text, photo)

	status, text, isError = w.use(run, agenttool.ToolZaloSend, `{"chat":"120363@g.us","text":"Hello"}`)
	require.Equal(t, http.StatusOK, status, text)
	assert.True(t, isError)
	assert.Contains(t, text, "Waiting for the owner's approval", "a send from a script is held as the pi's is")
	assert.Empty(t, w.whatsapp.sent)
	require.Len(t, w.judge.asked, 1)
	assert.Equal(t, "zalo.send", w.judge.asked[0].Action)
	assert.True(t, w.judge.asked[0].Caller.Coordinator)
	assert.Equal(t, withZalo.ID, w.judge.asked[0].Caller.Bot)

	checkKey := token(withZalo.ID, check)
	assert.NotContains(t, toolNames(w.tools(checkKey)), agenttool.ToolZaloMessages, "a prompt Routine's check")
	status, _, _ = w.use(checkKey, agenttool.ToolZaloMessages, `{"chat":"120363@g.us"}`)
	assert.Equal(t, http.StatusNotFound, status)

	none := token(without.ID, routinestore.RoutineSpec{
		Name: "sync2", Kind: routinestore.RoutineScript, Script: "sync.sh", ScriptText: "#!/bin/sh\n",
	})
	assert.NotContains(t, toolNames(w.tools(none)), agenttool.ToolZaloMessages, "a Bot without the Connection")
	status, _, _ = w.use(none, agenttool.ToolZaloMessages, `{"chat":"120363@g.us"}`)
	assert.Equal(t, http.StatusNotFound, status)
}

// Scenario (review of PR #2756): a send from a script Routine is judged by the real service proxy, as production wires
// it (serve_init.go, WithJudge(proxy)). Its Approval is its Routine's run's, as a script's own Connection call through
// the proxy is: the card shows on that Routine's panel, the run waits for it, and an approval once given to one
// Routine's send is not taken by another Routine's same send that waits beside it.
func TestAScriptRoutinesSendAsksInItsOwnRun(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	var agents *agentapi.Server
	w := newWorldWith(t, 0, func(api *agentapi.Server) { agents = api })
	proxy, err := serviceproxy.New(serviceproxy.Config{
		Agents: agents, Store: w.svc, Logger: slog.New(slog.DiscardHandler), Hold: 200 * time.Millisecond,
	})
	require.NoError(t, err)
	agents.WithJudge(proxy)

	integration := "zalo"
	w.connect(orchestration.Connection{
		Integration: integration, Label: "me", Account: "Owner", Secret: "conn-" + integration + "-me",
	})
	_, _, err = w.svc.AddToken(ctx, "pi", bearertoken.Coordinator)
	require.NoError(t, err)
	bot, err := w.svc.PutBot(ctx, orchestration.Bot{
		Name: "support", Connections: orchestration.AllowList{Limited: true, Names: []string{"zalo:me"}},
	})
	require.NoError(t, err)

	// started runs a script Routine of the Bot and gives its run and its script's token.
	started := func(name string) (routinestore.Routine, string, string) {
		t.Helper()

		routine, err := w.svc.Routines().PutRoutine(ctx, routinestore.RoutineSpec{
			Bot: bot.ID, Name: name, Kind: routinestore.RoutineScript, Script: "sync.sh", ScriptText: "#!/bin/sh\n",
			EveryMinutes: 60,
		}, routinestore.RoutineAuthor{})
		require.NoError(t, err)
		run, err := w.svc.RunRoutineNow(ctx, routine.ID)
		require.NoError(t, err)
		key, err := w.svc.AddRoutineToken(ctx, "pi", routine.ID)
		require.NoError(t, err)

		return routine, run.Run.ID, key
	}
	first, firstRun, firstKey := started("sync")
	second, secondRun, secondKey := started("sync2")

	type sent struct {
		text    string
		isError bool
	}

	// sending sends the same message from a script, which waits in its run until the owner answers.
	sending := func(key string) <-chan sent {
		done := make(chan sent, 1)

		go func() {
			_, text, isError := w.use(key, agenttool.ToolZaloSend, `{"chat":"120363@g.us","text":"Hello"}`)
			done <- sent{text, isError}
		}()

		return done
	}

	// asked is the Approval a Routine's panel lists: GET /approvals?routine_id=<id> (clientapi/approvals.go).
	asked := func(routineID string) orchestration.Approval {
		t.Helper()

		var listed []orchestration.Approval

		require.Eventually(t, func() bool {
			found, err := w.svc.ListApprovals(ctx, orchestration.ApprovalFilter{RoutineID: routineID})
			listed = found

			return err == nil && len(found) == 1
		}, 10*time.Second, 10*time.Millisecond, "routine %s's panel lists its send", routineID)

		return listed[0]
	}

	firstDone := sending(firstKey)
	firstAsked := asked(first.ID)
	secondDone := sending(secondKey)
	secondAsked := asked(second.ID)

	assert.Equal(t, "zalo.send", firstAsked.Action)
	assert.Equal(t, firstRun, firstAsked.RoutineRunID)
	assert.Empty(t, firstAsked.ChatID)
	assert.Equal(t, secondRun, secondAsked.RoutineRunID)
	assert.NotEqual(t, firstAsked.ID, secondAsked.ID)

	waiting, err := w.svc.Routines().GetRoutineRun(ctx, firstRun)
	require.NoError(t, err)
	assert.Equal(t, routinestore.RunWaiting, waiting.State, "the run waits for the owner while its send does")

	_, err = proxy.Decide(ctx, firstAsked.ID, true, orchestration.ScopeOnce)
	require.NoError(t, err)

	got := <-firstDone
	assert.False(t, got.isError, got.text)
	assert.Len(t, w.whatsapp.sent, 1)

	select {
	case got := <-secondDone:
		t.Fatalf("the other Routine's send ran on the first one's approval: %s", got.text)
	case <-time.After(300 * time.Millisecond):
	}

	_, err = proxy.Decide(ctx, secondAsked.ID, false, orchestration.ScopeOnce)
	require.NoError(t, err)

	got = <-secondDone
	assert.True(t, got.isError, got.text)
	assert.Len(t, w.whatsapp.sent, 1)
}
