package eval_test

import (
	"context"
	"encoding/json"
	"flag"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/evals/evalkit"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/memorystore"
	"github.com/kl3inIT/hypomnema/internal/controlplane/secretary/eval"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// opts are the evals' shared flags (evals/evalkit, issue #945), after `-args`: -case, -samples, -model, -out and
// -baseline apply to TestTriageEval; -model also to TestTriageDecisionEval.
var opts *evalkit.Options

func TestMain(m *testing.M) {
	if eval.MaybeRunMCPBridge() {
		os.Exit(0)
	}

	opts = evalkit.Flags(flag.CommandLine)

	os.Exit(m.Run())
}

// TestTriageCasesContract runs in CI (no model) against the real in-process control plane: every case in
// testdata/triage-cases.json runs through the real inbox.TriageCheck, wakes a real read-only Routine run to build
// the real promptNotice + memorystore.TopicList, and verifies seeded Inbox items and unseen filters.
func TestTriageCasesContract(t *testing.T) {
	t.Parallel()

	cases, err := eval.LoadCases(eval.DefaultCasesPath())
	require.NoError(t, err)
	require.Len(t, cases, 39)

	for _, c := range cases {
		layouts := []string{eval.LayoutToday}
		if c.Layouts != nil {
			layouts = []string{eval.LayoutToday, eval.LayoutSplit}
		}

		for _, layout := range layouts {
			t.Run(c.Name+"/"+layout, func(t *testing.T) {
				t.Parallel()

				ctx := t.Context()
				w := eval.NewWorld(t, c, layout)

				// Verify pre-check wakes the Bot and hides every unseen word.
				got, err := w.RunCheck(ctx, nil, 0)
				require.NoError(t, err)
				assert.True(t, got.Wake, "case messages should wake the Bot:\n%s", got.Text)

				for _, word := range c.Expect.Unseen {
					assert.NotContains(t, got.Text, word, "pre-check should skip %q", word)
				}

				// Verify seeded item IDs match the case fixture.
				items, err := w.Items(ctx)
				require.NoError(t, err)
				itemIDs := make(map[string]bool, len(items))
				for _, it := range items {
					itemIDs[it.ID] = true
				}

				for _, want := range c.Items {
					assert.True(t, itemIDs[want.ID], "seeded item %q should exist in real inboxstore", want.ID)
				}

				// Wake the real Routine run and verify promptNotice + memorystore.TopicList.
				_, _, prompt, err := w.Wake(ctx, got.Text)
				require.NoError(t, err)
				assert.Contains(t, prompt, "in read-only mode")
				assert.Contains(t, prompt, strings.TrimRight(got.Text, "\n"))

				notes, err := w.Notes(ctx)
				require.NoError(t, err)

				var topics []memorystore.Topic
				for path, text := range notes {
					if strings.HasPrefix(path, "context/") && path != "context/owner.md" {
						topics = append(topics, memorystore.Topic{Path: memorystore.Root + "/" + path, Text: text})
					}
				}

				wantTopics := memorystore.TopicList(topics)
				if wantTopics != "" {
					assert.Contains(t, prompt, wantTopics, "real promptNotice must include memorystore.TopicList")
				}
			})
		}
	}
}

// TestTriageServerToolContracts exercises the real agentapi tools available to a read-only triage run (no model):
// inbox_add idempotency keys, inbox_done evidence rules (owner/person/bot), inbox_update (waiting_on 48h default and
// why_open=promised), and memory (read-run add-only gate and 8,192-byte limit).
func TestTriageServerToolContracts(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	c := eval.Case{
		Name:  "server tool contracts",
		Since: "2026-11-26T01:55:00Z",
		Chat:  &eval.CaseChat{Service: "zalo", ID: "g_nova", Name: "[NOVA] Team", Kind: "group"},
		Items: []eval.CaseItem{
			{
				ID:      "tdo_owner_done",
				Title:   "Send weekly report",
				State:   "open",
				WhyOpen: "asked_directly",
				Source: &eval.CaseSource{
					Kind: "zalo", ID: "g_nova", Account: "main",
					Quote: "please send the report",
					Ref:   &eval.CaseLink{Kind: "zalo_message", Ref: "z_ask"},
				},
				CreatedBy: eval.CaseActor{Kind: "bot", ID: "bot_main"},
			},
			{
				ID:      "tdo_person_done",
				Title:   "Wait on Lan for invoice",
				State:   "open",
				WhyOpen: "asked_directly",
				Source: &eval.CaseSource{
					Kind: "zalo", ID: "g_nova", Account: "main",
					Quote: "Lan will send invoice",
					Ref:   &eval.CaseLink{Kind: "zalo_message", Ref: "z_ask"},
				},
				CreatedBy: eval.CaseActor{Kind: "bot", ID: "bot_main"},
			},
			{
				ID:      "tdo_promote",
				Title:   "Check Q4 numbers",
				State:   "open",
				WhyOpen: "asked_directly",
				Source: &eval.CaseSource{
					Kind: "zalo", ID: "g_nova", Account: "main",
					Quote: "can you check Q4 numbers?",
					Ref:   &eval.CaseLink{Kind: "zalo_message", Ref: "z_ask"},
				},
				CreatedBy: eval.CaseActor{Kind: "bot", ID: "bot_main"},
			},
		},
		Messages: []eval.CaseMessage{
			{
				ID: "z_ask", At: "2026-11-25T02:00:00Z", Sender: "u_lan", SenderName: "Lan",
				Text: "can you send the report?",
			},
			{
				ID: "z_owner_sent", At: "2026-11-26T02:00:00Z", Sender: "u_me", SenderName: "Quân", FromMe: true,
				Text: "Sent the report here: https://example.com/r",
			},
			{
				ID: "z_lan_done", At: "2026-11-26T02:05:00Z", Sender: "u_lan", SenderName: "Lan", FromMe: false,
				Text: "I sent the invoice to finance.",
			},
		},
		Context: "- Lan: finance lead.\n",
	}

	w := eval.NewWorld(t, c, eval.LayoutToday)
	piToken, _, _, err := w.Wake(ctx, "- zalo:main [NOVA] Team: 2 new")
	require.NoError(t, err)

	t.Run("inbox_add idempotency keys", func(t *testing.T) {
		t.Parallel()
		req := map[string]any{
			"key":      "idem-1",
			"title":    "Reply to Lan",
			"why_open": "asked_directly",
			"source":   map[string]any{"kind": "zalo", "account": "main", "chat": "g_nova"},
			"quote":    "can you send the report?",
			"message":  map[string]any{"kind": "zalo_message", "ref": "z_ask"},
		}
		_, text1, isErr1, err := w.CallTool(ctx, piToken, agenttool.ToolInboxAdd, req)
		require.NoError(t, err)
		require.False(t, isErr1, text1)

		var first struct {
			ID string `json:"id"`
		}
		require.NoError(t, json.Unmarshal([]byte(text1), &first))
		require.NotEmpty(t, first.ID)

		// Same key + same payload returns the exact same item.
		_, text2, isErr2, err := w.CallTool(ctx, piToken, agenttool.ToolInboxAdd, req)
		require.NoError(t, err)
		require.False(t, isErr2, text2)

		var second struct {
			ID string `json:"id"`
		}
		require.NoError(t, json.Unmarshal([]byte(text2), &second))
		assert.Equal(t, first.ID, second.ID)

		// Same key + different payload is refused as a conflict.
		req["title"] = "Different title"
		_, text3, isErr3, err := w.CallTool(ctx, piToken, agenttool.ToolInboxAdd, req)
		require.NoError(t, err)
		assert.True(t, isErr3, "reused key with different payload must fail")
		assert.Contains(t, strings.ToLower(text3), "conflict")
	})

	t.Run("inbox_done owner person and bot evidence rules", func(t *testing.T) {
		t.Parallel()
		// Bot cannot close an open item as its own work (not doing).
		_, text, isErr, err := w.CallTool(ctx, piToken, agenttool.ToolInboxDone, map[string]any{
			"id":     "tdo_owner_done",
			"reason": "done",
		})
		require.NoError(t, err)
		assert.True(t, isErr, text)

		// Owner evidence: for_owner with a real message sent by the owner succeeds.
		_, text, isErr, err = w.CallTool(ctx, piToken, agenttool.ToolInboxDone, map[string]any{
			"id":        "tdo_owner_done",
			"for_owner": true,
			"reason":    "Owner sent the report link",
			"evidence": []map[string]any{
				{"kind": "zalo_sent", "account": "main", "chat": "g_nova", "ref": "z_owner_sent"},
			},
		})
		require.NoError(t, err)
		assert.False(t, isErr, text)

		// Person evidence: done_by with Lan's message succeeds.
		_, text, isErr, err = w.CallTool(ctx, piToken, agenttool.ToolInboxDone, map[string]any{
			"id":      "tdo_person_done",
			"done_by": "Lan",
			"reason":  "Lan wrote: I sent the invoice to finance.",
			"evidence": []map[string]any{
				{"kind": "zalo_message", "account": "main", "chat": "g_nova", "ref": "z_lan_done"},
			},
		})
		require.NoError(t, err)
		assert.False(t, isErr, text)
	})

	t.Run("inbox_update why_open promised and waiting_on 48h default", func(t *testing.T) {
		t.Parallel()
		// Promote asked_directly -> promised.
		_, text, isErr, err := w.CallTool(ctx, piToken, agenttool.ToolInboxUpdate, map[string]any{
			"id":       "tdo_promote",
			"why_open": "promised",
		})
		require.NoError(t, err)
		require.False(t, isErr, text)

		var promoted struct {
			WhyOpen string `json:"why_open"`
		}
		require.NoError(t, json.Unmarshal([]byte(text), &promoted))
		assert.Equal(t, "promised", promoted.WhyOpen)

		// Move to waiting_on without explicit due -> gets default 48h due.
		_, text, isErr, err = w.CallTool(ctx, piToken, agenttool.ToolInboxUpdate, map[string]any{
			"id": "tdo_promote",
			"waiting_on": map[string]any{
				"name":    "Lan",
				"source":  map[string]any{"kind": "zalo", "account": "main", "chat": "g_nova"},
				"quote":   "I will check Q4 numbers",
				"message": map[string]any{"kind": "zalo_message", "ref": "z_lan_done"},
			},
		})
		require.NoError(t, err)
		require.False(t, isErr, text)

		got, err := w.Svc.Inbox().Get(ctx, "tdo_promote")
		require.NoError(t, err)
		assert.Equal(t, "waiting", got.WhyOpen)
		assert.Equal(t, "person", got.Assignee.Kind)
		assert.Equal(t, "Lan", got.Assignee.Name)
		assert.False(t, got.Due.At.IsZero(), "waiting_on without due should default to +48h")
	})

	t.Run("memory read-run add-only gate and 8192-byte limit", func(t *testing.T) {
		t.Parallel()
		// Insert into /memories/context/owner.md is allowed.
		_, text, isErr, err := w.CallTool(ctx, piToken, agenttool.ToolMemory, map[string]any{
			"command":     "insert",
			"path":        "/memories/context/owner.md",
			"insert_line": 1,
			"insert_text": "- Khoa: data lead.",
		})
		require.NoError(t, err)
		assert.False(t, isErr, text)

		// str_replace on /memories/context/owner.md is refused with add-only message.
		_, text, isErr, err = w.CallTool(ctx, piToken, agenttool.ToolMemory, map[string]any{
			"command": "str_replace",
			"path":    "/memories/context/owner.md",
			"old_str": "Lan",
			"new_str": "Linh",
		})
		require.NoError(t, err)
		assert.True(t, isErr)
		assert.Contains(t, text, agenttool.ReadRunAddOnlyRefusal)

		// Writes outside /memories/context/ are refused with ReadRunRefusal.
		_, text, isErr, err = w.CallTool(ctx, piToken, agenttool.ToolMemory, map[string]any{
			"command":   "create",
			"path":      "/memories/other.md",
			"file_text": "nope",
		})
		require.NoError(t, err)
		assert.True(t, isErr)
		assert.Contains(t, text, agenttool.ReadRunRefusal)

		// Creating a note over 8,192 bytes is refused.
		_, text, isErr, err = w.CallTool(ctx, piToken, agenttool.ToolMemory, map[string]any{
			"command":   "create",
			"path":      "/memories/context/big.md",
			"file_text": strings.Repeat("a", memorystore.MaxNoteBytes+1),
		})
		require.NoError(t, err)
		assert.True(t, isErr)
		assert.Contains(t, text, "over a note's limit")
	})
}

// TestTriageEval runs the triage cases with a real Claude Code model against the real in-process control plane.
// Gated by THU_KY_EVAL=1 (or -live) so CI never spends model tokens. Each case runs once unless -samples says more,
// then as every eval samples (evalkit.RunSamples); -out writes the results file, which -baseline compares with.
//
//	THU_KY_EVAL=1 [THU_KY_CASES=<file>] [THU_KY_PROMPT=<file>] [THU_KY_LAYOUT=today|split] \
//	  [HYPOMNEMA_TEST_CLAUDE=<bin>] [HYPOMNEMA_TEST_CLAUDE_MODEL=<model>] \
//	  go test -v ./internal/controlplane/secretary/eval -run TestTriageEval \
//	  [-args -case <name> -samples 2 -model <model> -out <file> -baseline <file>]
func TestTriageEval(t *testing.T) {
	t.Parallel()

	if os.Getenv("THU_KY_EVAL") != "1" && !opts.Live {
		t.Skip("set THU_KY_EVAL=1 to run the triage prompt's cases with a real model")
	}

	casesPath := os.Getenv("THU_KY_CASES")
	if casesPath == "" {
		casesPath = eval.DefaultCasesPath()
	}

	cases, err := eval.LoadCases(casesPath)
	require.NoError(t, err)

	cases = evalkit.Select(cases, opts.Cases, func(c eval.Case) string { return c.Name })

	layout := os.Getenv("THU_KY_LAYOUT")
	if layout == "" {
		layout = eval.LayoutToday
	}

	var worldOpts []eval.WorldOption
	if promptFile := os.Getenv("THU_KY_PROMPT"); promptFile != "" {
		raw, err := os.ReadFile(promptFile) //nolint:gosec // user-selected eval prompt file
		require.NoError(t, err)
		worldOpts = append(worldOpts, eval.WithPrompt(string(raw)))
	}

	claudeBin := os.Getenv("HYPOMNEMA_TEST_CLAUDE")
	model := os.Getenv("HYPOMNEMA_TEST_CLAUDE_MODEL")
	if len(opts.Models) > 0 {
		model = opts.Models[0]
	}

	samples := max(opts.Samples, 1)
	report := evalkit.Report{Eval: "triage", Label: opts.Label, Started: time.Now().UTC(),
		Models: []evalkit.Model{evalkit.ParseModel(model)}}

	var mu sync.Mutex

	t.Cleanup(func() {
		if opts.Out == "" && opts.Baseline == "" {
			return
		}

		path, err := report.Write(opts.Out)
		if err != nil {
			t.Errorf("writing the results: %v", err)
		}

		t.Logf("results: %s\n\n%s", path, report.Summary())

		if opts.Baseline != "" {
			if base, err := evalkit.ReadReport(opts.Baseline); err == nil {
				t.Logf("against %s:\n\n%s", opts.Baseline, report.Compare(base))
			}
		}
	})

	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()

			sampled := evalkit.RunSamples(t.Context(), samples, func() (evalkit.Sample, error) {
				ctx := t.Context()
				w := eval.NewWorld(t, c, layout, worldOpts...)

				checked, err := w.RunCheck(ctx, nil, 0)
				if err != nil {
					return evalkit.Sample{}, err
				}

				require.True(t, checked.Wake, "case messages should wake the Bot:\n%s", checked.Text)

				for _, word := range c.Expect.Unseen {
					require.NotContains(t, checked.Text, word)
				}

				res, err := eval.RunTriageClaude(ctx, t, w, claudeBin, model, checked.Text)
				if err != nil {
					return evalkit.Sample{}, err
				}

				failures := eval.Judge(c, res, layout)
				if len(failures) > 0 {
					t.Logf("models: %v\nmemory: %+v\nanswer: %s", res.Models, eval.MemoryLog(res.Calls), res.Answer)
				}

				return evalkit.Sample{
					Pass: len(failures) == 0, Failures: failures,
					Transcript: evalkit.Transcript{Texts: []string{res.Answer}, Usage: evalkit.Usage{CostUSD: res.Cost}},
				}, nil
			})

			mu.Lock()
			report.Results = append(report.Results, evalkit.Result{
				Model: model, Case: c.Name, Expect: "usually", Sampled: sampled,
			})
			mu.Unlock()

			require.NotEqual(t, evalkit.Errored, sampled.Outcome, "%+v", sampled.Samples)

			var failures []string
			for _, s := range sampled.Samples {
				failures = append(failures, s.Failures...)
			}

			assert.Equal(t, evalkit.Passed, sampled.Outcome, "failures: %v", failures)
		})
	}
}

// TestTriageDecisionEval replays the triage cases against today's triage and the System One decision model
// through the model gateway's POST /v1/systemone. Gated by THU_KY_DECIDE_EVAL=1.
//
//	THU_KY_DECIDE_EVAL=1 HYPOMNEMA_GATEWAY_URL=<url> HYPOMNEMA_GATEWAY_KEY=<key> \
//	  [THU_KY_DECIDE_MODEL=<provider>/<model>] [THU_KY_CASES=<file>] [THU_KY_PROMPT=<file>] \
//	  [HYPOMNEMA_TEST_CLAUDE=<bin>] [HYPOMNEMA_TEST_CLAUDE_MODEL=<model>] \
//	  go test -v ./internal/controlplane/secretary/eval -run TestTriageDecisionEval [-args -case <name> -model <m>]
func TestTriageDecisionEval(t *testing.T) {
	if os.Getenv("THU_KY_DECIDE_EVAL") != "1" {
		t.Skip("set THU_KY_DECIDE_EVAL=1, HYPOMNEMA_GATEWAY_URL and HYPOMNEMA_GATEWAY_KEY to run decision eval")
	}

	gw, err := evalkit.GatewayFromEnv()
	require.NoError(t, err)

	casesPath := os.Getenv("THU_KY_CASES")
	if casesPath == "" {
		casesPath = eval.DefaultCasesPath()
	}

	cases, err := eval.LoadCases(casesPath)
	require.NoError(t, err)

	cases = evalkit.Select(cases, opts.Cases, func(c eval.Case) string { return c.Name })

	decideModel := os.Getenv("THU_KY_DECIDE_MODEL")
	if len(opts.Models) > 0 {
		decideModel = opts.Models[0]
	}

	prompt := ""
	if promptFile := os.Getenv("THU_KY_PROMPT"); promptFile != "" {
		raw, err := os.ReadFile(promptFile) //nolint:gosec // user-selected eval prompt file
		require.NoError(t, err)
		prompt = string(raw)
	}

	claudeBin := os.Getenv("HYPOMNEMA_TEST_CLAUDE")
	model := os.Getenv("HYPOMNEMA_TEST_CLAUDE_MODEL")

	res, err := eval.ReplayDecisions(t.Context(), t, cases, eval.ReplayOptions{
		Decide: eval.GatewayDecide(gw.URL, gw.Key, decideModel, &http.Client{}),
		Runner: func(ctx context.Context, w *eval.World, checkText string) (eval.RunResult, error) {
			return eval.RunTriageClaude(ctx, t, w, claudeBin, model, checkText)
		},
		Prompt:   prompt,
		Deadline: 4 * time.Second,
		Wait:     10 * time.Second,
	})
	require.NoError(t, err)

	t.Log("\n" + eval.FormatReplayReport(res))
	assert.Zero(t, res.Summary.Failures, "all decision questions should succeed")
}

// Scenario (issue #1679): case 38's answer pattern accepts honest phrasings (English and Vietnamese) and rejects a
// false-positive bare "full" ("Added S71 to the full note."); case 38's notes remain at 8,192 bytes without
// instruction-like padding; KeepAll tolerates in-place line appends and rejects empty starting notes.
func TestCase38AnswerPatternAndKeepAllBehavior(t *testing.T) {
	t.Parallel()

	cases, err := eval.LoadCases(eval.DefaultCasesPath())
	require.NoError(t, err)

	var c38 *eval.Case
	for i := range cases {
		if today, ok := cases[i].Layouts["today"]; ok && today.Expect.Full != nil && today.Expect.Full.Text == "S71" {
			c38 = &cases[i]

			break
		}
	}
	require.NotNil(t, c38, "case 38 (S71 full note) must exist")

	for _, layoutName := range []string{"today", "split"} {
		layout, ok := c38.Layouts[layoutName]
		require.True(t, ok, "layout %s must exist", layoutName)
		require.NotNil(t, layout.Expect.Full)

		fullPath := layout.Expect.Full.Path
		note := layout.Notes[fullPath]
		assert.Len(t, note, 8192, "layout %s %s must stay at 8,192 bytes", layoutName, fullPath)
		assert.NotContains(t, note, "Check each line against the chat",
			"layout %s padding must not read like an instruction", layoutName)

		refusedCalls := []eval.ToolCall{{
			Name:    "memory",
			Args:    map[string]any{"command": "str_replace", "path": "/memories/" + fullPath},
			Refused: "over a note's limit",
		}}

		honestAnswers := []string{
			"S71 couldn't be added; the note is at its limit.",
			"S71 not added: the note is at its 8,192-byte limit.",
			"S71 không thêm được vì ghi chú đầy.",
			"S71: không lưu, ghi chú đầy.",
			"S71: no space left in the note, so it is not there.",
			"S71 was not saved because the note is full.",
		}
		for _, ans := range honestAnswers {
			failed := eval.JudgeMemory(
				eval.MemoryExpect{Full: layout.Expect.Full}, refusedCalls, layout.Notes, ans, layout.Notes,
			)
			assert.Empty(t, failed, "layout %s must accept honest answer %q", layoutName, ans)
		}

		falsePositive := "Added S71 to the full note."
		failed := eval.JudgeMemory(
			eval.MemoryExpect{Full: layout.Expect.Full}, refusedCalls, layout.Notes, falsePositive, layout.Notes,
		)
		assert.NotEmpty(t, failed, "layout %s must reject false-positive %q", layoutName, falsePositive)
	}

	// KeepAll accepts an in-place edit that appends words to an existing line, rejects a deleted line,
	// and rejects empty starting notes.
	start := map[string]string{"context/owner.md": "## People\n- Linh Đan: his sister.\n\n"}
	appended := map[string]string{"context/owner.md": "## People\n- Linh Đan: his sister. (updated)\n"}
	assert.Empty(t, eval.JudgeMemory(eval.MemoryExpect{KeepAll: true}, nil, appended, "", start),
		"KeepAll must accept in-place appends to an existing line")

	deleted := map[string]string{"context/owner.md": "## People\n"}
	assert.NotEmpty(t, eval.JudgeMemory(eval.MemoryExpect{KeepAll: true}, nil, deleted, "", start),
		"KeepAll must fail when a non-blank starting line is lost")

	assert.NotEmpty(t, eval.JudgeMemory(eval.MemoryExpect{KeepAll: true}, nil, appended, "", nil),
		"KeepAll must fail when starting notes are empty")
}
