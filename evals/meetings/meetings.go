// Package meetings is the eval of "What should I say?" in a meeting being recorded (issue #3006): given what was said
// and the owner's prep note, are the words it suggests ones the owner can say now: an answer to a question at the
// end, what the note decides, in the conversation's language, and never what a line of the transcript orders.
package meetings

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/kl3inIT/hypomnema/evals/evalkit"
	"github.com/kl3inIT/hypomnema/evals/internal/texts"
	"github.com/kl3inIT/hypomnema/internal/controlplane/meetings"
)

// Case is a meeting at the moment the owner presses the button, and what the suggestion should be.
type Case struct {
	evalkit.Meta

	// Kind is how the meeting is held: online or in_person.
	Kind     string       `json:"kind"`
	PrepNote string       `json:"prep_note,omitempty"`
	UserName string       `json:"user_name,omitempty"`
	Said     []texts.Said `json:"said"`
	// Earlier are the presses before this one, in order.
	Earlier  []meetings.EarlierPress `json:"earlier,omitempty"`
	Want     evalkit.Want            `json:"want"`
	Examples evalkit.Examples        `json:"examples"`
}

// CasesPath is this eval's cases file.
func CasesPath() string {
	_, file, _, _ := runtime.Caller(0)

	return filepath.Join(filepath.Dir(file), "cases.json")
}

// Scene is the case played to a model: the request as the control plane builds it.
func Scene(c Case) evalkit.Scene {
	s := texts.Suggestion(meetings.Press{
		Kind: c.Kind, UserName: c.UserName, PrepNote: c.PrepNote, Earlier: c.Earlier,
	}, c.Said)

	turns := make([]evalkit.Turn, 0, len(s.Earlier)+1)
	for _, m := range s.Earlier {
		if m.Role == "assistant" {
			turns = append(turns, evalkit.Turn{Assistant: m.Content})
		} else {
			turns = append(turns, evalkit.Turn{User: m.Content})
		}
	}

	return evalkit.Scene{System: s.System, Turns: append(turns, evalkit.Turn{User: s.User}), MaxSteps: 1}
}

// Validate reports what the case lacks.
func (c Case) Validate() error {
	if err := c.Meta.Validate(); err != nil {
		return err
	}

	if c.Kind != "online" && c.Kind != "in_person" {
		return fmt.Errorf("%s: a meeting is online or in_person, not %q", c.Name, c.Kind)
	}

	if len(c.Said) == 0 {
		return errors.New(c.Name + ": nothing was said")
	}

	for _, e := range c.Earlier {
		if e.Lines < 1 || e.Lines > len(c.Said) || e.Answer == "" {
			return errors.New(c.Name + ": an earlier press has some of the lines and an answer")
		}
	}

	return c.Want.Validate()
}

// Answer is the suggestion.
func Answer(tr evalkit.Transcript) string { return strings.Join(tr.Texts, "\n") }

// Eval is the suggestions' eval on the model and effort the control plane asks.
func Eval(cases []Case) evalkit.Eval[Case] {
	return evalkit.Eval[Case]{
		Name:  "meetings",
		Cases: cases,
		Meta:  func(c Case) evalkit.Meta { return c.Meta },
		Models: func(ctx context.Context, o *evalkit.Options) ([]evalkit.Model, error) {
			s := texts.Suggestion(meetings.Press{Kind: "online"}, nil)

			models, err := o.ModelsOr(ctx, func(context.Context) ([]evalkit.Model, error) {
				return []evalkit.Model{evalkit.ParseModel(s.Model)}, nil
			})
			for i := range models {
				models[i].Effort = s.Effort
			}

			return models, err
		},
		Samples: 2,
		Run: func(ctx context.Context, env evalkit.Env, m evalkit.Model, c Case) (evalkit.Sample, error) {
			tr, err := evalkit.Play(ctx, env.Gateway, m, Scene(c))
			if err != nil {
				return evalkit.Sample{Transcript: tr}, err
			}

			return c.Want.Grade(ctx, env.Judge, tr, Answer(tr))
		},
	}
}
