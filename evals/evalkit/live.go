package evalkit

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// Env is what a case's run is given in a live run.
type Env struct {
	Gateway        Gateway
	Judge          Judge
	Steps          int
	CompactTrigger int
}

// Eval is one eval: its cases, the models it runs on, and how a case is run and graded on a model.
type Eval[C any] struct {
	Name    string
	Cases   []C
	Meta    func(C) Meta
	Models  func(ctx context.Context, o *Options) ([]Model, error)
	Samples int
	Run     func(ctx context.Context, env Env, m Model, c C) (Sample, error)
}

// RunLive runs the eval on every model, each case sampled, writes the report and logs its summary, and its
// comparison with the baseline when one is named. It is skipped without -live, so CI, which runs only the graders'
// and the cases' tests, never calls a model.
func RunLive[C any](t *testing.T, o *Options, e Eval[C]) Report {
	t.Helper()

	if o == nil || !o.Live {
		t.Skip("pass -args -live, with HYPOMNEMA_GATEWAY_URL and HYPOMNEMA_GATEWAY_KEY, to run the eval on models")
	}

	gw, err := GatewayFromEnv()
	if err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()

	models, err := e.Models(ctx, o)
	if err != nil {
		t.Fatalf("reading the models to run: %v", err)
	}

	cases := Select(e.Cases, o.Cases, func(c C) string { return e.Meta(c).Name })
	if len(cases) == 0 {
		t.Fatalf("no case named %v", o.Cases)
	}

	samples := o.Samples
	if samples == 0 {
		samples = e.Samples
	}

	env := Env{
		Gateway:        gw,
		Judge:          Judge{Chat: gw, Model: ParseModel(o.Judge)},
		Steps:          o.Steps,
		CompactTrigger: o.CompactTrigger,
	}
	report := Report{Eval: e.Name, Label: o.Label, Started: time.Now().UTC(), Models: models}

	budget := NewBudget(o.Budget)
	results := make([]Result, len(models)*len(cases))
	limit := make(chan struct{}, max(o.Concurrency, 1))

	var wg sync.WaitGroup

	for mi, m := range models {
		for ci, c := range cases {
			wg.Go(func() {
				limit <- struct{}{}
				defer func() { <-limit }()

				meta := e.Meta(c)
				sampled := RunSamples(ctx, samples, budget.Run(func() (Sample, error) {
					return e.Run(ctx, env, m, c)
				}))
				results[mi*len(cases)+ci] = Result{
					Model: m.ID(), Case: meta.Name, Control: meta.Control, Expect: meta.Expect, Sampled: sampled,
				}

				t.Logf("%s %s: %s", m.ID(), meta.Name, sampled.Outcome)
			})
		}
	}

	wg.Wait()

	report.Results = results

	path, err := report.Write(o.Out)
	if err != nil {
		t.Errorf("writing the results: %v", err)
	}

	t.Logf("results: %s\n\n%s", path, report.Summary())

	if o.Baseline != "" {
		base, err := ReadReport(o.Baseline)
		if err != nil {
			t.Errorf("reading the baseline: %v", err)
		} else {
			t.Logf("against %s:\n\n%s", o.Baseline, report.Compare(base))
		}
	}

	var skipped []string

	for _, r := range results {
		if r.Outcome == Skipped {
			skipped = append(skipped, r.Model+" "+r.Case)
		}
	}

	if len(skipped) > 0 {
		t.Logf("the budget of $%.2f was reached at $%.2f; skipped %d (model, case): %s", o.Budget, budget.Spent(),
			len(skipped), strings.Join(skipped, ", "))
	}

	for _, r := range results {
		if r.Outcome == Errored {
			t.Errorf("%s %s could not be run: %s", r.Model, r.Case, r.Samples[0].Error)
		}
	}

	return report
}
