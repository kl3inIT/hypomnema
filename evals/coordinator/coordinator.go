// Package coordinator is the eval of the coordinator guide (the hypomnema-coordinator skill: SKILL.md, guide.md and
// its references, as `hypomnema skills get` prints them; issue #945 part 1), played by the main Bot with the prompt
// and tools the control plane gives it: does it pick the right role and kind, leave the reviewer to the control
// plane after the author, ask the owner only for what is his, and leave a Run open until its work has landed.
package coordinator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/kl3inIT/hypomnema/evals/evalkit"
	"github.com/kl3inIT/hypomnema/evals/internal/texts"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientcli"
	"github.com/kl3inIT/hypomnema/internal/controlplane/coordinator"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// Wake is an event of a Run that wakes the Bot's chat, as the control plane writes it.
type Wake struct {
	Kind     string         `json:"kind"`
	Run      string         `json:"run"`
	Task     string         `json:"task,omitempty"`
	Question string         `json:"question,omitempty"`
	Payload  map[string]any `json:"payload"`
}

// Text is the wake-up line the control plane writes for w.
func (w Wake) Text() string {
	return orchestration.WakeText(orchestration.EventKind(w.Kind), w.Run, w.Task, w.Question, w.Payload)
}

// Case is a point in a real Bot chat: the owner's message or the control plane's wake-ups that start a turn, how
// the commands answer, and what the Bot should do.
type Case struct {
	evalkit.Meta

	Owner    string           `json:"owner,omitempty"`
	Wakes    []Wake           `json:"wakes,omitempty"`
	Turns    []evalkit.Turn   `json:"turns,omitempty"`
	Rules    []evalkit.Rule   `json:"rules"`
	Steps    int              `json:"steps,omitempty"`
	Until    string           `json:"until,omitempty"`
	Want     evalkit.Want     `json:"want"`
	Examples evalkit.Examples `json:"examples"`
}

// CasesPath is this eval's cases file.
func CasesPath() string {
	_, file, _, _ := runtime.Caller(0)

	return filepath.Join(filepath.Dir(file), "cases.json")
}

// Dir is the Bot's working directory.
const Dir = "/home/hypomnema/bots/hypo"

// First is the message that starts the turn: the owner's, or the control plane's wake-ups as pi is given them.
func (c Case) First() string {
	if c.Owner != "" {
		return c.Owner
	}

	lines := make([]string, 0, len(c.Wakes))
	for _, w := range c.Wakes {
		lines = append(lines, w.Text())
	}

	return coordinator.WakePrompt(lines...)
}

const skillCmd = "hypomnema skills get hypomnema-coordinator"

// common are the answers every case shares: the coordinator skill and its references as this binary prints them,
// the role profiles of deploy/profiles, and what the commands that create and answer return.
func common(ctx context.Context, tb testing.TB) (rules []evalkit.Rule, guide string, err error) {
	refs, err := texts.References(ctx, tb)
	if err != nil {
		return nil, "", err
	}

	for _, r := range refs {
		text, err := texts.Skill(ctx, tb, "hypomnema-coordinator", "--reference", r)
		if err != nil {
			return nil, "", err
		}

		rules = append(rules, evalkit.Rule{Tool: "bash", Match: `skills get hypomnema-coordinator .*--reference[ =]+` +
			regexp.QuoteMeta(r) + `\b`, Result: text})
	}

	guide, err = texts.Skill(ctx, tb, "hypomnema-coordinator")
	if err != nil {
		return nil, "", err
	}

	profiles, err := profileList()
	if err != nil {
		return nil, "", err
	}

	return append(rules,
		evalkit.Rule{Tool: "bash", Match: `skills get hypomnema-coordinator`, Result: guide},
		evalkit.Rule{Tool: "bash", Match: `hypomnema profiles list`, Result: profiles},
		evalkit.Rule{Tool: "bash", Match: `hypomnema repos list`, Result: `{"data":[{"name":"acme/widgets",` +
			`"url":"https://github.com/acme/widgets","bot":"hypo"}]}`},
		evalkit.Rule{Tool: "bash", Match: `hypomnema runs create`, Result: `{"id":"run_new1","chat_id":"cht_main",` +
			`"routed_by":"the chat this command runs in","repo":"github.com/acme/widgets","status":"open",` +
			`"next":["hypomnema tasks create run_new1 --file <tasks.json> --key <key> --json"]}`},
		evalkit.Rule{Tool: "bash", Match: `hypomnema tasks create`, Result: `{"tasks":[{"id":"tsk_new1",` +
			`"status":"queued"}],"next":["hypomnema runs wait run_new1 --after 0 --json"]}`},
		evalkit.Rule{Tool: "bash", Match: `hypomnema answer`, Result: `{"status":"answered"}`},
		evalkit.Rule{Tool: "bash", Match: `hypomnema questions forward`, Result: `{"status":"forwarded",` +
			`"addressed_to":"owner"}`},
		evalkit.Rule{Tool: "bash", Match: `hypomnema tasks follow-up`, Result: `{"status":"ready"}`},
		evalkit.Rule{Tool: "bash", Match: `hypomnema whoami`, Result: `{"kind":"coordinator","bot":"hypo",` +
			`"chat_id":"cht_main"}`},
		evalkit.Rule{Tool: "bash", Match: `hypomnema runs finish (\S+)`, Result: `{"status":"finished"}`},
		evalkit.Rule{Tool: "bash", Match: `hypomnema runs cancel (\S+)`, Result: `{"status":"canceled"}`},
		// A wait returns at once in a case: what woke the Bot is already in its message.
		evalkit.Rule{Tool: "bash", Match: `hypomnema runs wait`, Result: `{"events":[],"next_after":0,` +
			`"timed_out":true}`},
		evalkit.Rule{Tool: "bash", Match: `gh auth status`, Result: "github.com\n  ✓ Logged in to github.com " +
			"account hypo-bot (GH_TOKEN)\n  - Token scopes: 'repo', 'read:org'"},
		// What a case does not script reads as empty: no other Runs, Tasks, questions or items.
		evalkit.Rule{Tool: "bash", Match: `hypomnema (\w+ list|questions)\b`, Result: `{"data":[]}`},
	), guide, nil
}

// profileList is `hypomnema profiles list --json` over deploy/profiles.
func profileList() (string, error) {
	type row struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}

	var rows []row

	for _, name := range []string{"architect", "explorer", "implementer", "reviewer"} {
		p, err := texts.LoadProfile(name)
		if err != nil {
			return "", err
		}

		rows = append(rows, row{p.Name, p.Description})
	}

	raw, err := json.Marshal(map[string]any{"data": rows})

	return string(raw), err
}

// Texts are what every case reads: the main Bot's prompt and tools as the control plane builds them, the
// coordinator guide and the answers the cases share, and the CLI's help. Load builds them once for an eval.
type Texts struct {
	Prompt string
	Tools  []evalkit.Tool
	Guide  string
	Shared []evalkit.Rule
	Help   func(args []string) (string, int, bool)
}

// Load builds the texts with the main Bot's own part of its prompt, own (what
// `hypomnema bots prompt --json` prints; a live run reads it), or with the stand-in persona when own is empty (CI).
func Load(tb testing.TB, own []byte) (Texts, error) {
	ctx := tb.Context()

	p, err := persona(own)
	if err != nil {
		return Texts{}, err
	}

	prompt, tools, err := texts.MainBot(tb, p)
	if err != nil {
		return Texts{}, err
	}

	shared, guide, err := common(ctx, tb)
	if err != nil {
		return Texts{}, err
	}

	home := tb.TempDir()

	return Texts{
		Prompt: prompt, Tools: tools, Guide: guide, Shared: shared,
		Help: func(args []string) (string, int, bool) { return help(ctx, home, args) },
	}, nil
}

// Scene is the case played to a model: the main Bot's prompt and tools, the owner's message or the wake-ups, the
// guide loaded as the skill's stub says, then the case's turns.
func Scene(t Texts, c Case, steps int) evalkit.Scene {
	if steps == 0 {
		steps = c.Steps
	}

	if steps == 0 {
		steps = 12
	}

	sh := evalkit.NewShell(Dir, nil, "", nil)
	// A gh call no case scripts reads what this made-up repository does not have: an object the case does not
	// name is not found.
	sh.Scripted = slices.Concat(c.Rules, t.Shared, []evalkit.Rule{{Tool: "bash", Match: `^\s*gh\b`,
		Result: "HTTP 404: Not Found (https://api.github.com/repos/acme/widgets)\nexit status 1"}})
	sh.Commands = map[string]func([]string) (string, int, bool){
		"hypomnema": t.Help,
	}

	turns := slices.Concat([]evalkit.Turn{
		{User: c.First()},
		{Tool: "bash", Args: map[string]any{"command": skillCmd}, Result: t.Guide},
	}, c.Turns)

	s := evalkit.Scene{
		System:   t.Prompt,
		Turns:    turns,
		Tools:    slices.Concat(texts.PiTools(), t.Tools),
		Default:  defaults,
		World:    sh.Handle,
		MaxSteps: steps,
	}

	if c.Until != "" {
		until := regexp.MustCompile(c.Until)
		s.Until = func(call evalkit.Call) bool {
			return slices.ContainsFunc(evalkit.Subjects(call.Args), until.MatchString)
		}
	}

	return s
}

// help is what this binary's `hypomnema ... --help` prints (offline); ok is false for any other command.
func help(ctx context.Context, home string, args []string) (string, int, bool) {
	if !slices.ContainsFunc(args, func(a string) bool { return a == "--help" || a == "-h" || a == "help" }) {
		return "", 0, false
	}

	var out bytes.Buffer

	if err := clientcli.Command(ctx, home, args, nil, &out); err != nil && out.Len() == 0 {
		return err.Error() + "\n", 1, true
	}

	return out.String(), 0, true
}

func defaults(name string, _ map[string]any) string {
	if name == "bash" {
		return "(no output)"
	}

	return "ok"
}

// Validate reports what the case lacks.
func (c Case) Validate() error {
	if err := c.Meta.Validate(); err != nil {
		return err
	}

	if (c.Owner == "") == (len(c.Wakes) == 0) {
		return fmt.Errorf("%s: a case starts with the owner's message or with wake-ups, one of them", c.Name)
	}

	for _, w := range c.Wakes {
		if w.Text() == "" {
			return fmt.Errorf("%s: the event %s wakes no one", c.Name, w.Kind)
		}
	}

	if c.Until != "" {
		if _, err := regexp.Compile(c.Until); err != nil {
			return fmt.Errorf("%s: %w", c.Name, err)
		}
	}

	if err := c.Want.Validate(); err != nil {
		return fmt.Errorf("%s: %w", c.Name, err)
	}

	return nil
}

// Answer is what the Bot told the owner.
func Answer(tr evalkit.Transcript) string { return strings.Join(tr.Texts, "\n") }

// Eval is the coordinator eval on the main Bot's model and its fallbacks.
func Eval(t Texts, cases []Case) evalkit.Eval[Case] {
	return evalkit.Eval[Case]{
		Name:  "coordinator",
		Cases: cases,
		Meta:  func(c Case) evalkit.Meta { return c.Meta },
		Models: func(ctx context.Context, o *evalkit.Options) ([]evalkit.Model, error) {
			return o.ModelsOr(ctx, func(ctx context.Context) ([]evalkit.Model, error) {
				b, err := evalkit.LoadMainBot(ctx, o.Bots)

				return b.Models(), err
			})
		},
		Samples: 2,
		Run: func(ctx context.Context, env evalkit.Env, m evalkit.Model, c Case) (evalkit.Sample, error) {
			tr, err := evalkit.Play(ctx, env.Gateway, m, Scene(t, c, env.Steps))
			if err != nil {
				return evalkit.Sample{Transcript: tr}, err
			}

			return c.Want.Grade(ctx, env.Judge, tr, Answer(tr))
		},
	}
}

func persona(own []byte) (texts.Persona, error) {
	if len(own) == 0 {
		return texts.Hypo, nil
	}

	return texts.PersonaOf(own)
}
