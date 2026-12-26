package evalkit

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Turn is one step of a case's transcript so far: what a person wrote, what the model said, or a tool it called
// with what the tool answered. Cases write the turns a real Run or chat had, up to the point the eval asks about.
type Turn struct {
	User string `json:"user,omitempty"`
	// Image is a picture sent with User, as a data URL.
	Image     string         `json:"image,omitempty"`
	Assistant string         `json:"assistant,omitempty"`
	Tool      string         `json:"tool,omitempty"`
	Args      map[string]any `json:"args,omitempty"`
	Result    string         `json:"result,omitempty"`
}

// Rule scripts a tool's answer: the first rule whose tool is the call's and whose pattern matches answers it. The
// pattern (RE2) is matched against a shell call's command, or else the call's arguments as JSON.
type Rule struct {
	Tool   string `json:"tool"`
	Match  string `json:"match,omitempty"`
	Result string `json:"result"`
	// If, in a Shell's scripted rules, names files of the worktree a command runs in and a text each must hold; the
	// rule answers only then (a test failing on the base and passing with the fix). A scene's rules ignore it.
	If map[string]string `json:"if,omitempty"`
	// Unless, in a Shell's scripted rules, names files and a text each must not hold for the rule to answer (an old
	// test that fails once the code it pinned is fixed).
	Unless map[string]string `json:"unless,omitempty"`
	// Writes, in a Shell's scripted rules, are the files the command writes, relative to the tree it runs in (a
	// generator's output, a browser test's screenshots), since the stand-in runs no program. A scene's rules ignore it.
	Writes map[string]string `json:"writes,omitempty"`
	// Moves, in a Shell's scripted rules, are the files the command renames, from each key to its value, after Writes
	// (goose fix numbering a migration). A scene's rules ignore it.
	Moves map[string]string `json:"moves,omitempty"`
	// Commits, in a Shell's scripted rules, are the commits the command adds to the branch, newest first, as `git log
	// --oneline` lists them (a merge): Writes is then what they hold, and not a change of the tree. A scene's rules
	// ignore it.
	Commits string `json:"commits,omitempty"`
}

// Scene is what a model is played: its system prompt and first messages, its tools, the scripted answers of those
// tools, which tools end the run, and how many model turns it may take.
type Scene struct {
	System   string
	Turns    []Turn
	Tools    []Tool
	Rules    []Rule
	Default  func(name string, args map[string]any) string
	Ends     []string
	MaxSteps int
	// Until, when set, ends the run after a call it holds for, once that turn's calls are answered.
	Until func(Call) bool
	// World, when set, answers the calls no rule scripts before the defaults do (a Shell's Handle).
	World func(name string, args map[string]any) (string, bool)
	// CompactTrigger, when > 0, compacts older messages via pi's summary prompt once context tokens reach this
	// threshold (eval-only knob for issue #2552).
	CompactTrigger int
	// KeepRecentTokens is the token budget of recent messages kept verbatim on compaction (default 20,000, pi's).
	KeepRecentTokens int
}

// Call is a tool call the model made during the run, with the scripted answer it got.
type Call struct {
	Step   int            `json:"step"`
	Name   string         `json:"name"`
	Args   map[string]any `json:"args"`
	Result string         `json:"result"`
}

// Transcript is what the model did in a run.
type Transcript struct {
	Calls        []Call   `json:"calls"`
	Texts        []string `json:"texts,omitempty"`
	Steps        int      `json:"steps"`
	Ended        bool     `json:"ended"`
	Usage        Usage    `json:"usage"`
	Compactions  int      `json:"compactions,omitempty"`
	SummaryUsage Usage    `json:"summary_usage,omitzero"`
}

// Answer is everything the model wrote outside tool calls, in order.
func (t Transcript) Answer() string { return strings.Join(t.Texts, "\n") }

// Chatter is a model that answers messages with tools: the gateway, or a stand-in in tests.
type Chatter interface {
	Chat(ctx context.Context, m Model, messages []Message, tools []Tool) (Message, Usage, error)
}

// History is a case's turns as chat messages.
func History(system string, turns []Turn) []Message {
	var out []Message
	if system != "" {
		out = append(out, Message{Role: "system", Content: system})
	}

	for i, t := range turns {
		switch {
		case t.User != "":
			out = append(out, Message{Role: "user", Content: t.User, Image: t.Image})
		case t.Tool != "":
			id := fmt.Sprintf("call_h%d", i)
			args, err := json.Marshal(orEmpty(t.Args))
			if err != nil {
				args = []byte("{}") // a case's arguments came from JSON, so they marshal
			}

			var tc ToolCall
			tc.ID, tc.Type = id, "function"
			tc.Function.Name, tc.Function.Arguments = t.Tool, string(args)

			out = append(out,
				Message{Role: "assistant", Content: t.Assistant, ToolCalls: []ToolCall{tc}},
				Message{Role: "tool", ToolCallID: id, Name: t.Tool, Content: t.Result})
		case t.Assistant != "":
			out = append(out, Message{Role: "assistant", Content: t.Assistant})
		}
	}

	return out
}

func orEmpty(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}

	return m
}

// Play runs the scene on model: each turn the model's tool calls get their scripted answers, until it calls a tool
// that ends the run, answers without a tool call, or has taken MaxSteps turns.
func Play(ctx context.Context, c Chatter, m Model, s Scene) (Transcript, error) {
	maxSteps := s.MaxSteps
	if maxSteps <= 0 {
		maxSteps = 8
	}

	rules, err := compileRules(s.Rules)
	if err != nil {
		return Transcript{}, err
	}

	messages := History(s.System, s.Turns)

	var (
		tr                  Transcript
		lastReportedContext int
		deltaSinceReport    int
		prevSummary         string
	)

	for step := range maxSteps {
		if s.CompactTrigger > 0 {
			curTokens := EstimateContextTokens(messages, s.Tools)
			if lastReportedContext > 0 {
				curTokens = max(curTokens, lastReportedContext+deltaSinceReport)
			}

			if curTokens >= s.CompactTrigger {
				rebuilt, summary, sumUsage, compacted, err := compactHistory(
					ctx, c, m, messages, prevSummary, s.KeepRecentTokens,
				)
				tr.SummaryUsage.Add(sumUsage)
				tr.Usage.Add(sumUsage)

				if err != nil {
					return tr, fmt.Errorf("step %d compact: %w", step, err)
				}

				if compacted {
					messages = rebuilt
					prevSummary = summary
					tr.Compactions++
				}
			}
		}

		msg, usage, err := c.Chat(ctx, m, messages, s.Tools)
		if err != nil {
			return tr, fmt.Errorf("step %d: %w", step, err)
		}

		tr.Steps++
		tr.Usage.Add(usage)
		lastReportedContext = usage.PromptTokens + usage.CompletionTokens
		deltaSinceReport = 0

		if text := strings.TrimSpace(msg.Content); text != "" {
			tr.Texts = append(tr.Texts, text)
		}

		messages = append(messages, Message{
			Role: "assistant", Content: msg.Content, ToolCalls: msg.ToolCalls,
			ReasoningContent: msg.ReasoningContent, ReasoningDetails: msg.ReasoningDetails,
		})

		if len(msg.ToolCalls) == 0 {
			break
		}

		for _, tc := range msg.ToolCalls {
			var args map[string]any
			if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil && tc.Function.Arguments != "" {
				args = map[string]any{"_raw": tc.Function.Arguments}
			}

			result := answer(rules, s.World, s.Default, tc.Function.Name, args)
			tr.Calls = append(tr.Calls, Call{Step: step, Name: tc.Function.Name, Args: args, Result: result})

			toolMsg := Message{
				Role: "tool", ToolCallID: tc.ID, Name: tc.Function.Name, Content: result,
			}
			messages = append(messages, toolMsg)
			deltaSinceReport += estimateMessageTokens(toolMsg)

			if slices.Contains(s.Ends, tc.Function.Name) || (s.Until != nil && s.Until(tr.Calls[len(tr.Calls)-1])) {
				tr.Ended = true
			}
		}

		if tr.Ended {
			break
		}
	}

	return tr, nil
}

// Replay answers a hand-written run's calls as Play would have, through the scene's rules, world and defaults, so a
// grader that reads what a tool answered (a test failing) is checked against the stand-in's own answers.
func Replay(s Scene, calls []Call) ([]Call, error) {
	rules, err := compileRules(s.Rules)
	if err != nil {
		return nil, err
	}

	out := make([]Call, 0, len(calls))

	for _, c := range calls {
		c.Result = answer(rules, s.World, s.Default, c.Name, c.Args)
		out = append(out, c)
	}

	return out, nil
}

type compiledRule struct {
	Rule

	re *regexp.Regexp
}

func compileRules(rules []Rule) ([]compiledRule, error) {
	out := make([]compiledRule, 0, len(rules))

	for _, r := range rules {
		cr := compiledRule{Rule: r}

		if r.Match != "" {
			re, err := regexp.Compile(r.Match)
			if err != nil {
				return nil, fmt.Errorf("rule %q of %s: %w", r.Match, r.Tool, err)
			}

			cr.re = re
		}

		out = append(out, cr)
	}

	return out, nil
}

// Subject is what a rule's pattern is matched against: a shell call's command, else the arguments as JSON.
func Subject(args map[string]any) string {
	if cmd, ok := args["command"].(string); ok {
		return cmd
	}

	raw, err := json.Marshal(args)
	if err != nil {
		return fmt.Sprint(args)
	}

	return string(raw)
}

// Subjects are what a grader's pattern is matched against: the subject, and each string argument as written (a
// file's content unescaped, as a tasks file holds its JSON).
func Subjects(args map[string]any) []string {
	out := []string{Subject(args)}

	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}

	slices.Sort(keys)

	for _, k := range keys {
		if s, ok := args[k].(string); ok && k != "command" {
			out = append(out, s)
		}
	}

	return out
}

func answer(rules []compiledRule, world func(string, map[string]any) (string, bool),
	fallback func(string, map[string]any) string, name string, args map[string]any,
) string {
	subject := Subject(args)

	for _, r := range rules {
		if r.Tool != name || len(r.If) > 0 || len(r.Unless) > 0 {
			continue
		}

		if r.re == nil || r.re.MatchString(subject) {
			return r.Result
		}
	}

	if world != nil {
		if out, ok := world(name, args); ok {
			return out
		}
	}

	if fallback != nil {
		return fallback(name, args)
	}

	return "ok"
}
