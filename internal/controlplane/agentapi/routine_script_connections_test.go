package agentapi_test

import (
	"encoding/json"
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
	"github.com/kl3inIT/hypomnema/internal/shared/devicetool"
)

// Scenario (issues #2752, #2773, owner 2026-12-14 and 2026-12-15): a full Routine's script runs no model, so no
// message it reads is an instruction: its token gets what its Bot has, the owner's own Zalo account included, for
// reads, files and sends, whether it is a script Routine's run or a prompt Routine's check. The pi a check wakes,
// whose turn a model drives, and a Bot without the Connection, get nothing of it; a read Routine's check still only
// reads. The send from a script waits for the owner's approval as the Bot's pi's send does.
func TestAFullRoutinesScriptUsesItsBotsOwnAccountsAndItsWokenPiDoesNot(t *testing.T) {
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

	// started starts a run of a Routine and gives the run and the token of its script.
	started := func(bot string, spec routinestore.RoutineSpec) (string, string) {
		t.Helper()

		spec.Bot, spec.EveryMinutes = bot, 60
		routine, err := w.svc.Routines().PutRoutine(ctx, spec, routinestore.RoutineAuthor{})
		require.NoError(t, err)
		run, err := w.svc.RunRoutineNow(ctx, routine.ID)
		require.NoError(t, err)
		key, err := w.svc.AddRoutineToken(ctx, "pi", routine.ID)
		require.NoError(t, err)

		return run.Run.ID, key
	}
	token := func(bot string, spec routinestore.RoutineSpec) string {
		t.Helper()

		_, key := started(bot, spec)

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

	checkRun, checkKey := started(withZalo.ID, check)
	assert.Subset(t, toolNames(w.tools(checkKey)), []string{agenttool.ToolZaloMessages, agenttool.ToolZaloSend},
		"a full prompt Routine's check runs no model either (#2773)")
	status, text, isError = w.use(checkKey, agenttool.ToolZaloMessages, `{"chat":"120363@g.us"}`)
	require.Equal(t, http.StatusOK, status, text)
	require.False(t, isError, text)
	assert.Contains(t, text, `"ID": "m1"`)

	woken, err := w.svc.WakeRoutineRun(ctx, checkRun, "zalo:me 120363@g.us: 1 new\n")
	require.NoError(t, err)
	pi, err := w.svc.AddBotToken(ctx, "pi", woken.Run.ChatID, withZalo.ID)
	require.NoError(t, err)
	givenToPi(ctx, t, w.svc, woken.Run.ChatID)

	for _, tool := range []string{agenttool.ToolZaloMessages, agenttool.ToolZaloSend} {
		status, text, isError = w.use(pi, tool, `{"chat":"120363@g.us","text":"Hello"}`)
		assert.True(t, status != http.StatusOK || isError, "the pi its check woke is a model's turn: %s: %s", tool, text)
	}

	assert.Empty(t, w.whatsapp.sent)
	assert.Len(t, w.judge.asked, 1, "the woken pi's send was refused, not asked")

	read := check
	read.Name, read.Access = "watch", routinestore.AccessRead
	readKey := token(withZalo.ID, read)
	status, text, isError = w.use(readKey, agenttool.ToolZaloMessages, `{"chat":"120363@g.us"}`)
	require.Equal(t, http.StatusOK, status, text)
	require.False(t, isError, text)
	_, text, isError = w.use(readKey, agenttool.ToolZaloSend, `{"chat":"120363@g.us","text":"Hello"}`)
	assert.True(t, isError, text)
	assert.Contains(t, text, agenttool.ReadRunRefusal, "a read Routine's check still only reads")

	none := token(without.ID, routinestore.RoutineSpec{
		Name: "sync2", Kind: routinestore.RoutineScript, Script: "sync.sh", ScriptText: "#!/bin/sh\n",
	})
	assert.NotContains(t, toolNames(w.tools(none)), agenttool.ToolZaloMessages, "a Bot without the Connection")
	status, _, _ = w.use(none, agenttool.ToolZaloMessages, `{"chat":"120363@g.us"}`)
	assert.Equal(t, http.StatusNotFound, status)
}

// Scenario (review of PR #2756, issue #2773): a send from a full Routine's script, a script Routine's or a prompt
// Routine's check, is judged by the real service proxy, as production wires
// it (serve_init.go, WithJudge(proxy)). Its Approval is its Routine's run's, as a script's own Connection call through
// the proxy is: the card shows on that Routine's panel, the run waits for it, and an approval once given to one
// Routine's send is not taken by another Routine's same send that waits beside it.
func TestAFullRoutinesScriptSendAsksInItsOwnRun(t *testing.T) {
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

	// started runs a Routine of the Bot with a script and gives its run and its script's token.
	started := func(spec routinestore.RoutineSpec) (routinestore.Routine, string, string) {
		t.Helper()

		spec.Bot, spec.Script, spec.ScriptText, spec.EveryMinutes = bot.ID, "sync.sh", "#!/bin/sh\n", 60
		routine, err := w.svc.Routines().PutRoutine(ctx, spec, routinestore.RoutineAuthor{})
		require.NoError(t, err)
		run, err := w.svc.RunRoutineNow(ctx, routine.ID)
		require.NoError(t, err)
		key, err := w.svc.AddRoutineToken(ctx, "pi", routine.ID)
		require.NoError(t, err)

		return routine, run.Run.ID, key
	}
	first, firstRun, firstKey := started(routinestore.RoutineSpec{Name: "sync", Kind: routinestore.RoutineScript})
	// A full prompt Routine's check asks in its run as a script Routine's run does (issue #2773).
	second, secondRun, secondKey := started(routinestore.RoutineSpec{
		Name: "triage", Kind: routinestore.RoutinePrompt, Prompt: "Triage.",
	})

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

// Scenario (issue #2765): a full Routine's script (a script Routine's run or a full prompt Routine's check) obeys
// its Bot's tool switches (tools_off, preset, tools) as the Bot's pi does: a tool turned off on the Bot is neither
// listed nor reachable by its script, and the phone stays off unless the Bot turns it on.
func TestAFullRoutinesScriptObeysItsBotsToolSwitches(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	phone := &sharedPhone{}
	w := newWorldWith(t, 0, func(s *agentapi.Server) { s.WithDevice(phone) })

	integration := "zalo"
	w.connect(orchestration.Connection{
		Integration: integration, Label: "me", Account: "Owner", Secret: "conn-" + integration + "-me",
	})
	_, _, err := w.svc.AddToken(ctx, "pi", bearertoken.Coordinator)
	require.NoError(t, err)

	noSend, err := w.svc.PutBot(ctx, orchestration.Bot{
		Name:        "no-send",
		Connections: orchestration.AllowList{Limited: true, Names: []string{"zalo:me"}},
		AgentSpec:   orchestration.AgentSpec{ToolsOff: []string{agenttool.ToolZaloSend}},
	})
	require.NoError(t, err)

	reportOnly, err := w.svc.PutBot(ctx, orchestration.Bot{
		Name:        "report-only",
		Connections: orchestration.AllowList{Limited: true, Names: []string{"zalo:me"}},
		AgentSpec:   orchestration.AgentSpec{Preset: agenttool.PresetReport},
	})
	require.NoError(t, err)

	withPhone, err := w.svc.PutBot(ctx, orchestration.Bot{
		Name:      "with-phone",
		AgentSpec: orchestration.AgentSpec{Tools: []string{"phone"}},
	})
	require.NoError(t, err)

	tokenOf := func(bot string, spec routinestore.RoutineSpec) string {
		t.Helper()

		spec.Bot, spec.Script, spec.ScriptText, spec.EveryMinutes = bot, "sync.sh", "#!/bin/sh\n", 60
		routine, err := w.svc.Routines().PutRoutine(ctx, spec, routinestore.RoutineAuthor{})
		require.NoError(t, err)
		_, err = w.svc.RunRoutineNow(ctx, routine.ID)
		require.NoError(t, err)
		key, err := w.svc.AddRoutineToken(ctx, "pi", routine.ID)
		require.NoError(t, err)

		return key
	}

	// Both a script Routine's run and a full prompt Routine's check obey tools_off.
	for _, tc := range []struct {
		name string
		spec routinestore.RoutineSpec
	}{
		{"script routine", routinestore.RoutineSpec{Name: "sync", Kind: routinestore.RoutineScript}},
		{"full prompt check", routinestore.RoutineSpec{
			Name: "triage", Kind: routinestore.RoutinePrompt, Prompt: "Triage.",
		}},
	} {
		key := tokenOf(noSend.ID, tc.spec)
		listed := toolNames(w.tools(key))
		assert.Contains(t, listed, agenttool.ToolZaloMessages, "%s keeps tools not turned off", tc.name)
		assert.NotContains(t, listed, agenttool.ToolZaloSend, "%s omits tools_off", tc.name)

		status, text, isError := w.use(key, agenttool.ToolZaloMessages, `{"chat":"120363@g.us"}`)
		require.Equal(t, http.StatusOK, status, "%s: %s", tc.name, text)
		assert.False(t, isError, "%s: %s", tc.name, text)

		status, _, _ = w.use(key, agenttool.ToolZaloSend, `{"chat":"120363@g.us","text":"Hello"}`)
		assert.Equal(t, http.StatusNotFound, status, "%s refuses tools_off", tc.name)

		// Default preset keeps phone off, as for the Bot's pi.
		assert.NotContains(t, w.listedOn(agenttool.PathDeviceTools, key), devicetool.Screen,
			"%s omits phone when the Bot has phone off", tc.name)
		status, _ = w.call(http.MethodPost, agenttool.PathDeviceCall, key,
			agenttool.BrowserCall{Tool: devicetool.Screen, Arguments: json.RawMessage(`{}`)})
		assert.Equal(t, http.StatusNotFound, status, "%s refuses phone when the Bot has phone off", tc.name)
	}

	assert.Empty(t, w.judge.asked, "switched-off sends never reach the approval judge")
	assert.Empty(t, w.whatsapp.sent)
	assert.Empty(t, phone.calls)

	// A restricted preset also applies to a full Routine's script.
	reportKey := tokenOf(reportOnly.ID, routinestore.RoutineSpec{Name: "report", Kind: routinestore.RoutineScript})
	reportListed := toolNames(w.tools(reportKey))
	assert.NotContains(t, reportListed, agenttool.ToolZaloMessages)
	assert.NotContains(t, reportListed, agenttool.ToolZaloSend)
	status, _, _ := w.use(reportKey, agenttool.ToolZaloMessages, `{"chat":"120363@g.us"}`)
	assert.Equal(t, http.StatusNotFound, status)

	// Turning phone on for the Bot turns it on for its script Routine too.
	phoneKey := tokenOf(withPhone.ID, routinestore.RoutineSpec{Name: "phone-sync", Kind: routinestore.RoutineScript})
	assert.Contains(t, w.listedOn(agenttool.PathDeviceTools, phoneKey), devicetool.Screen)
	status, _ = w.call(http.MethodPost, agenttool.PathDeviceCall, phoneKey,
		agenttool.BrowserCall{Tool: devicetool.Screen, Arguments: json.RawMessage(`{}`)})
	assert.Equal(t, http.StatusOK, status)
	assert.Len(t, phone.calls, 1)
}
