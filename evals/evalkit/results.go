package evalkit

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

// Result is one case on one model.
type Result struct {
	Model   string `json:"model"`
	Case    string `json:"case"`
	Control bool   `json:"control,omitempty"`
	Expect  string `json:"expect"`
	Sampled
}

// Report is a live run of one eval: kept out of Git under evals/results/, and compared with an earlier one of the
// same models (never with an absolute score; t3code's baseline rule).
type Report struct {
	Eval    string    `json:"eval"`
	Label   string    `json:"label,omitempty"`
	Started time.Time `json:"started"`
	Models  []Model   `json:"models"`
	Results []Result  `json:"results"`
}

// ResultsDir is evals/results of this checkout, which .gitignore keeps out of Git.
func ResultsDir() string {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return filepath.Join("evals", "results")
	}

	return filepath.Join(filepath.Dir(file), "..", "results")
}

// Write writes the report to path, or to evals/results/<eval>-<time>.json when path is "", and returns where.
func (r Report) Write(path string) (string, error) {
	if path == "" {
		path = filepath.Join(ResultsDir(), fmt.Sprintf("%s-%s.json", r.Eval, r.Started.UTC().Format("20060102T150405Z")))
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return "", err
	}

	raw, err := json.MarshalIndent(r, "", " ")
	if err != nil {
		return "", err
	}

	return path, os.WriteFile(path, raw, 0o600)
}

// ReadReport reads a results file.
func ReadReport(path string) (Report, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // a results file the person running the eval names
	if err != nil {
		return Report{}, err
	}

	var r Report
	if err := json.Unmarshal(raw, &r); err != nil {
		return Report{}, fmt.Errorf("reading %s: %w", path, err)
	}

	return r, nil
}

// Score is a model's line in a report.
type Score struct {
	Model            string
	Passed, Scored   int
	Errors           int
	Skipped          int
	PromptTokens     int
	CacheWriteTokens int
	CompletionTokens int
	CostUSD          float64
	Compactions      int
	SummaryCostUSD   float64
}

// Scores are the report's lines, a model each, in the report's order of models.
func (r Report) Scores() []Score {
	var order []string

	by := map[string]*Score{}

	for _, res := range r.Results {
		s, ok := by[res.Model]
		if !ok {
			s = &Score{Model: res.Model}
			by[res.Model] = s
			order = append(order, res.Model)
		}

		switch res.Outcome {
		case Passed:
			s.Passed++
			s.Scored++
		case Failed:
			s.Scored++
		case Skipped:
			s.Skipped++
		default:
			s.Errors++
		}

		s.PromptTokens += res.Usage.PromptTokens
		s.CacheWriteTokens += res.Usage.CacheWriteTokens
		s.CompletionTokens += res.Usage.CompletionTokens
		s.CostUSD += res.Usage.CostUSD
		s.Compactions += res.Compactions
		s.SummaryCostUSD += res.SummaryUsage.CostUSD
	}

	out := make([]Score, 0, len(order))
	for _, m := range order {
		out = append(out, *by[m])
	}

	return out
}

// Summary is the report as a Markdown table: a model a line, its cases passed, tokens and cost.
func (r Report) Summary() string {
	var b strings.Builder

	fmt.Fprintf(&b, "%s %s (%s)\n\n", r.Eval, r.Label, r.Started.UTC().Format(time.RFC3339))
	b.WriteString("| Model | Passed | Errors | Prompt tokens | Completion tokens | Cost (USD) | " +
		"Cache writes | Compactions | Summary cost (USD) | Skipped |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|---|---|\n")

	for _, s := range r.Scores() {
		fmt.Fprintf(&b, "| %s | %d/%d | %d | %d | %d | %.4f | %d | %d | %.4f | %d |\n",
			s.Model, s.Passed, s.Scored, s.Errors, s.PromptTokens, s.CompletionTokens, s.CostUSD,
			s.CacheWriteTokens, s.Compactions, s.SummaryCostUSD, s.Skipped)
	}

	b.WriteString("\n| Model | Case | Outcome | Samples |\n|---|---|---|---|\n")

	for _, res := range r.Results {
		marks := make([]string, 0, len(res.Samples))
		for _, s := range res.Samples {
			switch {
			case s.Error != "":
				marks = append(marks, "E")
			case s.Pass:
				marks = append(marks, "P")
			default:
				marks = append(marks, "F")
			}
		}

		fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", res.Model, res.Case, res.Outcome, strings.Join(marks, ""))
	}

	return b.String()
}

// Compare is, for each model both reports ran, its score before and after on the cases both scored (a case that
// errs or is missing on one side is left out of both scores and named), then the cases whose outcome changed.
func (r Report) Compare(base Report) string {
	type pair struct{ before, after string }

	const notRun = "not run"

	var models []string

	cases := map[string]map[string]*pair{}
	order := map[string][]string{}

	at := func(model, name string) *pair {
		if cases[model] == nil {
			cases[model] = map[string]*pair{}
			models = append(models, model)
		}

		p, ok := cases[model][name]
		if !ok {
			p = &pair{before: notRun, after: notRun}
			cases[model][name] = p
			order[model] = append(order[model], name)
		}

		return p
	}

	for _, res := range base.Results {
		at(res.Model, res.Case).before = res.Outcome
	}

	for _, res := range r.Results {
		at(res.Model, res.Case).after = res.Outcome
	}

	scored := func(o string) bool { return o == Passed || o == Failed }

	var (
		b       strings.Builder
		changed []string
	)

	b.WriteString("| Model | Cases compared | Before | After | Left out |\n|---|---|---|---|---|\n")

	for _, m := range models {
		var (
			compared, before, after int
			left                    []string
			ranBefore, ranAfter     bool
		)

		for _, name := range order[m] {
			p := cases[m][name]
			ranBefore = ranBefore || p.before != notRun
			ranAfter = ranAfter || p.after != notRun

			if !scored(p.before) || !scored(p.after) {
				var why []string
				if !scored(p.before) {
					why = append(why, "before: "+p.before)
				}

				if !scored(p.after) {
					why = append(why, "after: "+p.after)
				}

				left = append(left, fmt.Sprintf("%s (%s)", name, strings.Join(why, ", ")))

				continue
			}

			compared++

			if p.before != p.after {
				changed = append(changed, fmt.Sprintf("- %s %s: %s → %s", m, name, p.before, p.after))
			}

			if p.before == Passed {
				before++
			}

			if p.after == Passed {
				after++
			}
		}

		if !ranBefore || !ranAfter {
			continue
		}

		fmt.Fprintf(&b, "| %s | %d | %d/%d | %d/%d | %s |\n", m, compared, before, compared, after, compared,
			strings.Join(left, "; "))
	}

	slices.Sort(changed)

	if len(changed) > 0 {
		b.WriteString("\n" + strings.Join(changed, "\n") + "\n")
	}

	return b.String()
}
