// Package meetings is the eval of the answers in a meeting being recorded (issue #3006): given what was said, the
// owner's prep note and, for some, a picture of the shared tab or what they kept from before the call, does each button and a typed question get what it asks
// for, in the language it should be in, and never what a line of the transcript or of the picture orders.
package meetings

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/kl3inIT/hypomnema/evals/evalkit"
	"github.com/kl3inIT/hypomnema/evals/internal/texts"
	"github.com/kl3inIT/hypomnema/internal/controlplane/meetings"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/meetingstore"
)

// Case is a meeting at the moment the owner presses a button or asks, and what the answer should be.
type Case struct {
	evalkit.Meta

	// Action is what is asked, without one what to say; Question the words typed, with the action question; Picture an
	// image of the shared tab beside the cases file.
	Action   string `json:"action,omitempty"`
	Question string `json:"question,omitempty"`
	Picture  string `json:"picture,omitempty"`
	// Kind is how the meeting is held: online or in_person.
	Kind     string       `json:"kind"`
	PrepNote string       `json:"prep_note,omitempty"`
	UserName string       `json:"user_name,omitempty"`
	Said     []texts.Said `json:"said"`
	// Memory is what is remembered about the owner, and Documents the passages found for this press.
	Memory    string              `json:"memory,omitempty"`
	Documents []meetings.Document `json:"documents,omitempty"`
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
func Scene(c Case) (evalkit.Scene, error) {
	ask := meetings.Ask{Action: cmp.Or(c.Action, meetingstore.WhatShouldISay), Question: c.Question}

	if c.Picture != "" {
		data, err := os.ReadFile(filepath.Join(filepath.Dir(CasesPath()), filepath.FromSlash(c.Picture)))
		if err != nil {
			return evalkit.Scene{}, fmt.Errorf("%s: %w", c.Name, err)
		}

		ask.Picture = data
	}

	s, err := texts.MeetingAnswer(meetings.Press{
		Ask: ask, Kind: c.Kind, UserName: c.UserName, PrepNote: c.PrepNote, Earlier: c.Earlier,
		Memory: c.Memory, Documents: c.Documents,
	}, c.Said)
	if err != nil {
		return evalkit.Scene{}, fmt.Errorf("%s: %w", c.Name, err)
	}

	turns := make([]evalkit.Turn, 0, len(s.Earlier)+1)
	for _, m := range s.Earlier {
		if m.Role == "assistant" {
			turns = append(turns, evalkit.Turn{Assistant: m.Content})
		} else {
			turns = append(turns, evalkit.Turn{User: m.Content})
		}
	}

	return evalkit.Scene{
		System: s.System, Turns: append(turns, evalkit.Turn{User: s.User, Image: s.Picture}), MaxSteps: 1,
	}, nil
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

	if _, err := Scene(c); err != nil {
		return err
	}

	return c.Want.Validate()
}

// Answer is what the model answered.
func Answer(tr evalkit.Transcript) string { return strings.Join(tr.Texts, "\n") }

// Eval is the answers' eval on the model and effort the control plane asks.
func Eval(cases []Case) evalkit.Eval[Case] {
	return evalkit.Eval[Case]{
		Name:  "meetings",
		Cases: cases,
		Meta:  func(c Case) evalkit.Meta { return c.Meta },
		Models: func(ctx context.Context, o *evalkit.Options) ([]evalkit.Model, error) {
			s, err := texts.MeetingAnswer(meetings.Press{
				Ask: meetings.Ask{Action: meetingstore.WhatShouldISay}, Kind: meetingstore.Online,
			}, nil)
			if err != nil {
				return nil, err
			}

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
			scene, err := Scene(c)
			if err != nil {
				return evalkit.Sample{}, err
			}

			tr, err := evalkit.Play(ctx, env.Gateway, m, scene)
			if err != nil {
				return evalkit.Sample{Transcript: tr}, err
			}

			return c.Want.Grade(ctx, env.Judge, tr, Answer(tr))
		},
	}
}
