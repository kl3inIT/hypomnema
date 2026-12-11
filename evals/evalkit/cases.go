package evalkit

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
)

// Options are a live run's flags, the same for every eval (t3code's --model, --case, --samples, --baseline, --out).
// They follow `-args` on `go test`'s command line, as in
// `go test ./evals/worker -run TestLive -count=1 -timeout 3h -args -live -samples 2`.
type Options struct {
	Live           bool
	Models         []string
	Cases          []string
	Samples        int
	Baseline       string
	Out            string
	Routing        string
	Bots           string
	BotPersona     string
	Judge          string
	Steps          int
	Concurrency    int
	Label          string
	CompactTrigger int
	// Budget is the dollars of gateway cost the run may spend; 0 is no limit.
	Budget float64
}

type listFlag struct{ v *[]string }

func (l listFlag) String() string {
	if l.v == nil {
		return ""
	}

	return strings.Join(*l.v, ",")
}

func (l listFlag) Set(s string) error {
	for part := range strings.SplitSeq(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			*l.v = append(*l.v, part)
		}
	}

	return nil
}

// Flags registers the options on fs; call it from TestMain, before the flags are parsed.
func Flags(fs *flag.FlagSet) *Options {
	o := &Options{}
	fs.BoolVar(&o.Live, "live", false,
		"call the models through the gateway (HYPOMNEMA_GATEWAY_URL, HYPOMNEMA_GATEWAY_KEY)")
	fs.Var(listFlag{&o.Models}, "model", "models to run, <provider>/<model>, comma-separated; default: the role routing's")
	fs.Var(listFlag{&o.Cases}, "case", "cases to run by name, comma-separated; default: all")
	fs.IntVar(&o.Samples, "samples", 0, "samples a case; a third is taken when two disagree; default: the eval's")
	fs.StringVar(&o.Baseline, "baseline", "", "an earlier results file to compare with, of the same models")
	fs.StringVar(&o.Out, "out", "", "where to write the results; default: evals/results/<eval>-<time>.json")
	fs.StringVar(&o.Routing, "routing", "", "`hypomnema roles routing --chains --json` saved to a file; default: run it")
	fs.StringVar(&o.Bots, "bots", "", "`hypomnema bots list --json` saved to a file; default: run it")
	fs.StringVar(&o.BotPersona, "bot-persona", "",
		"`hypomnema bots prompt --json <main Bot>` saved to a file (private: keep it out of Git); default: run it")
	fs.StringVar(&o.Judge, "judge", "claude-subscription/claude-sonnet-5-5", "the judge model, <provider>/<model>")
	fs.IntVar(&o.Steps, "steps", 0, "model turns a run may take; default: the eval's")
	fs.IntVar(&o.Concurrency, "concurrency", 4, "runs at the same time")
	fs.StringVar(&o.Label, "label", "", "a name for this run, kept in the results (such as baseline-1)")
	fs.Float64Var(&o.Budget, "budget", 0,
		"stop starting samples once the gateway cost the run recorded reaches this many dollars; 0 is no limit")
	fs.IntVar(&o.CompactTrigger, "compact-trigger", 0,
		"eval-only: compact a scene's history once context tokens reach this trigger (0 disables)")

	return o
}

// Meta is what every case says of itself: its name, the real Run, chat or pull request it comes from (with names
// and repositories replaced), whether it is a control (the right action is the ordinary one), and whether it is
// expected to pass always or usually (gemini-cli's ALWAYS_PASSES and USUALLY_PASSES).
type Meta struct {
	Name    string `json:"name"`
	Source  string `json:"source"`
	Control bool   `json:"control,omitempty"`
	Expect  string `json:"expect"`
}

// Validate reports what a case's meta lacks.
func (m Meta) Validate() error {
	var errs []error
	if m.Name == "" {
		errs = append(errs, errors.New("no name"))
	}

	if m.Source == "" {
		errs = append(errs, fmt.Errorf("%s: no source", m.Name))
	}

	if m.Expect != "always" && m.Expect != "usually" {
		errs = append(errs, fmt.Errorf("%s: expect is %q, not always or usually", m.Name, m.Expect))
	}

	return errors.Join(errs...)
}

// LoadCases reads a cases file: {"about": "...", "cases": [...]}.
func LoadCases[C any](path string) ([]C, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // an eval's own cases file, or one the person running it names
	if err != nil {
		return nil, fmt.Errorf("reading cases %s: %w", path, err)
	}

	var file struct {
		Cases []C `json:"cases"`
	}

	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("parsing cases %s: %w", path, err)
	}

	return file.Cases, nil
}

// Select keeps the cases named, all when names is empty.
func Select[C any](cases []C, names []string, name func(C) string) []C {
	if len(names) == 0 {
		return cases
	}

	return slices.DeleteFunc(slices.Clone(cases), func(c C) bool { return !slices.Contains(names, name(c)) })
}

// ModelsOr is the models named on the command line, else those of fromRouting.
func (o *Options) ModelsOr(ctx context.Context, fromRouting func(context.Context) ([]Model, error)) ([]Model, error) {
	if len(o.Models) == 0 {
		return fromRouting(ctx)
	}

	out := make([]Model, 0, len(o.Models))
	for _, id := range o.Models {
		out = append(out, ParseModel(id))
	}

	return out, nil
}
