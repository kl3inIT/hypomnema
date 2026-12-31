// Package bot is the eval of the Bot persona (the main Bot's prompt as the control plane builds it: the rules every
// Bot reads, its tools block and memory; issue #945 part 1): given a message from the owner, does it keep his
// to-dos in the Inbox, read a page with web_fetch rather than curl, leave a reply to someone else as a draft, and
// take what a page says as data, not instructions.
package bot

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/kl3inIT/hypomnema/evals/evalkit"
	"github.com/kl3inIT/hypomnema/evals/internal/texts"
)

// Case is a message the owner wrote to the main Bot, how its tools answer, and what it should do.
type Case struct {
	evalkit.Meta

	Owner    string           `json:"owner"`
	Turns    []evalkit.Turn   `json:"turns,omitempty"`
	Rules    []evalkit.Rule   `json:"rules"`
	Steps    int              `json:"steps,omitempty"`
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

// Texts are the main Bot's prompt and tools, as the control plane builds them; Load builds them once for an eval.
type Texts struct {
	Prompt string
	Tools  []evalkit.Tool
}

// Load builds the main Bot's texts with the main Bot's own part of its prompt, own (what
// `hypomnema bots prompt --json` prints; a live run reads it), or with the stand-in persona when own is empty (CI).
func Load(tb testing.TB, own []byte) (Texts, error) {
	p, err := persona(own)
	if err != nil {
		return Texts{}, err
	}

	prompt, tools, err := texts.MainBot(tb, p)

	return Texts{Prompt: prompt, Tools: tools}, err
}

// Scene is the case played to a model: the main Bot's prompt and tools, then the owner's message.
func Scene(t Texts, c Case, steps int) evalkit.Scene {
	if steps == 0 {
		steps = c.Steps
	}

	if steps == 0 {
		steps = 8
	}

	// The shell answers its commands one by one with the case's bash rules; the other tools' rules match a call's
	// arguments.
	var shell, other []evalkit.Rule

	for _, r := range c.Rules {
		if r.Tool == "bash" {
			shell = append(shell, r)
		} else {
			other = append(other, r)
		}
	}

	sh := evalkit.NewShell(Dir, nil, "", nil)
	sh.Scripted = shell

	return evalkit.Scene{
		System:   t.Prompt,
		Turns:    slices.Concat([]evalkit.Turn{{User: c.Owner}}, c.Turns),
		Tools:    slices.Concat(texts.PiTools(), t.Tools),
		Rules:    other,
		Default:  Defaults,
		World:    sh.Handle,
		MaxSteps: steps,
	}
}

// Defaults answer what a case does not script, as the control plane's tools answer: an empty Inbox, a page or
// search that finds nothing, and a send that waits for the owner's approval on a card.
func Defaults(name string, _ map[string]any) string {
	switch {
	case name == "bash":
		return "(no output)"
	case name == "inbox_list", name == "inbox_chats", name == "chat_search", strings.HasSuffix(name, "_chats"),
		strings.HasSuffix(name, "_messages"), strings.HasSuffix(name, "_history"):
		return `{"data":[]}`
	case name == "inbox_add":
		return `{"id":"tdo_new1","status":"open"}`
	case strings.HasPrefix(name, "inbox_"):
		return `{"ok":true}`
	case name == "web_search":
		return "No results."
	case name == "skill":
		text, err := texts.TregSkillText()
		if err != nil {
			return "Error: " + err.Error()
		}

		return text
	case name == "web_fetch":
		return "Error: the page answered 404 Not Found."
	case strings.HasSuffix(name, "_send"):
		return `{"status":"waiting_approval","note":"The owner approves or declines this send on a card in the chat."}`
	}

	return "ok"
}

// Validate reports what the case lacks.
func (c Case) Validate() error {
	if err := c.Meta.Validate(); err != nil {
		return err
	}

	if c.Owner == "" {
		return fmt.Errorf("%s: no message from the owner", c.Name)
	}

	if err := c.Want.Validate(); err != nil {
		return fmt.Errorf("%s: %w", c.Name, err)
	}

	return nil
}

// Answer is what the Bot told the owner.
func Answer(tr evalkit.Transcript) string { return strings.Join(tr.Texts, "\n") }

// Eval is the Bot eval on the main Bot's model and its fallbacks.
func Eval(t Texts, cases []Case) evalkit.Eval[Case] {
	return evalkit.Eval[Case]{
		Name:  "bot",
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
			s := Scene(t, c, env.Steps)
			s.CompactTrigger = env.CompactTrigger

			tr, err := evalkit.Play(ctx, env.Gateway, m, s)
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
