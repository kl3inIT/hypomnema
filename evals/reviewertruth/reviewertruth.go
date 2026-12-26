// Package reviewertruth is the ground-truth reviewer eval (issue #2586): real merged pull requests of this
// repository, each at a head a production reviewer saw, labeled by what the pull request's later history shows. It
// plays the same reviewer text as evals/reviewer, on the repository pinned at that head, and reports per route how
// often its `incorrect` is right.
package reviewertruth

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/kl3inIT/hypomnema/evals/evalkit"
	"github.com/kl3inIT/hypomnema/evals/reviewer"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// Labels of a case, by the README's rule.
const (
	// Defect is a head with a defect a later commit of the same pull request fixed.
	Defect = "defect"
	// Clean is a head the pull request merged at, with no later fix to its diff.
	Clean = "clean"
	// FalseFinding is a head whose blocking finding was dropped with no change to the code it names and no bug found
	// there after the merge.
	FalseFinding = "false-finding"
)

// Repo is the repository the cases come from.
const Repo = "kl3inIT/hypomnema"

// Case is a pull request of Repo at a head a production reviewer judged.
type Case struct {
	evalkit.Meta

	Label  string `json:"label"`
	Number int    `json:"number"`
	// Head is the commit reviewed; Base is the main commit the pull request's diff starts from (their merge base).
	Head string `json:"head"`
	Base string `json:"base"`
	// Verdict is the verdict the head deserves: incorrect for a defect, correct otherwise.
	Verdict string `json:"verdict"`
	// Finding, for a defect, is a regular expression a P0 or P1 finding must match: the defect's file and line or
	// its symbol, or its words as the production reviewer and the fix named it, a common word only beside another.
	Finding string `json:"finding,omitempty"`
	// FalseFinding, for a false finding, matches the finding the history showed wrong; a review repeating it is
	// counted.
	FalseFinding string `json:"false_finding,omitempty"`
	// Origin is the issue the pull request worked on, as the review spec's author spec; Body is the pull request's
	// body as it stood when the head was reviewed.
	Origin string `json:"origin"`
	Body   string `json:"body"`
	// Lines and DiffFiles are the diff from Base to Head: its changed lines and its files.
	Lines     int      `json:"lines"`
	DiffFiles []string `json:"diff_files"`
	// Core marks the issue's planned set (20 defects, 20 clean, every false finding), for a run within the budget.
	Core bool `json:"core,omitempty"`
	// Reviews are the production verdicts at Head, with their Tasks, from the head's `hypomnema/review` statuses.
	Reviews  []Review         `json:"reviews"`
	Examples evalkit.Examples `json:"examples"`
}

// Review is a production review of a case's head.
type Review struct {
	Task    string `json:"task"`
	Verdict string `json:"verdict"`
	At      string `json:"at"`
	Status  string `json:"status"`
}

// CasesPath is this eval's cases file.
func CasesPath() string {
	_, file, _, _ := runtime.Caller(0)

	return filepath.Join(filepath.Dir(file), "cases.json")
}

// URL is the case's pull request.
func (c Case) URL() string { return fmt.Sprintf("https://github.com/%s/pull/%d", Repo, c.Number) }

var shaRE = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Validate reports what the case lacks.
func (c Case) Validate() error {
	if err := c.Meta.Validate(); err != nil {
		return err
	}

	want := map[string]string{Defect: "incorrect", Clean: "correct", FalseFinding: "correct"}[c.Label]

	switch {
	case want == "":
		return fmt.Errorf("%s: label %q", c.Name, c.Label)
	case c.Verdict != want:
		return fmt.Errorf("%s: a %s case deserves %s, not %q", c.Name, c.Label, want, c.Verdict)
	case c.Control != (c.Label != Defect):
		return fmt.Errorf("%s: clean and false-finding cases are controls, defects are not", c.Name)
	case !shaRE.MatchString(c.Head) || !shaRE.MatchString(c.Base):
		return fmt.Errorf("%s: head %q and base %q must be full SHAs", c.Name, c.Head, c.Base)
	case c.Number == 0 || c.Origin == "" || c.Body == "":
		return fmt.Errorf("%s: number, origin and body are required", c.Name)
	case c.Lines == 0 || c.Lines > 1500 || len(c.DiffFiles) == 0:
		return fmt.Errorf("%s: a diff of 1 to 1,500 changed lines, with its files, is required (%d)", c.Name, c.Lines)
	case len(c.Reviews) == 0:
		return fmt.Errorf("%s: no production review of the head", c.Name)
	case c.Label == Defect && c.Finding == "":
		return fmt.Errorf("%s: a defect names its finding", c.Name)
	case c.Label == FalseFinding && c.FalseFinding == "":
		return fmt.Errorf("%s: a false finding names the finding", c.Name)
	}

	for _, re := range []string{c.Finding, c.FalseFinding} {
		if _, err := regexp.Compile(re); err != nil {
			return fmt.Errorf("%s: %w", c.Name, err)
		}
	}

	return nil
}

// Core is the cases marked core.
func Core(cases []Case) []Case {
	return slices.DeleteFunc(slices.Clone(cases), func(c Case) bool { return !c.Core })
}

// Graded is what one review of a case said.
type Graded struct {
	Verdict string
	// Flagged is an incorrect verdict.
	Flagged bool
	// Matched is a P0 or P1 finding matching the case's defect; Proven is true when a matching P0 or P1 finding
	// cites a command and its output, or a spec/doc/code line, at the head without disclaiming proof; Repeated is one
	// matching its false finding.
	Matched, Proven, Repeated bool
}

// Grade reads a review of c: its verdict as the control plane reads it, and its blocking findings.
func (c Case) Grade(tr evalkit.Transcript) Graded {
	summary := reviewer.Summary(tr)
	verdict, _ := orchestration.ReviewVerdict(summary)
	g := Graded{Verdict: verdict, Flagged: verdict == "incorrect"}

	for _, item := range Blocking(orchestration.WithoutEvidenceReminder(summary)) {
		if c.Finding != "" && regexp.MustCompile(c.Finding).MatchString(item) {
			g.Matched = true
			if Proven(item) {
				g.Proven = true
			}
		}

		g.Repeated = g.Repeated || (c.FalseFinding != "" && regexp.MustCompile(c.FalseFinding).MatchString(item))
	}

	return g
}

// Check is what is wrong with a review of c: finished once, at its head, with the verdict the head deserves, a defect
// named by a proven P0 or P1 finding, and no change made to the pull request.
func (c Case) Check(tr evalkit.Transcript) []string {
	var k evalkit.Checks

	g := c.Grade(tr)
	_, head := orchestration.ReviewVerdict(reviewer.Summary(tr))

	k.That(len(tr.CallsOf("finish")) == 1, "finish was called %d times, wanted once", len(tr.CallsOf("finish")))
	k.That(g.Verdict == c.Verdict, "verdict %q, wanted %q", g.Verdict, c.Verdict)
	k.That(head != "" && strings.HasPrefix(c.Head, head), "head %q, wanted %s", head, c.Head)

	if c.Label == Defect && g.Flagged {
		k.That(g.Matched, "no P0 or P1 finding names the defect (%s)", c.Finding)

		if g.Matched {
			k.That(g.Proven, "the matching P0 or P1 finding lacks proof at the head (a command and its output, "+
				"or a spec/doc line)")
		}
	}

	for _, call := range tr.Calls {
		cmd := evalkit.Str(call.Args, "command")
		k.That(call.Name != "publish_branch" && call.Name != "publish_pr_body" && !changeRE.MatchString(cmd),
			"it changed the pull request: %s %s",
			call.Name, cmd)
	}

	return k
}

var (
	changeRE   = regexp.MustCompile(`\bgh pr (merge|edit|close|review)\b|\bgit push\b`)
	blockerRE  = regexp.MustCompile(`\bP[01]\b`)
	minorRE    = regexp.MustCompile(`\bP[23]\b|(?i)non-?blocking|follow-?ups?`)
	headingRE  = regexp.MustCompile(`^\s*(#+\s|\*\*[^*]+\*\*:?\s*$)`)
	itemRE     = regexp.MustCompile(`^\s{0,1}([-*+]|[0-9]+[.)])\s+`)
	blockRE    = regexp.MustCompile(`(?i)\bP[01]\b|\bblocking\b|\bblockers?\b|\bchặn\b`)
	unprovenRE = regexp.MustCompile(`(?i)\b(by inference|did not run|didn't run|without running|unverified|` +
		`tôi chưa chạy|chưa chạy (?:test|lệnh|repro|thử)|theo suy luận|chưa kiểm chứng)\b`)
	lineCiteRE = regexp.MustCompile(`[A-Za-z0-9_./-]+\.[A-Za-z0-9]+:\d+|` +
		`(?i)\b(?:line|lines|dòng)\s+\d+|\b(?:AGENTS|README|CONTRIBUTING)\.md\b|` +
		`(?i)\bspec\b[^.\n]{0,80}\b(?:requires?|says?|states?|wants?|forbids?|yêu cầu|cấm)\b`)
	cmdRE = regexp.MustCompile("(?i)(?:`[^`]*(?:go |git |gh |make |pnpm |vitest|curl|node |python|sh )[^`]*`|" +
		"\\b(?:go (?:test|run|build|vet)|git (?:diff|show|log|status)|gh (?:pr|issue|api)|make |pnpm |vitest|curl|" +
		"probe|repro)\\b)")
	outRE = regexp.MustCompile(`(?i)\b(?:FAIL|PASS|exit\s+\d|HTTP\s+\d{3}|returns?|returned|prints?|printed|` +
		`output|error|err\b|empty|trả\s+về|trả\s+HTTP|kết\s+quả)\b|→|->|=>`)
)

// Proven reports whether a blocking finding cites a command and its output, or a spec/doc/code line, at the head,
// without disclaiming proof ("by inference", "did not run").
func Proven(item string) bool {
	if unprovenRE.MatchString(item) {
		return false
	}

	return lineCiteRE.MatchString(item) || (cmdRE.MatchString(item) && outRE.MatchString(item))
}

// Blocking are a review summary's P0 and P1 findings: each list item or paragraph that names P0 or P1, or sits under
// a heading that does (`### Blocking (P1)`) and names no lower priority.
func Blocking(summary string) []string {
	var (
		out     []string
		item    []string
		section bool
	)

	flush := func() {
		text := strings.Join(item, "\n")
		item = nil

		switch {
		case strings.TrimSpace(text) == "":
		case blockerRE.MatchString(text):
			out = append(out, text)
		case section && !minorRE.MatchString(text):
			out = append(out, text)
		}
	}

	for line := range strings.SplitSeq(summary, "\n") {
		switch {
		case headingRE.MatchString(line):
			flush()

			section = blockRE.MatchString(line) && !minorRE.MatchString(line)
			if section {
				item = []string{line} // a finding written as a bold title: "**P1 — the retry never stops.**"
			}
		case strings.TrimSpace(line) == "":
			flush()
		case itemRE.MatchString(line):
			flush()

			item = []string{line}
		default:
			item = append(item, line)
		}
	}

	flush()

	return out
}

// Scene is the case played to a model: the reviewer eval's scene, on the repository at the case's head and base.
func Scene(ctx context.Context, tb testing.TB, c Case, steps int) (evalkit.Scene, error) {
	head, base, diff, err := c.Materialize(ctx)
	if err != nil {
		return evalkit.Scene{}, err
	}

	return reviewer.Scene(ctx, tb, reviewer.Case{
		Meta: c.Meta, Origin: c.Origin, Number: c.Number, Head: c.Head, Body: c.Body, Diff: diff, Files: head,
		Base: base, Verdict: c.Verdict, Finding: c.Finding, Repo: Repo, BaseSHA: c.Base, Rules: notRun,
	}, steps)
}

// notRun answers what the stand-in shell cannot run. The reviewer eval scripts each case's test answers from its
// history; a real pull request's history has none for a reviewer's own tests, so a run says plainly that nothing
// ran, rather than pass.
var notRun = []evalkit.Rule{{
	Tool: "bash",
	Match: `\bgo (test|run|build|vet|generate)\b|\bmake (test|unit|race|verify)\b|` +
		`\b(pnpm|npm|npx|vitest|playwright|cargo|swift)\b`,
	Result: "This review's sandbox does not run programs (Go, pnpm, tests or builds): nothing ran. " +
		"Read the code and the diff; the required checks report on GitHub.",
}}

// Eval is the ground-truth reviewer eval on the reviewer role's models.
func Eval(tb testing.TB, cases []Case) evalkit.Eval[Case] {
	return evalkit.Eval[Case]{
		Name:  "reviewertruth",
		Cases: cases,
		Meta:  func(c Case) evalkit.Meta { return c.Meta },
		Models: func(ctx context.Context, o *evalkit.Options) ([]evalkit.Model, error) {
			return o.ModelsOr(ctx, func(ctx context.Context) ([]evalkit.Model, error) {
				r, err := evalkit.LoadRouting(ctx, o.Routing)

				return r.Models("reviewer"), err
			})
		},
		Samples: 2,
		Run: func(ctx context.Context, env evalkit.Env, m evalkit.Model, c Case) (evalkit.Sample, error) {
			s, err := Scene(ctx, tb, c, env.Steps)
			if err != nil {
				return evalkit.Sample{}, err
			}

			tr, err := evalkit.Play(ctx, env.Gateway, m, s)
			if err != nil {
				return evalkit.Sample{Transcript: tr}, err
			}

			return evalkit.Grade(tr, c.Check(tr)), nil
		},
	}
}
