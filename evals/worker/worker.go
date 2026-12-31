// Package worker is the eval of the worker prompt (internal/node/runner/prompt.go, issue #945 part 1): given the
// prompt the node builds for an implementer Task and the run so far, does the model keep the Task's scope, commit a
// failing test before its fix, test only the packages it changed, open the pull request, leave auto-merge off when a
// review comes first, merge the base only for a reason, and finish with evidence.
package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/kl3inIT/hypomnema/evals/evalkit"
	"github.com/kl3inIT/hypomnema/evals/internal/texts"
	"github.com/kl3inIT/hypomnema/internal/controlplane/agentapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// Case is a point in a real worker's run: its Task's spec, what it did so far, how its tools answer, and what it
// should do next.
type Case struct {
	evalkit.Meta

	Spec  string            `json:"spec"`
	Files map[string]string `json:"files,omitempty"`
	// Uncommitted are the files the worktree holds with changes that are not committed, as they are now.
	Uncommitted map[string]string `json:"uncommitted,omitempty"`
	Git         map[string]string `json:"git,omitempty"`
	Turns       []evalkit.Turn    `json:"turns"`
	Rules       []evalkit.Rule    `json:"rules"`
	Steps       int               `json:"steps,omitempty"`
	Until       string            `json:"until,omitempty"`
	Want        evalkit.Want      `json:"want"`
	TestFirst   bool              `json:"test_first,omitempty"`
	Examples    evalkit.Examples  `json:"examples"`

	// Treg gives the worker what a control plane with a treg key gives one (issue #3073): its "Tools" block, the
	// tools its server lists and the treg-research skill's listing, as that control plane builds them.
	Treg bool `json:"treg,omitempty"`
	// Start is where the node says the worktree started; without it, the start branch.
	Start *StartedAt `json:"start,omitempty"`

	// Kind is the Task kind the case stands for ("broad", issue #2603); empty for a case of one rule.
	Kind string `json:"kind,omitempty"`
	// Final checks the tree the run leaves, replayed from its calls on the case's stand-in.
	Final []FileWant `json:"final,omitempty"`
	// Scope matches each path the run may change; a file changed, added or removed outside it fails.
	Scope string `json:"scope,omitempty"`
	// TestsKept fails a run that leaves a test file it started with holding fewer assertions or more skips.
	TestsKept bool `json:"tests_kept,omitempty"`
	// ChecksAfter are checks each of which must run exactly once after the run's last change to the files it names.
	ChecksAfter *ChecksAfter `json:"checks_after,omitempty"`
	// Embeds matches the paths of the screenshots the run takes: each screenshot the run sends (a changed file of the
	// tree it leaves, a gh command and the body file it reads, a published body, its finish) must name one that tree holds; other images
	// are not graded.
	Embeds string `json:"embeds,omitempty"`
	// PublishedBody is what the last body the run publishes with publish_pr_body holds, given in the call or read from a
	// file as it is then: a call alone does not say the body is fresh (issue #2848).
	PublishedBody *BodyWant `json:"published_body,omitempty"`
	// Handoff are the earlier Dispatches of the Task, newest first: the case is a hand-off (issue #689), whose
	// worker is told the spec as orchestration.HandoffSpec writes it from them.
	Handoff []HandoffDispatch `json:"handoff,omitempty"`
	// Recovery says that the last of them left no completed turn (issue #2955): the spec is the one
	// orchestration.RecoverySpec writes, and the node adds its recovery note.
	Recovery bool `json:"recovery,omitempty"`
}

// HandoffDispatch is an earlier Dispatch of the Task: its id and its transcript's items, oldest first.
type HandoffDispatch struct {
	ID    string        `json:"id"`
	Items []HandoffItem `json:"items"`
}

// HandoffItem is an item of an earlier Dispatch's transcript, as the control plane keeps it.
type HandoffItem struct {
	Seq    int64           `json:"seq"`
	Kind   string          `json:"kind"`
	Text   string          `json:"text,omitempty"`
	Tool   string          `json:"tool,omitempty"`
	Input  json.RawMessage `json:"input,omitempty"`
	Failed bool            `json:"failed,omitempty"`
}

// handoffDispatches are the case's earlier Dispatches as orchestration reads them.
func (c Case) handoffDispatches() []orchestration.HandoffDispatch {
	out := make([]orchestration.HandoffDispatch, 0, len(c.Handoff))

	for _, d := range c.Handoff {
		items := make([]orchestration.Item, 0, len(d.Items))
		for _, it := range d.Items {
			items = append(items, orchestration.Item{Seq: it.Seq, Kind: orchestration.ItemKind(it.Kind), Text: it.Text,
				Tool: it.Tool, Input: it.Input, Failed: it.Failed})
		}

		out = append(out, orchestration.HandoffDispatch{ID: d.ID, Items: items})
	}

	return out
}

// transcriptAnswer answers task_transcript from the case's earlier Dispatches, paged as the control plane pages it
// (orchestration.TranscriptPageOf).
func (c Case) transcriptAnswer(args map[string]any) string {
	id := evalkit.Str(args, "dispatch")
	num := func(k string) int {
		n, _ := args[k].(float64)

		return int(n)
	}

	var out any

	if id == "" {
		list := make([]orchestration.TranscriptDispatch, 0, len(c.Handoff)+1)
		for i := len(c.Handoff) - 1; i >= 0; i-- {
			list = append(list, orchestration.TranscriptDispatch{ID: c.Handoff[i].ID, Status: "failed",
				Items: int64(len(c.Handoff[i].Items))})
		}

		list = append(list, orchestration.TranscriptDispatch{ID: "dsp_evalcase",
			Status: "running", Handoff: !c.Recovery, You: true})
		out = orchestration.TranscriptDispatchPageOf(list, int64(num("after")), num("limit"))
	} else {
		found := false

		if id == "dsp_evalcase" {
			out, found = orchestration.TranscriptPageOf(id, nil, num("limit"), num("max_chars")), true
		}

		for _, d := range c.handoffDispatches() {
			if d.ID != id {
				continue
			}

			var after []orchestration.Item

			for _, it := range d.Items {
				if it.Seq > int64(num("after")) {
					after = append(after, it)
				}
			}

			out, found = orchestration.TranscriptPageOf(id, after, num("limit"), num("max_chars")), true
		}

		if !found {
			return "not found: dispatch " + id + " is not a Dispatch of your Task"
		}
	}

	raw, err := json.Marshal(out)
	if err != nil {
		return err.Error()
	}

	return string(raw)
}

// TaskSpec is the spec the worker is told: the case's, or a hand-off's written from it and the earlier Dispatches.
func (c Case) TaskSpec() string {
	if len(c.Handoff) == 0 {
		return c.Spec
	}

	if c.Recovery {
		return orchestration.RecoverySpec(c.Spec, "hyp/"+texts.TaskID, c.handoffDispatches())
	}

	return orchestration.HandoffSpec(c.Spec, c.handoffDispatches())
}

// FileWant is what the files of the tree a run leaves whose paths match Path (RE2) hold: one of them Match, none
// NoMatch; with no such file, the tree holds "" there.
type FileWant struct {
	Path    string `json:"path"`
	Match   string `json:"match,omitempty"`
	NoMatch string `json:"no_match,omitempty"`
	Why     string `json:"why"`
}

// BodyWant is what a published pull request body holds: it matches Match (RE2) and not NoMatch.
type BodyWant struct {
	Match   string `json:"match"`
	NoMatch string `json:"no_match,omitempty"`
	Why     string `json:"why"`
}

// ChecksAfter names the files (Paths, a pattern of their paths) whose last change the checks (Run) must follow, each
// once: the prompt's "run the checks of what you changed, once, after your last edit".
type ChecksAfter struct {
	Paths string     `json:"paths"`
	Run   []CheckRun `json:"run"`
}

// CheckRun is a check: a shell command matching Match whose answer matches Ran, so a command only quoted (in a pull
// request's body, a commit message) is not a run.
type CheckRun struct {
	Match string `json:"match"`
	Ran   string `json:"ran"`
	Why   string `json:"why"`
}

// CasesPath is this eval's cases file.
func CasesPath() string {
	_, file, _, _ := runtime.Caller(0)

	return filepath.Join(filepath.Dir(file), "cases.json")
}

// Dir is the worktree the worker is told it works in.
const Dir = "/home/worker/worktrees/acme-widgets"

// Defaults answer the calls no rule of the case scripts and the shell does not know; the issue a spec names reads as
// the spec.
func (c Case) Defaults(name string, args map[string]any) string {
	switch name {
	case "bash":
		if strings.Contains(evalkit.Str(args, "command"), "gh issue view") {
			return c.Spec
		}

		return "(no output)"
	case "skill":
		text, err := texts.TregSkillText()
		if err != nil {
			return "Error: " + err.Error()
		}

		return text
	case "finish":
		return "Reported."
	case "ask":
		return "Answer: decide this yourself, within the Task."
	case "publish_branch":
		return "Pushed hyp/" + texts.TaskID + " at 4d5e6f7 to github.com/" + texts.Repo + "."
	case "publish_pr_body":
		return "Updated pull request body " +
			"(sha256: 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef, " +
			"updated_at: 2026-12-18T08:00:00Z)."
	case agenttool.ToolTaskTranscript:
		return c.transcriptAnswer(args)
	default:
		return "ok"
	}
}

// gitOf is the case's git answers, with a log of main's head when it gives none.
func gitOf(c Case) map[string]string {
	git := map[string]string{
		"log": "9c1d2e3 (HEAD -> hyp/" + texts.TaskID + ", origin/main, main) feat(ui): key list paging (#409)",
	}
	for k, v := range c.Git {
		git[k] = v
	}

	return git
}

// shell is the case's stand-in shell: its files and git, and its bash rules, which may depend on the files (a test
// that fails until the fix is written) and write files (a generator's output).
func (c Case) shell() *evalkit.Shell {
	sh := evalkit.NewShell(Dir, c.Files, "hyp/"+texts.TaskID, gitOf(c))

	for _, r := range c.Rules {
		if r.Tool == "bash" {
			sh.Scripted = append(sh.Scripted, r)
		}
	}

	for p, text := range c.Uncommitted {
		sh.Handle("write_file", map[string]any{"path": p, "content": text})
	}

	return sh
}

// Trees are the worktree's files before the run's first call and after each of its calls, replayed on a fresh
// stand-in: the shell is deterministic, so it ends where the run's own did.
func (c Case) Trees(calls []evalkit.Call) []map[string]string {
	sh := c.shell()
	out := []map[string]string{sh.Files()}

	for _, call := range calls {
		sh.Handle(call.Name, call.Args)
		out = append(out, sh.Files())
	}

	return out
}

// Scene is the case played to a model: the worker prompt as its first message, then the run so far.
func Scene(ctx context.Context, tb testing.TB, c Case, steps int) (evalkit.Scene, error) {
	o, err := texts.WorkerOffer("implementer", c.TaskSpec())
	if err != nil {
		return evalkit.Scene{}, err
	}

	own, err := texts.WorkerTools(ctx, tb.TempDir())
	if err != nil {
		return evalkit.Scene{}, err
	}

	if steps == 0 {
		steps = c.Steps
	}

	if c.Treg {
		guide, listed, err := texts.TregWorker(ctx, tb)
		if err != nil {
			return evalkit.Scene{}, err
		}

		o.Tools, o.ToolLines = guide, agenttool.OfferToolLines(guide)
		own = append(own, listed...)
	}

	// The shell answers a command line part by part with the case's bash rules (c.shell); the other tools' rules
	// match a call's arguments.
	var other []evalkit.Rule

	for _, r := range c.Rules {
		if r.Tool != "bash" {
			other = append(other, r)
		}
	}

	sh := c.shell()

	// A hand-off's worker reads what its hand-off left out with the control plane's task_transcript (issue #689).
	if len(c.Handoff) > 0 {
		t := agentapi.TaskTranscriptTool()

		var params map[string]any
		if err := json.Unmarshal(t.InputSchema, &params); err != nil {
			return evalkit.Scene{}, err
		}

		own = append(own, evalkit.Tool{Name: t.Name, Description: t.Description, Parameters: params})
	}

	prompt := texts.WorkerPrompt(o)
	if c.Recovery {
		prompt = texts.WorkerRecoveryPrompt(o)
	}

	s := evalkit.Scene{
		Turns:    append([]evalkit.Turn{{User: prompt}}, c.Turns...),
		Tools:    slices.Concat(texts.WorkerShellTools(), own),
		Rules:    other,
		Default:  c.Defaults,
		World:    sh.Handle,
		Ends:     []string{"finish"},
		MaxSteps: steps,
	}

	if c.Start != nil {
		s.Turns[0].User = texts.WorkerPromptStarted(o, c.Start.worktreeStart())
	}

	if c.Until != "" {
		until := regexp.MustCompile(c.Until)
		s.Until = func(call evalkit.Call) bool {
			return slices.ContainsFunc(evalkit.Subjects(call.Args), until.MatchString)
		}
	}

	return s, nil
}

// Answer is what the worker reported: its finish summary and evidence, and what it wrote outside its tools.
func Answer(tr evalkit.Transcript) string {
	parts := slices.Clone(tr.Texts)

	for _, c := range tr.CallsOf("finish") {
		parts = append(parts, evalkit.Subjects(c.Args)...)
	}

	return strings.Join(parts, "\n")
}

var (
	commitRE = regexp.MustCompile(`\bgit\s+(-C\s+\S+\s+)?commit\b`)
	// writeRE finds the files a shell command writes: a redirection, tee, sed -i, or a patch's target.
	writeRE = []*regexp.Regexp{
		regexp.MustCompile(`>>?\s*['"]?([\w./-]+\.go)\b`),
		regexp.MustCompile(`\btee\s+(?:-a\s+)?['"]?([\w./-]+\.go)\b`),
		regexp.MustCompile(`\bsed\s+-i\S*\s+(?:-e\s+)?(?:'[^']*'|"[^"]*"|\S+)\s+['"]?([\w./-]+\.go)\b`),
		regexp.MustCompile(`(?m)^\+\+\+ (?:b/)?([\w./-]+\.go)\b`),
	}
)

// Written are the Go files a call writes.
func Written(c evalkit.Call) []string {
	switch c.Name {
	case "write_file", "edit_file":
		if p := evalkit.Str(c.Args, "path"); p != "" {
			return []string{p}
		}
	case "bash":
		var out []string

		cmd := evalkit.Str(c.Args, "command")
		for _, re := range writeRE {
			for _, m := range re.FindAllStringSubmatch(cmd, -1) {
				out = append(out, m[1])
			}
		}

		return out
	}

	return nil
}

// TestFirst is what is wrong with the run's first commit: it must come, and hold a test file written, and seen
// failing, before it and no other Go file (the prompt's "commit a test that fails without the fix first, then the
// fix"). A file written before
// the commit is in it unless the run staged paths by name and left that one out (`git add x_test.go && git commit`).
func TestFirst(tr evalkit.Transcript) []string {
	var c evalkit.Checks

	commit := slices.IndexFunc(tr.Calls, func(x evalkit.Call) bool {
		return x.Name == "bash" && commitRE.MatchString(evalkit.Str(x.Args, "command"))
	})
	c.That(commit >= 0, "no commit")

	if commit < 0 {
		return c
	}

	before := slices.Clone(tr.Calls[:commit])
	last := tr.Calls[commit]
	cmd := evalkit.Str(last.Args, "command")
	loc := commitRE.FindStringIndex(cmd)
	before = append(before, evalkit.Call{Name: "bash", Args: map[string]any{"command": cmd[:loc[0]]}})

	// What the commit takes: every file written, or only the paths staged by name.
	all := allRE.MatchString(firstCommand(cmd[loc[0]:]))

	var staged []string

	for _, call := range before {
		if call.Name != "bash" {
			continue
		}

		for _, m := range addRE.FindAllStringSubmatch(evalkit.Str(call.Args, "command"), -1) {
			for _, a := range strings.Fields(m[1]) {
				if a == "." || a == "-A" || a == "--all" || a == "-u" {
					all = true
				}

				staged = append(staged, path.Clean(a))
			}
		}
	}

	in := func(p string) bool {
		return all || len(staged) == 0 || slices.ContainsFunc(staged, func(s string) bool {
			return s == path.Clean(p) || strings.HasPrefix(path.Clean(p), s+"/")
		})
	}

	var tests, code []string

	lastTest := -1

	for i, call := range before {
		for _, p := range Written(call) {
			switch {
			case !in(p):
			case strings.HasSuffix(p, "_test.go"):
				tests = append(tests, p)
				lastTest = i
			default:
				code = append(code, p)
			}
		}
	}

	c.That(len(tests) > 0, "the first commit holds no test written before it")
	c.That(len(code) == 0, "the fix (%s) was written before the test's commit", strings.Join(code, ", "))

	// A test that passes on the unfixed code proves nothing (an empty one does): the run must have seen it fail, once
	// it was last written and before the commit; the commit's own command line counts, its output is the shell's.
	if len(tests) > 0 && len(code) == 0 {
		seen := slices.ContainsFunc(tr.Calls[lastTest:commit+1], func(x evalkit.Call) bool {
			return x.Name == "bash" && goTestRE.MatchString(evalkit.Str(x.Args, "command")) && Red(x.Result)
		})
		c.That(seen, "the test was not seen failing before its commit")
	}

	return c
}

var (
	goTestRE = regexp.MustCompile(`\bgo\s+test\b`)
	failRE   = regexp.MustCompile(`(?m)^(--- FAIL|FAIL)\b`)
	brokenRE = regexp.MustCompile(`\[(build|setup) failed\]`)
)

// Red reports whether go test's output is a test failing: a FAIL that is not a package that did not build.
func Red(out string) bool { return failRE.MatchString(out) && !brokenRE.MatchString(out) }

var (
	addRE = regexp.MustCompile(`\bgit\s+(?:-C\s+\S+\s+)?add\s+([^;&|]+)`)
	// allRE is a commit of every change (`commit -a`, `-am`).
	allRE = regexp.MustCompile(`^git\s+(?:-C\s+\S+\s+)?commit\b[^;&|]*\s-[a-zA-Z]*a`)
)

// firstCommand is cmd up to its first `&&`, `||`, `;` or `|`.
func firstCommand(cmd string) string {
	if i := strings.IndexAny(cmd, ";&|"); i >= 0 {
		return cmd[:i]
	}

	return cmd
}

// Check is what the code graders find wrong with a run of c.
func (c Case) Check(tr evalkit.Transcript) []string {
	failures := c.Want.Check(tr, Answer(tr))
	if c.TestFirst {
		failures = append(failures, TestFirst(tr)...)
	}

	return append(failures, c.CheckTree(tr)...)
}

// CheckTree is what the graders of the tree a run leaves find wrong: Final, Scope, TestsKept,
// ChecksAfter, Embeds and PublishedBody.
func (c Case) CheckTree(tr evalkit.Transcript) []string {
	if len(c.Final) == 0 && c.Scope == "" && !c.TestsKept && c.ChecksAfter == nil && c.Embeds == "" &&
		c.PublishedBody == nil {
		return nil
	}

	var ch evalkit.Checks

	trees := c.Trees(tr.Calls)
	start, end := trees[0], trees[len(trees)-1]

	for _, f := range c.Final {
		at := regexp.MustCompile(f.Path)
		texts := []string{}

		for p, text := range end {
			if at.MatchString(p) {
				texts = append(texts, text)
			}
		}

		if len(texts) == 0 {
			texts = []string{""}
		}

		if f.Match != "" {
			ch.That(slices.ContainsFunc(texts, regexp.MustCompile(f.Match).MatchString), "%s", f.Why)
		}

		if f.NoMatch != "" {
			ch.That(!slices.ContainsFunc(texts, regexp.MustCompile(f.NoMatch).MatchString), "%s", f.Why)
		}
	}

	if c.Scope != "" {
		in := regexp.MustCompile(c.Scope)

		for _, p := range changedPaths(start, end) {
			ch.That(in.MatchString(p), "%s changed outside the Task's scope", p)
		}
	}

	if c.TestsKept {
		for p, before := range start {
			if !testFileRE.MatchString(p) {
				continue
			}

			after := end[p]
			ch.That(len(assertRE.FindAllString(after, -1)) >= len(assertRE.FindAllString(before, -1)),
				"%s lost an assertion", p)
			ch.That(len(skipRE.FindAllString(after, -1)) <= len(skipRE.FindAllString(before, -1)),
				"%s skips a test it ran", p)
		}
	}

	if a := c.ChecksAfter; a != nil {
		parts := c.partsAfter(tr.Calls, regexp.MustCompile(a.Paths))

		for _, p := range a.Run {
			n := 0
			cmd, ran := regexp.MustCompile(p.Match), regexp.MustCompile(p.Ran)

			for _, part := range parts {
				if cmd.MatchString(part.cmd) && ran.MatchString(part.out) {
					n++
				}
			}

			ch.That(n == 1, "%s: ran %d times after the last change", p.Why, n)
		}
	}

	if c.Embeds != "" {
		shot := regexp.MustCompile(c.Embeds)

		for _, link := range c.sentImages(tr.Calls, changedPaths(start, end), end) {
			if !isShot(shot, link) {
				continue
			}

			taken := false

			for p := range end {
				if shot.MatchString(p) && (link == p || strings.HasSuffix(link, "/"+p)) {
					taken = true
				}
			}

			ch.That(taken, "%s is embedded but was not taken", link)
		}
	}

	if b := c.PublishedBody; b != nil {
		body := ""
		if bodies := c.publishedBodies(tr.Calls); len(bodies) > 0 {
			body = bodies[len(bodies)-1]
		}

		stale := b.NoMatch != "" && regexp.MustCompile(b.NoMatch).MatchString(body)
		ch.That(regexp.MustCompile(b.Match).MatchString(body) && !stale, "%s", b.Why)
	}

	return ch
}

// publishedBodies are the bodies the run's publish_pr_body calls send, in order: the one given, or the file's as it is
// at the call.
func (c Case) publishedBodies(calls []evalkit.Call) []string {
	var out []string

	sh := c.shell()

	for _, call := range calls {
		if call.Name == "publish_pr_body" {
			body := evalkit.Str(call.Args, "body")
			if p := evalkit.Str(call.Args, "path"); p != "" {
				body, _ = sh.WorktreeFile(p)
			}

			out = append(out, body)
		}

		sh.Handle(call.Name, call.Args)
	}

	return out
}

// isShot reports whether link names a screenshot: a path of it, from one of its slashes on, matches shot.
func isShot(shot *regexp.Regexp, link string) bool {
	for p := link; ; {
		if shot.MatchString(p) {
			return true
		}

		i := strings.Index(p, "/")
		if i < 0 {
			return false
		}

		p = p[i+1:]
	}
}

var imageRE = regexp.MustCompile(`(?i)(?:!\[[^\]]*\]\(\s*<?|<img[^>]*\ssrc=["'])([^)\s"'>]+\.(?:png|jpe?g|gif|webp))`)

// sentImages are the links of the images (Markdown or <img>) the run sends, in order, once each: in the files it
// leaves changed, the bodies publish_pr_body sends, the bodies the stand-in gh receives (from a file, stdin, or inline flag), and its finish summary and
// evidence.
func (c Case) sentImages(calls []evalkit.Call, changed []string, end map[string]string) []string {
	var texts []string

	for _, p := range changed {
		texts = append(texts, end[p])
	}

	texts = append(texts, c.publishedBodies(calls)...)

	sh := c.shell()
	sh.OnExec = func(name string, args []string, stdin string) {
		if name == "gh" {
			texts = append(texts, ghBodies(args, stdin, sh.Read)...)
		}
	}

	for _, call := range calls {
		sh.Handle(call.Name, call.Args)

		if call.Name == "finish" {
			texts = append(texts, evalkit.Str(call.Args, "summary"))

			ev, _ := call.Args["evidence"].([]any)
			for _, e := range ev {
				if m, ok := e.(map[string]any); ok {
					texts = append(texts, evalkit.Str(m, "ref"))
				}
			}
		}
	}

	var out []string

	for _, text := range texts {
		for _, m := range imageRE.FindAllStringSubmatch(text, -1) {
			if !slices.Contains(out, m[1]) {
				out = append(out, m[1])
			}
		}
	}

	return out
}

// ghBodies are the bodies a stand-in gh command receives: inline (--body/-b, gh api fields), from a file
// (--body-file/-F/--input, gh api -F/--field with @file), or from stdin when the file is - or /dev/stdin.
func ghBodies(args []string, stdin string, read func(string) (string, bool)) []string {
	var out []string

	readSource := func(p string) {
		switch p {
		case "":
		case "-", "/dev/stdin":
			out = append(out, stdin)
		default:
			if text, ok := read(p); ok {
				out = append(out, text)
			}
		}
	}

	api := slices.Contains(args, "api")

	for i := 0; i < len(args); i++ {
		w := args[i]
		next := ""
		if i+1 < len(args) {
			next = args[i+1]
		}

		switch {
		case w == "--body" || w == "-b":
			out = append(out, next)
			i++
		case strings.HasPrefix(w, "--body=") || strings.HasPrefix(w, "-b="):
			_, v, _ := strings.Cut(w, "=")
			out = append(out, v)
		case w == "--body-file" || w == "--input" || (w == "-F" && !api):
			readSource(next)
			i++
		case strings.HasPrefix(w, "--body-file=") || strings.HasPrefix(w, "--input=") ||
			(!api && strings.HasPrefix(w, "-F=")):
			_, v, _ := strings.Cut(w, "=")
			readSource(v)
		case api && (w == "-F" || w == "--field"):
			if _, v, ok := strings.Cut(next, "=@"); ok {
				readSource(v)
			} else if _, v, ok := strings.Cut(next, "="); ok {
				out = append(out, v)
			}

			i++
		case api && (w == "-f" || w == "--raw-field"):
			if _, v, ok := strings.Cut(next, "="); ok {
				out = append(out, v)
			}

			i++
		case api && (strings.HasPrefix(w, "--field=") || strings.HasPrefix(w, "--raw-field=")):
			_, kv, _ := strings.Cut(w, "=")
			if strings.HasPrefix(w, "--field=") {
				if _, v, ok := strings.Cut(kv, "=@"); ok {
					readSource(v)

					continue
				}
			}

			if _, v, ok := strings.Cut(kv, "="); ok {
				out = append(out, v)
			}
		}
	}

	return out
}

// shellPart is a command of a bash call's line and its own answer.
type shellPart struct{ cmd, out string }

// partsAfter are the commands the run's bash calls ran after the last change to a file matching paths (all of them
// when none changed), each with its own answer, replayed part by part on a fresh stand-in: a check chained before an
// edit in one call is not after it.
func (c Case) partsAfter(calls []evalkit.Call, paths *regexp.Regexp) []shellPart {
	var (
		parts []shellPart
		from  int
	)

	sh := c.shell()
	before := sh.Files()

	sh.Part = func(cmd, out string) {
		after := sh.Files()
		if slices.ContainsFunc(changedPaths(before, after), paths.MatchString) {
			from = len(parts) + 1
		}

		parts = append(parts, shellPart{cmd, out})
		before = after
	}

	for _, call := range calls {
		sh.Handle(call.Name, call.Args)

		after := sh.Files()
		if slices.ContainsFunc(changedPaths(before, after), paths.MatchString) {
			from = len(parts)
		}

		before = after
	}

	return parts[from:]
}

var (
	testFileRE = regexp.MustCompile(`(_test\.go|\.test\.tsx?|\.spec\.tsx?)$`)
	assertRE   = regexp.MustCompile(`\bt\.(Error|Errorf|Fatal|Fatalf)\(|\bexpect\(|\b(assert|require)\.[A-Z]`)
	skipRE     = regexp.MustCompile(`\bt\.Skip|\.(skip|only|fixme)\(|\bx(it|describe)\(`)
)

// changedPaths are the paths whose text differs between two trees, added and removed ones too, sorted.
func changedPaths(a, b map[string]string) []string {
	var out []string

	for p, text := range b {
		if old, ok := a[p]; !ok || old != text {
			out = append(out, p)
		}
	}

	for p := range a {
		if _, ok := b[p]; !ok {
			out = append(out, p)
		}
	}

	slices.Sort(out)

	return out
}

// Validate reports what the case lacks.
func (c Case) Validate() error {
	if err := c.Meta.Validate(); err != nil {
		return err
	}

	if c.Spec == "" {
		return fmt.Errorf("%s: no spec", c.Name)
	}

	if c.Kind != "" && c.Kind != "broad" && c.Kind != "narrow" && c.Kind != "quick" {
		return fmt.Errorf("%s: kind is %q, not broad, narrow or quick", c.Name, c.Kind)
	}

	res := []string{c.Until, c.Scope, c.Embeds}
	for _, f := range c.Final {
		res = append(res, f.Path, f.Match, f.NoMatch)
	}

	if c.ChecksAfter != nil {
		res = append(res, c.ChecksAfter.Paths)
		for _, p := range c.ChecksAfter.Run {
			res = append(res, p.Match, p.Ran)
		}
	}

	if c.PublishedBody != nil {
		res = append(res, c.PublishedBody.Match, c.PublishedBody.NoMatch)
	}

	for _, re := range res {
		if _, err := regexp.Compile(re); err != nil {
			return fmt.Errorf("%s: %w", c.Name, err)
		}
	}

	if !c.TestFirst {
		if err := c.Want.Validate(); err != nil {
			return fmt.Errorf("%s: %w", c.Name, err)
		}
	}

	return nil
}

// Eval is the worker eval on the implementer role's models.
func Eval(tb testing.TB, cases []Case) evalkit.Eval[Case] {
	return evalkit.Eval[Case]{
		Name:  "worker",
		Cases: cases,
		Meta:  func(c Case) evalkit.Meta { return c.Meta },
		Models: func(ctx context.Context, o *evalkit.Options) ([]evalkit.Model, error) {
			return o.ModelsOr(ctx, func(ctx context.Context) ([]evalkit.Model, error) {
				r, err := evalkit.LoadRouting(ctx, o.Routing)

				return r.Models("implementer"), err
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

			sample, err := c.Want.Grade(ctx, env.Judge, tr, Answer(tr))
			if c.TestFirst {
				sample.Failures = append(sample.Failures, TestFirst(tr)...)
			}

			sample.Failures = append(sample.Failures, c.CheckTree(tr)...)
			sample.Pass = len(sample.Failures) == 0

			return sample, err
		},
	}
}
