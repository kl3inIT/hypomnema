package agentapi_test

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/messaging"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/routinestore"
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
