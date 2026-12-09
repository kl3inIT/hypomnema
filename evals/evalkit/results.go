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
	PromptTokens     int
	CompletionTokens int
	CostUSD          float64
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
		default:
			s.Errors++
		}

		s.PromptTokens += res.Usage.PromptTokens
		s.CompletionTokens += res.Usage.CompletionTokens
		s.CostUSD += res.Usage.CostUSD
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
	b.WriteString("| Model | Passed | Errors | Prompt tokens | Completion tokens | Cost (USD) |\n")
	b.WriteString("|---|---|---|---|---|---|\n")

	for _, s := range r.Scores() {
		fmt.Fprintf(&b, "| %s | %d/%d | %d | %d | %d | %.4f |\n",
			s.Model, s.Passed, s.Scored, s.Errors, s.PromptTokens, s.CompletionTokens, s.CostUSD)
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

// Compare lists, for each model and case of r that base also ran, where the outcome changed, and each model's score
// before and after.
func (r Report) Compare(base Report) string {
	key := func(res Result) string { return res.Model + "\x00" + res.Case }

	before := map[string]string{}
	for _, res := range base.Results {
		before[key(res)] = res.Outcome
	}

	var b strings.Builder

	b.WriteString("| Model | Before | After |\n|---|---|---|\n")

	baseScores := map[string]Score{}
	for _, s := range base.Scores() {
		baseScores[s.Model] = s
	}

	for _, s := range r.Scores() {
		was, ok := baseScores[s.Model]
		if !ok {
			continue
		}

		fmt.Fprintf(&b, "| %s | %d/%d | %d/%d |\n", s.Model, was.Passed, was.Scored, s.Passed, s.Scored)
	}

	var changed []string

	for _, res := range r.Results {
		if was, ok := before[key(res)]; ok && was != res.Outcome {
			changed = append(changed, fmt.Sprintf("- %s %s: %s → %s", res.Model, res.Case, was, res.Outcome))
		}
	}

	slices.Sort(changed)

	if len(changed) > 0 {
		b.WriteString("\n" + strings.Join(changed, "\n") + "\n")
	}

	return b.String()
}
