package evalkit

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"strings"
	"time"
)

// Sample is one run of a case and its grade.
type Sample struct {
	Pass       bool       `json:"pass"`
	Failures   []string   `json:"failures,omitempty"`
	Error      string     `json:"error,omitempty"`
	Transcript Transcript `json:"transcript"`
	JudgeUsage Usage      `json:"judge_usage"`
	// Seconds is the sample's wall time.
	Seconds float64 `json:"seconds,omitempty"`
}

// Outcomes of a case.
const (
	Passed  = "pass"
	Failed  = "fail"
	Errored = "error"
	// Skipped is a case none of whose samples started because the run's budget was spent.
	Skipped = "skipped"
)

// Sampled is a case's samples and its outcome: it fails when half or more of its graded samples fail (t3code's rule,
// issue #945 design row 3). A sample the gateway could not run is not graded; a case none of whose samples could be
// run is an error, left out of the score.
type Sampled struct {
	Outcome      string   `json:"outcome"`
	Samples      []Sample `json:"samples"`
	Usage        Usage    `json:"usage"`
	Compactions  int      `json:"compactions,omitempty"`
	SummaryUsage Usage    `json:"summary_usage,omitzero"`
}

// RunSamples takes n samples of run (2 when n is 0), and one more while the graded ones are evenly split, as t3code
// and the issue's design take a third sample when two disagree. A sample whose run errs is tried once again; none is
// taken once ctx is done, nor once run returns ErrOverBudget.
func RunSamples(ctx context.Context, n int, run func() (Sample, error)) Sampled {
	if n <= 0 {
		n = 2
	}

	var out Sampled

	// once runs a sample; a panic in it (a stand-in tool meeting a command it cannot take) is its error, not the
	// whole run's.
	once := func() (s Sample, err error) {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("the sample panicked: %v\n%s", r, debug.Stack())
			}
		}()

		if err := ctx.Err(); err != nil {
			return Sample{}, err
		}

		start := time.Now()
		s, err = run()
		s.Seconds = time.Since(start).Seconds()

		return s, err
	}

	over := false

	// A run that errs may have spent tokens before it did (a 502 on a later turn): they count with the retry's.
	take := func() {
		s, err := once()
		if errors.Is(err, ErrOverBudget) {
			over = true

			return
		}

		if err != nil {
			out.Usage.Add(s.Transcript.Usage)
			out.Usage.Add(s.JudgeUsage)
			out.Compactions += s.Transcript.Compactions
			out.SummaryUsage.Add(s.Transcript.SummaryUsage)

			s, err = once()
			if errors.Is(err, ErrOverBudget) {
				over = true
			}
		}

		if err != nil {
			s = Sample{Error: err.Error(), Transcript: s.Transcript, JudgeUsage: s.JudgeUsage}
		}

		out.Usage.Add(s.Transcript.Usage)
		out.Usage.Add(s.JudgeUsage)
		out.Compactions += s.Transcript.Compactions
		out.SummaryUsage.Add(s.Transcript.SummaryUsage)
		out.Samples = append(out.Samples, s)
	}

	for range n {
		if take(); over {
			break
		}
	}

	if pass, fail := out.counts(); !over && pass > 0 && pass == fail && ctx.Err() == nil {
		take()
	}

	out.Outcome = out.decide()
	if pass, fail := out.counts(); over && pass+fail == 0 {
		out.Outcome = Skipped
	}

	return out
}

func (s Sampled) counts() (pass, fail int) {
	for _, x := range s.Samples {
		switch {
		case x.Error != "":
		case x.Pass:
			pass++
		default:
			fail++
		}
	}

	return pass, fail
}

func (s Sampled) decide() string {
	pass, fail := s.counts()

	switch {
	case pass+fail == 0:
		return Errored
	case 2*fail >= pass+fail:
		return Failed
	default:
		return Passed
	}
}

// Grade is a sample's verdict from a list of failures: it passes when there is none.
func Grade(tr Transcript, failures []string) Sample {
	return Sample{Pass: len(failures) == 0, Failures: failures, Transcript: tr}
}

// Checks collects failures: each check that does not hold adds its description.
type Checks []string

// That adds why when ok is false.
func (c *Checks) That(ok bool, format string, args ...any) {
	if !ok {
		*c = append(*c, fmt.Sprintf(format, args...))
	}
}

// String is the failures, one a line.
func (c *Checks) String() string { return strings.Join(*c, "\n") }
