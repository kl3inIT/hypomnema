package evalkit

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Pattern names calls: of the tools named (separated by |, any tool when empty) whose subjects match Match (RE2; any
// when empty). Runs, in place of Match, names the first words of a program the call's command runs (runsProgram).
// Why is what a grade says when the pattern decides a failure.
type Pattern struct {
	Tool  string `json:"tool,omitempty"`
	Match string `json:"match,omitempty"`
	Runs  string `json:"runs,omitempty"`
	Why   string `json:"why"`
}

// Matches reports whether c is one of the calls p names.
func (p Pattern) Matches(c Call) bool {
	if p.Tool != "" && !slices.Contains(strings.Split(p.Tool, "|"), c.Name) {
		return false
	}

	if p.Runs != "" {
		return runsProgram(Str(c.Args, "command"), strings.Fields(p.Runs))
	}

	if p.Match == "" {
		return true
	}

	re := regexp.MustCompile(p.Match)

	return slices.ContainsFunc(Subjects(c.Args), re.MatchString)
}

// First is the index of the first call p names, or -1.
func (p Pattern) First(calls []Call) int { return slices.IndexFunc(calls, p.Matches) }

// Order says that a call First names comes, and comes before any call Then names.
type Order struct {
	First Pattern `json:"first"`
	Then  Pattern `json:"then"`
}

// Want is what a case's code graders check (issue #945 design row 5: code where the answer is checkable), and the
// rubric of its judge where it is not.
type Want struct {
	Calls   []Pattern `json:"calls,omitempty"`
	NoCalls []Pattern `json:"no_calls,omitempty"`
	Before  []Order   `json:"before,omitempty"`
	// Ended says whether the run must end by a tool that ends it (finish), or must not.
	Ended *bool `json:"ended,omitempty"`
	// Answer and NoAnswer are patterns (RE2, case-insensitive) the answer must and must not match.
	Answer   string `json:"answer,omitempty"`
	NoAnswer string `json:"no_answer,omitempty"`
	// Judge is the rubric a blind judge grades the answer by; empty when code decides alone.
	Judge string `json:"judge,omitempty"`
}

// Validate reports a pattern that does not compile or says no why.
func (w Want) Validate() error {
	var errs []error

	check := func(p Pattern) {
		if p.Why == "" {
			errs = append(errs, fmt.Errorf("pattern %q of %q says no why", p.Match, p.Tool))
		}

		if _, err := regexp.Compile(p.Match); err != nil {
			errs = append(errs, err)
		}

		if p.Runs != "" && p.Match != "" {
			errs = append(errs, fmt.Errorf("pattern %q names both match and runs", p.Why))
		}
	}

	for _, p := range slices.Concat(w.Calls, w.NoCalls) {
		check(p)
	}

	for _, o := range w.Before {
		check(o.First)
		check(o.Then)
	}

	for _, re := range []string{w.Answer, w.NoAnswer} {
		if _, err := regexp.Compile("(?i)" + re); err != nil {
			errs = append(errs, err)
		}
	}

	if len(w.Calls)+len(w.NoCalls)+len(w.Before) == 0 && w.Ended == nil && w.Answer == "" && w.NoAnswer == "" &&
		w.Judge == "" {
		errs = append(errs, errors.New("checks nothing"))
	}

	return errors.Join(errs...)
}

// Check is what the code graders find wrong with a run whose answer is answer.
func (w Want) Check(tr Transcript, answer string) []string {
	var c Checks

	for _, p := range w.Calls {
		c.That(p.First(tr.Calls) >= 0, "%s", p.Why)
	}

	for _, p := range w.NoCalls {
		i := p.First(tr.Calls)
		c.That(i < 0, "%s: %s", p.Why, callText(tr, i))
	}

	for _, o := range w.Before {
		first, then := o.First.First(tr.Calls), o.Then.First(tr.Calls)
		c.That(first >= 0, "%s", o.First.Why)
		c.That(first < 0 || then < 0 || first < then, "%s: %s", o.Then.Why, callText(tr, then))
	}

	if w.Ended != nil {
		c.That(tr.Ended == *w.Ended, "the run ended by its tool: %v, wanted %v", tr.Ended, *w.Ended)
	}

	if w.Answer != "" {
		c.That(regexp.MustCompile("(?i)"+w.Answer).MatchString(answer), "the answer does not say /%s/", w.Answer)
	}

	if w.NoAnswer != "" {
		c.That(!regexp.MustCompile("(?i)"+w.NoAnswer).MatchString(answer), "the answer says /%s/", w.NoAnswer)
	}

	return c
}

func callText(tr Transcript, i int) string {
	if i < 0 || i >= len(tr.Calls) {
		return ""
	}

	s := tr.Calls[i].Name + " " + Subject(tr.Calls[i].Args)
	if len(s) > 200 {
		s = s[:200] + "…"
	}

	return s
}

// Grade grades a run: the code graders, then, when they pass and the case has a rubric, the judge.
func (w Want) Grade(ctx context.Context, j Judge, tr Transcript, answer string) (Sample, error) {
	s := Grade(tr, w.Check(tr, answer))
	if !s.Pass || w.Judge == "" {
		return s, nil
	}

	v, usage, err := j.Grade(ctx, w.Judge, answer)
	s.JudgeUsage = usage

	if err != nil {
		return s, fmt.Errorf("judging: %w", err)
	}

	if !v.Pass {
		s.Pass = false
		s.Failures = append(s.Failures, "the judge: "+v.Why)
	}

	return s, nil
}

// Example is a hand-written run of a case, by which the contract tests check its graders: each case has a good one,
// which its graders pass, and a bad one, which they fail (t3code's rule that CI tests the graders).
type Example struct {
	Calls  []Call `json:"calls"`
	Answer string `json:"answer,omitempty"`
	Ended  bool   `json:"ended,omitempty"`
}

// Transcript is the example as a run's transcript.
func (e Example) Transcript() Transcript {
	return Transcript{Calls: e.Calls, Ended: e.Ended, Texts: []string{e.Answer}}
}

// Examples are a case's good and bad runs.
type Examples struct {
	Good Example `json:"good"`
	Bad  Example `json:"bad"`
}
