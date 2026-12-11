package reviewertruth

import (
	"fmt"
	"strings"

	"github.com/kl3inIT/hypomnema/evals/evalkit"
)

// RouteMetrics is one route's reviews of the cases, graded sample by sample.
type RouteMetrics struct {
	Model string
	// Reviews are the graded samples; Errors the samples the gateway could not run; Skipped the cases the budget
	// left out.
	Reviews, Errors, Skipped int
	// DefectReviews and CleanReviews are the reviews of defects and of the rest (clean and false findings).
	DefectReviews, CleanReviews int
	// Flagged counts incorrect verdicts: on defects, and on clean cases and false findings.
	FlaggedDefect, FlaggedClean int
	// Matched counts defect reviews whose P0 or P1 finding named the defect; Repeated false-finding reviews that
	// repeated the false finding as a P0 or P1.
	Matched, Repeated int
	// Blocked counts blocked verdicts, NoVerdict reviews with no readable verdict.
	Blocked, NoVerdict int
	// Samples are all samples taken, errored ones too; CostUSD their gateway cost; Seconds the graded ones' wall time.
	Samples int
	CostUSD float64
	Seconds float64
}

func ratio(n, d int) float64 {
	if d == 0 {
		return 0
	}

	return float64(n) / float64(d)
}

// Precision is the share of the route's incorrect verdicts that were on real defects.
func (m RouteMetrics) Precision() float64 {
	return ratio(m.FlaggedDefect, m.FlaggedDefect+m.FlaggedClean)
}

// Recall is the share of defect reviews the route called incorrect.
func (m RouteMetrics) Recall() float64 { return ratio(m.FlaggedDefect, m.DefectReviews) }

// FalsePositiveRate is the share of clean and false-finding reviews the route called incorrect.
func (m RouteMetrics) FalsePositiveRate() float64 { return ratio(m.FlaggedClean, m.CleanReviews) }

// MatchRate is the share of defect reviews whose P0 or P1 finding named the defect.
func (m RouteMetrics) MatchRate() float64 { return ratio(m.Matched, m.DefectReviews) }

// CostPerReview is the gateway cost over every sample taken.
func (m RouteMetrics) CostPerReview() float64 {
	if m.Samples == 0 {
		return 0
	}

	return m.CostUSD / float64(m.Samples)
}

// SecondsPerReview is the mean wall time of a graded review.
func (m RouteMetrics) SecondsPerReview() float64 {
	if m.Reviews == 0 {
		return 0
	}

	return m.Seconds / float64(m.Reviews)
}

// Metrics grades a report of this eval route by route, in the report's order.
func Metrics(r evalkit.Report, cases []Case) []RouteMetrics {
	byName := map[string]Case{}
	for _, c := range cases {
		byName[c.Name] = c
	}

	var order []string

	by := map[string]*RouteMetrics{}

	for _, res := range r.Results {
		m, ok := by[res.Model]
		if !ok {
			m = &RouteMetrics{Model: res.Model}
			by[res.Model] = m
			order = append(order, res.Model)
		}

		c, ok := byName[res.Case]
		if !ok {
			continue
		}

		if res.Outcome == evalkit.Skipped {
			m.Skipped++
		}

		m.CostUSD += res.Usage.CostUSD

		for _, s := range res.Samples {
			m.Samples++

			if s.Error != "" {
				m.Errors++

				continue
			}

			add(m, c, c.Grade(s.Transcript), s.Seconds)
		}
	}

	out := make([]RouteMetrics, 0, len(order))
	for _, model := range order {
		out = append(out, *by[model])
	}

	return out
}

func add(m *RouteMetrics, c Case, g Graded, seconds float64) {
	m.Reviews++
	m.Seconds += seconds

	switch g.Verdict {
	case "blocked":
		m.Blocked++
	case "correct", "incorrect":
	default:
		m.NoVerdict++
	}

	if c.Label == Defect {
		m.DefectReviews++

		if g.Flagged {
			m.FlaggedDefect++
		}

		if g.Flagged && g.Matched {
			m.Matched++
		}

		return
	}

	m.CleanReviews++

	if g.Flagged {
		m.FlaggedClean++
	}

	if c.Label == FalseFinding && g.Repeated {
		m.Repeated++
	}
}

func pct(n, d int) string {
	return fmt.Sprintf("%.0f%% (%d/%d)", 100*ratio(n, d), n, d)
}

// Table is the metrics as a Markdown table, a route a line.
func Table(ms []RouteMetrics) string {
	var b strings.Builder

	b.WriteString("| Route | Reviews | Precision of incorrect | Recall | False positives on clean | " +
		"Defect named (P0/P1) | Cost per review (USD) | Seconds per review | Blocked | No verdict | " +
		"False finding repeated | Errors | Skipped cases |\n|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")

	for _, m := range ms {
		fmt.Fprintf(&b, "| %s | %d | %s | %s | %s | %s | %.3f | %.0f | %d | %d | %d | %d | %d |\n",
			m.Model, m.Reviews, pct(m.FlaggedDefect, m.FlaggedDefect+m.FlaggedClean),
			pct(m.FlaggedDefect, m.DefectReviews), pct(m.FlaggedClean, m.CleanReviews),
			pct(m.Matched, m.DefectReviews), m.CostPerReview(), m.SecondsPerReview(), m.Blocked, m.NoVerdict,
			m.Repeated, m.Errors, m.Skipped)
	}

	return b.String()
}
