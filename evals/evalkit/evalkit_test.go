package evalkit_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/evals/evalkit"
)

// Scenario: two agreeing samples decide a case; a split takes a third, and the case fails when half or more fail; a
// sample the gateway cannot run is tried again, then left ungraded.
func TestRunSamples(t *testing.T) {
	t.Parallel()

	seq := func(passes ...bool) func() (evalkit.Sample, error) {
		i := 0

		return func() (evalkit.Sample, error) {
			p := passes[i]
			i++

			return evalkit.Sample{Pass: p}, nil
		}
	}

	both := evalkit.RunSamples(t.Context(), 0, seq(true, true))
	assert.Equal(t, evalkit.Passed, both.Outcome)
	assert.Len(t, both.Samples, 2, "two that agree need no third")

	split := evalkit.RunSamples(t.Context(), 2, seq(true, false, false))
	assert.Equal(t, evalkit.Failed, split.Outcome)
	assert.Len(t, split.Samples, 3, "a split takes a third sample")

	saved := evalkit.RunSamples(t.Context(), 2, seq(false, true, true))
	assert.Equal(t, evalkit.Passed, saved.Outcome)

	failing := evalkit.RunSamples(t.Context(), 2, seq(false, false))
	assert.Equal(t, evalkit.Failed, failing.Outcome)

	calls := 0
	flaky := evalkit.RunSamples(t.Context(), 1, func() (evalkit.Sample, error) {
		calls++
		if calls == 1 {
			return evalkit.Sample{}, errors.New("503")
		}

		return evalkit.Sample{Pass: true}, nil
	})
	assert.Equal(t, evalkit.Passed, flaky.Outcome, "an error is tried once again")

	down := evalkit.RunSamples(t.Context(), 2, func() (evalkit.Sample, error) {
		return evalkit.Sample{}, errors.New("503")
	})
	assert.Equal(t, evalkit.Errored, down.Outcome, "a case none of whose samples ran is not scored")
}

// fakeChat answers each turn with the next scripted message and keeps what it was sent.
type fakeChat struct {
	replies []evalkit.Message
	sent    [][]evalkit.Message
}

func (f *fakeChat) Chat(_ context.Context, _ evalkit.Model, msgs []evalkit.Message, _ []evalkit.Tool,
) (evalkit.Message, evalkit.Usage, error) {
	f.sent = append(f.sent, msgs)
	if len(f.replies) == 0 {
		return evalkit.Message{Role: "assistant", Content: "done"}, evalkit.Usage{PromptTokens: 1}, nil
	}

	r := f.replies[0]
	f.replies = f.replies[1:]

	return r, evalkit.Usage{PromptTokens: 10, CompletionTokens: 2, CostUSD: 0.01}, nil
}

func callMsg(name, args string) evalkit.Message {
	var tc evalkit.ToolCall
	tc.ID, tc.Type = "c-"+name, "function"
	tc.Function.Name, tc.Function.Arguments = name, args

	return evalkit.Message{Role: "assistant", ToolCalls: []evalkit.ToolCall{tc}}
}

// Scenario: a scene answers a shell call by the first rule whose pattern matches its command, other calls by the
// default, and ends at the tool that ends the run; the history of the case comes first.
func TestPlay(t *testing.T) {
	t.Parallel()

	chat := &fakeChat{replies: []evalkit.Message{
		callMsg("bash", `{"command":"go test ./internal/gateway/..."}`),
		callMsg("bash", `{"command":"git status"}`),
		callMsg("finish", `{"summary":"done"}`),
		{Role: "assistant", Content: "never reached"},
	}}

	tr, err := evalkit.Play(t.Context(), chat, evalkit.Model{Model: "m"}, evalkit.Scene{
		System: "rules",
		Turns: []evalkit.Turn{
			{User: "task"},
			{Tool: "bash", Args: map[string]any{"command": "ls"}, Result: "a.go"},
		},
		Rules:   []evalkit.Rule{{Tool: "bash", Match: `^go test`, Result: "ok  internal/gateway 0.2s"}},
		Default: func(name string, _ map[string]any) string { return name + " default" },
		Ends:    []string{"finish"},
	})
	require.NoError(t, err)

	require.Len(t, tr.Calls, 3)
	assert.Equal(t, "ok  internal/gateway 0.2s", tr.Calls[0].Result)
	assert.Equal(t, "bash default", tr.Calls[1].Result)
	assert.True(t, tr.Ended)
	assert.Equal(t, 3, tr.Steps)
	assert.Equal(t, evalkit.Usage{PromptTokens: 30, CompletionTokens: 6, CostUSD: 0.03}, tr.Usage)
	assert.Equal(t, []string{"go test ./internal/gateway/...", "git status"}, tr.Commands())
	assert.Equal(t, 0, tr.FirstMatch(regexp.MustCompile(`go test`)))

	first := chat.sent[0]
	require.Len(t, first, 4, "system, the task, and the history's call with its answer")
	assert.Equal(t, "system", first[0].Role)
	assert.Equal(t, "bash", first[2].ToolCalls[0].Function.Name)
	assert.Equal(t, "a.go", first[3].Content)
}

// Scenario: the judge's reply is read when fenced or bare, and refused without a verdict.
// Scenario: a model's answer carries its reasoning; the next turn sends it back with the answer, as pi does, so a
// gateway that carries Claude's signed thinking is measured with it (#2528).
func TestPlaySendsTheReasoningBack(t *testing.T) {
	t.Parallel()

	first := callMsg("bash", `{"command":"ls"}`)
	first.ReasoningContent = "look first"
	first.ReasoningDetails = json.RawMessage(`[{"type":"reasoning.text","text":"look first","signature":"s"}]`)
	chat := &fakeChat{replies: []evalkit.Message{first}}

	_, err := evalkit.Play(t.Context(), chat, evalkit.Model{Model: "m"}, evalkit.Scene{
		Turns:   []evalkit.Turn{{User: "task"}},
		Default: func(string, map[string]any) string { return "ok" },
	})
	require.NoError(t, err)

	require.Len(t, chat.sent, 2)
	replayed := chat.sent[1][len(chat.sent[1])-2]
	assert.Equal(t, "assistant", replayed.Role)
	assert.Equal(t, "look first", replayed.ReasoningContent)
	assert.JSONEq(t, string(first.ReasoningDetails), string(replayed.ReasoningDetails))
}

func TestReadVerdict(t *testing.T) {
	t.Parallel()

	v, err := evalkit.ReadVerdict("```json\n{\"pass\": true, \"why\": \"names the bug\"}\n```")
	require.NoError(t, err)
	assert.Equal(t, evalkit.Verdict{Pass: true, Why: "names the bug"}, v)

	v, err = evalkit.ReadVerdict(`{"pass": false, "why": "no draft"}`)
	require.NoError(t, err)
	assert.False(t, v.Pass)

	_, err = evalkit.ReadVerdict("I think it passes.")
	require.Error(t, err)

	_, err = evalkit.ReadVerdict(`{"why": "unsure"}`)
	require.Error(t, err)
}

// Scenario: the routing as `roles routing --chains --json` prints it gives a role's models once each, in chain order,
// and the main Bot its model then its fallbacks.
func TestRoutingModels(t *testing.T) {
	t.Parallel()

	raw := `{"roles":[
	 {"role":"implementer","chains":[
	  {"kind":"broad","entries":[
	   {"provider":"claude-subscription","provider_kind":"claude_subscription","model":"claude-opus-5-5",
	    "effort":"medium"},
	   {"provider":"opencode-go","provider_kind":"opencode_go","model":"deepseek-v4.1-flash","effort":"low"}]},
	  {"kind":"quick","entries":[
	   {"provider":"opencode-go","provider_kind":"opencode_go","model":"deepseek-v4.1-flash","effort":"high"},
	   {"provider":"opencode-free","provider_kind":"opencode_free","model":"muse-ember-1.1-free"}]}]},
	 {"role":"reviewer","chains":[{"kind":"broad","entries":[{"provider":"codex-subscription","model":"gpt-6.2-sol"}]}]}]}`

	var r evalkit.Routing
	require.NoError(t, json.Unmarshal([]byte(raw), &r))

	got := r.Models("implementer")
	ids := make([]string, 0, len(got))
	for _, m := range got {
		ids = append(ids, m.ID())
	}

	assert.Equal(t, []string{
		"claude-subscription/claude-opus-5-5", "opencode-go/deepseek-v4.1-flash", "opencode-free/muse-ember-1.1-free",
	}, ids)
	assert.Equal(t, "low", got[1].Effort, "the first entry's effort")

	bot := evalkit.Bot{Provider: "claude-subscription", Model: "claude-opus-5-5",
		Fallbacks: []string{"antigravity-subscription/gemini-4-neon-high", "claude-subscription/claude-opus-5-5"}}
	bm := bot.Models()
	require.Len(t, bm, 2)
	assert.Equal(t, "claude-subscription/claude-opus-5-5", bm[0].ID())
	assert.Equal(t, "antigravity_subscription", bm[1].Kind)
}

// Scenario: a chat goes to the gateway's /v1/chat/completions with the key, the model's full name and its effort;
// a cost the gateway gives is kept, else the price book's is reckoned for a subscription model.
func TestGatewayChat(t *testing.T) {
	t.Parallel()

	var got map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v1/chat/completions", r.URL.Path)
		assert.Equal(t, "Bearer k", r.Header.Get("Authorization"))

		raw, _ := io.ReadAll(r.Body)
		assert.NoError(t, json.Unmarshal(raw, &got))

		if got["model"] == "opencode-free/muse-ember-1.1-free" {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"hi"}}],` +
				`"usage":{"prompt_tokens":100,"completion_tokens":5,"cost":0.25}}`))

			return
		}

		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[` +
			`{"id":"c1","type":"function","function":{"name":"bash","arguments":"{\"command\":\"ls\"}"}}]}}],` +
			`"usage":{"prompt_tokens":1000000,"completion_tokens":0}}`))
	}))
	t.Cleanup(srv.Close)

	gw := evalkit.Gateway{URL: srv.URL, Key: "k", HTTP: srv.Client()}

	msg, usage, err := gw.Chat(t.Context(), evalkit.ParseModel("opencode-free/muse-ember-1.1-free"),
		[]evalkit.Message{{Role: "user", Content: "hello"}}, nil)
	require.NoError(t, err)
	assert.Equal(t, "hi", msg.Content)
	assert.InDelta(t, 0.25, usage.CostUSD, 1e-9)

	m := evalkit.ParseModel("claude-subscription/claude-sonnet-5-5")
	m.Effort = "high"
	msg, usage, err = gw.Chat(t.Context(), m, []evalkit.Message{{Role: "user", Content: "hello"}},
		[]evalkit.Tool{{Name: "bash", Parameters: map[string]any{"type": "object"}}})
	require.NoError(t, err)
	assert.Equal(t, "high", got["reasoning_effort"])
	assert.Equal(t, "claude-subscription/claude-sonnet-5-5", got["model"])
	require.Len(t, msg.ToolCalls, 1)
	assert.Equal(t, "bash", msg.ToolCalls[0].Function.Name)
	assert.Positive(t, usage.CostUSD, "a million input tokens of Sonnet cost something at the API")
}

// Scenario: a report written to a file reads back; its summary scores each model on the cases it could run, and its
// comparison with a baseline names each case whose outcome changed.
func TestReport(t *testing.T) {
	t.Parallel()

	res := func(model, name, outcome string, prompt int) evalkit.Result {
		return evalkit.Result{Model: model, Case: name, Expect: "always", Sampled: evalkit.Sampled{
			Outcome: outcome, Usage: evalkit.Usage{PromptTokens: prompt},
			Samples: []evalkit.Sample{{Pass: outcome == evalkit.Passed}},
		}}
	}

	base := evalkit.Report{Eval: "worker", Results: []evalkit.Result{
		res("a/x", "c1", evalkit.Passed, 10), res("a/x", "c2", evalkit.Failed, 10),
	}}
	now := evalkit.Report{Eval: "worker", Results: []evalkit.Result{
		res("a/x", "c1", evalkit.Passed, 10), res("a/x", "c2", evalkit.Passed, 12),
		res("a/x", "c3", evalkit.Errored, 0),
	}}

	path, err := now.Write(filepath.Join(t.TempDir(), "r.json"))
	require.NoError(t, err)

	back, err := evalkit.ReadReport(path)
	require.NoError(t, err)

	scores := back.Scores()
	require.Len(t, scores, 1)
	assert.Equal(t, evalkit.Score{Model: "a/x", Passed: 2, Scored: 2, Errors: 1, PromptTokens: 22}, scores[0])
	assert.Contains(t, back.Summary(), "| a/x | 2/2 | 1 | 22 |")

	cmp := back.Compare(base)
	assert.Contains(t, cmp, "| a/x | 2 | 1/2 | 2/2 | c3 (before: not run, after: error) |")
	assert.Contains(t, cmp, "- a/x c2: fail → pass")
	assert.NotContains(t, cmp, "c3: not run", "a case the baseline did not run is named, not compared")
}

// Scenario (review of PR #2493): a later run in which a case could not be run (a quota 429) is compared on the cases
// both runs scored, and names the case left out, rather than setting 2/2 beside 1/1.
func TestCompareSameCases(t *testing.T) {
	t.Parallel()

	res := func(name, outcome string) evalkit.Result {
		return evalkit.Result{Model: "a/x", Case: name, Sampled: evalkit.Sampled{Outcome: outcome}}
	}

	base := evalkit.Report{Results: []evalkit.Result{res("c1", evalkit.Passed), res("c2", evalkit.Passed)}}
	now := evalkit.Report{Results: []evalkit.Result{res("c1", evalkit.Failed), res("c2", evalkit.Errored)}}

	cmp := now.Compare(base)
	assert.Contains(t, cmp, "| a/x | 1 | 1/1 | 0/1 | c2 (after: error) |")
	assert.NotContains(t, cmp, "2/2")

	missing := evalkit.Report{Results: []evalkit.Result{res("c1", evalkit.Passed)}}
	assert.Contains(t, missing.Compare(base), "| a/x | 1 | 1/1 | 1/1 | c2 (after: not run) |")
}

// Scenario (review of PR #2493): a sample whose run spent tokens and then failed (a gateway 502 on a later turn) is
// tried again, and its usage counts with the retry's.
func TestRunSamplesKeepsUsageOfRetries(t *testing.T) {
	t.Parallel()

	calls := 0
	s := evalkit.RunSamples(t.Context(), 1, func() (evalkit.Sample, error) {
		calls++
		tr := evalkit.Transcript{Usage: evalkit.Usage{PromptTokens: 100, CompletionTokens: 10, CostUSD: 0.01}}

		if calls == 1 {
			return evalkit.Sample{Transcript: tr}, errors.New("step 3: 502")
		}

		return evalkit.Sample{Pass: true, Transcript: tr, JudgeUsage: evalkit.Usage{PromptTokens: 100,
			CompletionTokens: 10, CostUSD: 0.01}}, nil
	})

	assert.Equal(t, evalkit.Passed, s.Outcome)
	assert.Equal(t, 300, s.Usage.PromptTokens)
	assert.Equal(t, 30, s.Usage.CompletionTokens)
	assert.InDelta(t, 0.03, s.Usage.CostUSD, 1e-9)
}

// Scenario (review of PR #2493): the main Bot's own instructions and memory are read at run time, from a file the
// person running the eval saved (`hypomnema bots prompt --json <main Bot> > f`) when one is named.
func TestLoadBotPersona(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "persona.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"instructions":"You are Hypo."}`), 0o600))

	got, err := evalkit.LoadBotPersona(t.Context(), &evalkit.Options{BotPersona: path})
	require.NoError(t, err)
	assert.JSONEq(t, `{"instructions":"You are Hypo."}`, string(got))
}

// Scenario (issue #2586): a live run stops at its -budget, read from the gateway cost its samples record. Once the
// cost reaches the limit no sample is started; a case none of whose samples ran is skipped, not an error, and the
// case's own samples stop there too.
func TestBudgetStopsSamples(t *testing.T) {
	t.Parallel()

	b := evalkit.NewBudget(0.05)
	calls := 0
	run := b.Run(func() (evalkit.Sample, error) {
		calls++

		return evalkit.Sample{Pass: true, Transcript: evalkit.Transcript{Usage: evalkit.Usage{CostUSD: 0.03}}}, nil
	})

	first := evalkit.RunSamples(t.Context(), 2, run)
	assert.Equal(t, evalkit.Passed, first.Outcome)
	assert.Len(t, first.Samples, 2)
	assert.InDelta(t, 0.06, b.Spent(), 1e-9)
	assert.True(t, b.Over())

	second := evalkit.RunSamples(t.Context(), 2, run)
	assert.Equal(t, evalkit.Skipped, second.Outcome, "no sample starts once the budget is spent")
	assert.Empty(t, second.Samples)
	assert.Equal(t, 2, calls)

	assert.False(t, evalkit.NewBudget(0).Over(), "0 is no limit")
}

// Scenario (issue #2586): a sample records its wall time, so a run reports time per review.
func TestSampleWallTime(t *testing.T) {
	t.Parallel()

	s := evalkit.RunSamples(t.Context(), 1, func() (evalkit.Sample, error) {
		time.Sleep(5 * time.Millisecond)

		return evalkit.Sample{Pass: true}, nil
	})
	assert.GreaterOrEqual(t, s.Samples[0].Seconds, 0.005)
}
