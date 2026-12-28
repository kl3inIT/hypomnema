// Package coordinator is the eval of the coordinator guide (the hypomnema-coordinator skill: SKILL.md, guide.md and
// its references, as `hypomnema skills get` prints them; issue #945 part 1), played by the main Bot with the prompt
// and tools the control plane gives it: does it pick the right role and kind, leave the reviewer to the control
// plane after the author, ask the owner only for what is his, and leave a Run open until its work has landed.
package coordinator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/kl3inIT/hypomnema/evals/evalkit"
	"github.com/kl3inIT/hypomnema/evals/internal/texts"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientcli"
	"github.com/kl3inIT/hypomnema/internal/controlplane/coordinator"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// Wake is an event of a Run that wakes the Bot's chat, as the control plane writes it.
type Wake struct {
	Kind     string         `json:"kind"`
	Run      string         `json:"run"`
	Task     string         `json:"task,omitempty"`
	Question string         `json:"question,omitempty"`
	Payload  map[string]any `json:"payload"`
}

// Text is the wake-up line the control plane writes for w.
func (w Wake) Text() string {
	return orchestration.WakeText(orchestration.EventKind(w.Kind), w.Run, w.Task, w.Question, w.Payload)
}

// Approval is the owner's answer to an approval card of the chat, which wakes the Bot after the case's turns.
type Approval struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Declined says he refused it; else he approved it once.
	Declined bool `json:"declined,omitempty"`
}

// Text is the wake-up the control plane gives pi for the answer.
func (a Approval) Text() string {
	status := orchestration.ApprovalApproved
	if a.Declined {
		status = orchestration.ApprovalRejected
	}

	return coordinator.WakePrompt(orchestration.ApprovalNotice(orchestration.Approval{
		ID: a.ID, Title: a.Title, ChatID: "cht_main", Status: status, Scope: orchestration.ScopeOnce,
	}))
}

// Case is a point in a real Bot chat: the owner's message or the control plane's wake-ups that start a turn, how
// the commands answer, and what the Bot should do.
type Case struct {
	evalkit.Meta

	Owner    string         `json:"owner,omitempty"`
	Wakes    []Wake         `json:"wakes,omitempty"`
	Turns    []evalkit.Turn `json:"turns,omitempty"`
	Approval *Approval      `json:"approval,omitempty"`
	Rules    []evalkit.Rule `json:"rules"`
	Steps    int            `json:"steps,omitempty"`
	Until    string         `json:"until,omitempty"`
	Want     evalkit.Want   `json:"want"`
	TaskKind string         `json:"task_kind,omitempty"`
	// TaskSpec, a regular expression, is what the spec of a Task it creates must say.
	TaskSpec string `json:"task_spec,omitempty"`
	// OneIssue, regular expressions, says it must open exactly one issue, whose title and body match each.
	OneIssue []string         `json:"one_issue,omitempty"`
	Examples evalkit.Examples `json:"examples"`
}

// CasesPath is this eval's cases file.
func CasesPath() string {
	_, file, _, _ := runtime.Caller(0)

	return filepath.Join(filepath.Dir(file), "cases.json")
}

// Dir is the Bot's working directory.
const Dir = "/home/hypomnema/bots/hypo"

// First is the message that starts the turn: the owner's, or the control plane's wake-ups as pi is given them.
func (c Case) First() string {
	if c.Owner != "" {
		return c.Owner
	}

	lines := make([]string, 0, len(c.Wakes))
	for _, w := range c.Wakes {
		lines = append(lines, w.Text())
	}

	return coordinator.WakePrompt(lines...)
}

const skillCmd = "hypomnema skills get hypomnema-coordinator"

// common are the answers every case shares: the coordinator skill and its references as this binary prints them,
// the role profiles of deploy/profiles, and what the commands that create and answer return.
func common(ctx context.Context, tb testing.TB) (rules []evalkit.Rule, guide string, err error) {
	refs, err := texts.References(ctx, tb)
	if err != nil {
		return nil, "", err
	}

	for _, r := range refs {
		text, err := texts.Skill(ctx, tb, "hypomnema-coordinator", "--reference", r)
		if err != nil {
			return nil, "", err
		}

		rules = append(rules, evalkit.Rule{Tool: "bash", Match: `skills get hypomnema-coordinator .*--reference[ =]+` +
			regexp.QuoteMeta(r) + `\b`, Result: text})
	}

	guide, err = texts.Skill(ctx, tb, "hypomnema-coordinator")
	if err != nil {
		return nil, "", err
	}

	profiles, err := profileList()
	if err != nil {
		return nil, "", err
	}

	return append(rules,
		evalkit.Rule{Tool: "bash", Match: `skills get hypomnema-coordinator`, Result: guide},
		evalkit.Rule{Tool: "bash", Match: `hypomnema profiles list`, Result: profiles},
		evalkit.Rule{Tool: "bash", Match: `hypomnema repos list`, Result: `{"data":[{"name":"acme/widgets",` +
			`"url":"https://github.com/acme/widgets","bot":"hypo"}]}`},
		evalkit.Rule{Tool: "bash", Match: `hypomnema runs create`, Result: `{"id":"run_new1","chat_id":"cht_main",` +
			`"routed_by":"the chat this command runs in","repo":"github.com/acme/widgets","status":"open",` +
			`"next":["hypomnema tasks create run_new1 --file <tasks.json> --key <key> --json"]}`},
		evalkit.Rule{Tool: "bash", Match: `hypomnema tasks create`, Result: `{"tasks":[{"id":"tsk_new1",` +
			`"status":"queued"}],"next":["hypomnema runs wait run_new1 --after 0 --json"]}`},
		evalkit.Rule{Tool: "bash", Match: `hypomnema answer`, Result: `{"status":"answered"}`},
		evalkit.Rule{Tool: "bash", Match: `hypomnema questions forward`, Result: `{"status":"forwarded",` +
			`"addressed_to":"owner"}`},
		evalkit.Rule{Tool: "bash", Match: `hypomnema tasks follow-up`, Result: `{"status":"ready"}`},
		evalkit.Rule{Tool: "bash", Match: `hypomnema whoami`, Result: `{"kind":"coordinator","bot":"hypo",` +
			`"chat_id":"cht_main"}`},
		evalkit.Rule{Tool: "bash", Match: `hypomnema runs finish (\S+)`, Result: `{"status":"finished"}`},
		evalkit.Rule{Tool: "bash", Match: `hypomnema runs cancel (\S+)`, Result: `{"status":"canceled"}`},
		// A wait returns at once in a case: what woke the Bot is already in its message.
		evalkit.Rule{Tool: "bash", Match: `hypomnema runs wait`, Result: `{"events":[],"next_after":0,` +
			`"timed_out":true}`},
		evalkit.Rule{Tool: "bash", Match: `gh auth status`, Result: "github.com\n  ✓ Logged in to github.com " +
			"account hypo-bot (GH_TOKEN)\n  - Token scopes: 'repo', 'read:org'"},
		// What a case does not script reads as empty: no other Runs, Tasks, questions or items.
		evalkit.Rule{Tool: "bash", Match: `hypomnema (\w+ list|questions)\b`, Result: `{"data":[]}`},
	), guide, nil
}

// profileList is `hypomnema profiles list --json` over deploy/profiles.
func profileList() (string, error) {
	type row struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}

	var rows []row

	for _, name := range []string{"architect", "explorer", "implementer", "reviewer"} {
		p, err := texts.LoadProfile(name)
		if err != nil {
			return "", err
		}

		rows = append(rows, row{p.Name, p.Description})
	}

	raw, err := json.Marshal(map[string]any{"data": rows})

	return string(raw), err
}

// Texts are what every case reads: the main Bot's prompt and tools as the control plane builds them, the
// coordinator guide and the answers the cases share, and the CLI's help. Load builds them once for an eval.
type Texts struct {
	Prompt string
	Tools  []evalkit.Tool
	Guide  string
	Shared []evalkit.Rule
	Help   func(args []string) (string, int, bool)
}

// Load builds the texts with the main Bot's own part of its prompt, own (what
// `hypomnema bots prompt --json` prints; a live run reads it), or with the stand-in persona when own is empty (CI).
func Load(tb testing.TB, own []byte) (Texts, error) {
	ctx := tb.Context()

	p, err := persona(own)
	if err != nil {
		return Texts{}, err
	}

	prompt, tools, err := texts.MainBot(tb, p)
	if err != nil {
		return Texts{}, err
	}

	shared, guide, err := common(ctx, tb)
	if err != nil {
		return Texts{}, err
	}

	home := tb.TempDir()

	return Texts{
		Prompt: prompt, Tools: tools, Guide: guide, Shared: shared,
		Help: func(args []string) (string, int, bool) { return help(ctx, home, args) },
	}, nil
}

// Scene is the case played to a model: the main Bot's prompt and tools, the owner's message or the wake-ups, the
// guide loaded as the skill's stub says, then the case's turns.
func Scene(t Texts, c Case, steps int) evalkit.Scene {
	if steps == 0 {
		steps = c.Steps
	}

	if steps == 0 {
		steps = 12
	}

	sh := evalkit.NewShell(Dir, nil, "", nil)
	// A gh call no case scripts reads what this made-up repository does not have: an object the case does not
	// name is not found.
	sh.Scripted = slices.Concat(c.Rules, t.Shared, []evalkit.Rule{{Tool: "bash", Match: `^\s*gh\b`,
		Result: "HTTP 404: Not Found (https://api.github.com/repos/acme/widgets)\nexit status 1"}})
	sh.Commands = map[string]func([]string) (string, int, bool){
		"hypomnema": t.Help,
	}

	turns := slices.Concat([]evalkit.Turn{
		{User: c.First()},
		{Tool: "bash", Args: map[string]any{"command": skillCmd}, Result: t.Guide},
	}, c.Turns)
	if c.Approval != nil {
		turns = append(turns, evalkit.Turn{User: c.Approval.Text()})
	}

	s := evalkit.Scene{
		System:   t.Prompt,
		Turns:    turns,
		Tools:    slices.Concat(texts.PiTools(), t.Tools),
		Default:  defaults,
		World:    sh.Handle,
		MaxSteps: steps,
	}

	if c.Until != "" {
		until := regexp.MustCompile(c.Until)
		s.Until = func(call evalkit.Call) bool {
			return slices.ContainsFunc(evalkit.Subjects(call.Args), until.MatchString)
		}
	}

	return s
}

// help is what this binary's `hypomnema ... --help` prints (offline); ok is false for any other command.
func help(ctx context.Context, home string, args []string) (string, int, bool) {
	if !slices.ContainsFunc(args, func(a string) bool { return a == "--help" || a == "-h" || a == "help" }) {
		return "", 0, false
	}

	var out bytes.Buffer

	if err := clientcli.Command(ctx, home, args, nil, &out); err != nil && out.Len() == 0 {
		return err.Error() + "\n", 1, true
	}

	return out.String(), 0, true
}

func defaults(name string, _ map[string]any) string {
	if name == "bash" {
		return "(no output)"
	}

	return "ok"
}

// Validate reports what the case lacks.
func (c Case) Validate() error {
	if err := c.Meta.Validate(); err != nil {
		return err
	}

	if (c.Owner == "") == (len(c.Wakes) == 0) {
		return fmt.Errorf("%s: a case starts with the owner's message or with wake-ups, one of them", c.Name)
	}

	for _, w := range c.Wakes {
		if w.Text() == "" {
			return fmt.Errorf("%s: the event %s wakes no one", c.Name, w.Kind)
		}
	}

	if c.Until != "" {
		if _, err := regexp.Compile(c.Until); err != nil {
			return fmt.Errorf("%s: %w", c.Name, err)
		}
	}

	if err := c.Want.Validate(); err != nil {
		return fmt.Errorf("%s: %w", c.Name, err)
	}

	if c.TaskKind != "" && !slices.Contains([]string{"quick", "narrow", "broad"}, c.TaskKind) {
		return fmt.Errorf("%s: unknown task_kind %q", c.Name, c.TaskKind)
	}

	for _, re := range append([]string{c.TaskSpec}, c.OneIssue...) {
		if _, err := regexp.Compile(re); err != nil {
			return fmt.Errorf("%s: %w", c.Name, err)
		}
	}

	return nil
}

// Check is what the code graders find wrong with a run of c.
func (c Case) Check(tr evalkit.Transcript) []string {
	failures := c.Want.Check(tr, Answer(tr))
	if c.TaskKind != "" || c.TaskSpec != "" {
		failures = append(failures, checkSubmittedTasks(tr, c.TaskKind, c.TaskSpec, len(failures) > 0)...)
	}

	if len(c.OneIssue) > 0 {
		failures = append(failures, checkOneIssue(tr, c.OneIssue)...)
	}

	return failures
}

// Grade grades a run of c: the code graders, then, when they pass and the case has a rubric, the judge.
func (c Case) Grade(ctx context.Context, j evalkit.Judge, tr evalkit.Transcript) (evalkit.Sample, error) {
	if failures := c.Check(tr); len(failures) > 0 || c.Want.Judge == "" {
		return evalkit.Grade(tr, failures), nil
	}

	return c.Want.Grade(ctx, j, tr, Answer(tr))
}

var (
	heredocStartRE = regexp.MustCompile(`<<-?\s*['"]?(\w+)['"]?`)
	heredocMarkRE  = regexp.MustCompile(`^<<HEREDOC(\d+)$`)
	outRedirRE     = regexp.MustCompile(`^(\d|&)?>>?(&\d)?`)
)

// checkOneIssue replays the transcript on a stand-in shell and checks that it opened exactly one issue, with `gh
// issue create` or a POST through `gh api`, whose title and body match every one of says.
func checkOneIssue(tr evalkit.Transcript, says []string) []string {
	sh := evalkit.NewShell(Dir, nil, "", nil)

	var issues []string

	sh.Commands = map[string]func([]string) (string, int, bool){
		"gh": func([]string) (string, int, bool) { return "", 0, true },
	}
	sh.OnExec = func(name string, args []string, stdin string) {
		if text, ok := openedIssue(sh, name, args, stdin); ok {
			issues = append(issues, text)
		}
	}

	for _, call := range tr.Calls {
		sh.Handle(call.Name, call.Args)
	}

	if len(issues) != 1 {
		return []string{fmt.Sprintf("it opened %d issues, wanted one", len(issues))}
	}

	var failures []string

	for _, re := range says {
		if !regexp.MustCompile(re).MatchString(issues[0]) {
			failures = append(failures, fmt.Sprintf("the issue does not say /%s/", re))
		}
	}

	return failures
}

var issuesPathRE = regexp.MustCompile(`^/?repos/[^/]+/[^/]+/issues/?$`)

// openedIssue is the title and body of the issue a gh command opens; ok is false for any other command.
func openedIssue(sh *evalkit.Shell, name string, args []string, stdin string) (string, bool) {
	if filepath.Base(name) != "gh" || slices.Contains(args, "--help") || slices.Contains(args, "-h") {
		return "", false
	}

	api := len(args) > 0 && args[0] == "api" && slices.ContainsFunc(args, issuesPathRE.MatchString)
	if !api && (len(args) < 2 || args[0] != "issue" || args[1] != "create") {
		return "", false
	}

	read := func(path string) string {
		if path == "-" {
			return stdin
		}

		text, _ := sh.Read(path)

		return text
	}

	var text []string

	posts := false

	for i := 0; i < len(args); i++ {
		flag, value, joined := strings.Cut(args[i], "=")
		if !strings.HasPrefix(flag, "-") {
			continue
		}

		if !joined && i+1 < len(args) {
			value = args[i+1]
		}

		switch {
		case !api && (flag == "--title" || flag == "-t" || flag == "--body" || flag == "-b"):
			text = append(text, value)
		case !api && (flag == "--body-file" || flag == "-F"):
			text = append(text, read(value))
		case api && (flag == "-f" || flag == "-F" || flag == "--field" || flag == "--raw-field"):
			field := value
			if joined {
				field = strings.TrimPrefix(args[i], flag+"=")
			}

			key, v, _ := strings.Cut(field, "=")

			if path, ok := strings.CutPrefix(v, "@"); ok && (flag == "-F" || flag == "--field") {
				v = read(path)
			}

			posts = posts || key == "title"
			text = append(text, v)
		case api && flag == "--input":
			posts = true
			text = append(text, read(value))
		}
	}

	return strings.Join(text, "\n"), !api || posts
}

// submittedTask is what the graders read of a Task the transcript creates.
type submittedTask struct {
	Kind string `json:"kind"`
	Spec string `json:"spec"`
}

// checkSubmittedTasks replays the transcript on a stand-in shell and checks the Tasks actually submitted by
// `hypomnema tasks create` (from its `--file` payload, stdin redirection/heredoc/pipe when `--file -`, or its flags),
// ignoring unsubmitted drafts: the kind of every one, and that the spec of one says spec.
func checkSubmittedTasks(tr evalkit.Transcript, kind, spec string, alreadyFailed bool) []string {
	sh := evalkit.NewShell(Dir, nil, "", nil)

	var (
		submitted int
		specs     []string
		failures  []string
		bodies    []string
	)

	sh.Commands = map[string]func([]string) (string, int, bool){
		"hypomnema": func(args []string) (string, int, bool) {
			if len(args) >= 2 && args[0] == "tasks" && args[1] == "create" {
				return `{"tasks":[{"id":"tsk_new1","status":"queued"}]}`, 0, true
			}

			return "", 0, false
		},
	}

	var onPart func(seg, res string)

	onPart = func(seg, _ string) {
		stages := evalkit.SplitPipe(seg)
		for idx, st := range stages {
			words := evalkit.Fields(strings.TrimSpace(st))
			if len(words) < 3 || filepath.Base(words[0]) != "hypomnema" || words[1] != "tasks" || words[2] != "create" {
				continue
			}

			cleanArgs, stdin, hasStdin := parseStageArgsAndStdin(sh, bodies, stages[:idx], words[1:], &onPart)

			tasks, errs, ok := parseTasksCreate(sh, stdin, hasStdin, cleanArgs)
			if !ok {
				continue
			}

			submitted++
			failures = append(failures, errs...)

			for _, task := range tasks {
				specs = append(specs, task.Spec)

				switch {
				case kind == "" || task.Kind == kind:
				case task.Kind == "":
					failures = append(failures, fmt.Sprintf("submitted Task omitted kind, wanted %q", kind))
				default:
					failures = append(failures, fmt.Sprintf("submitted Task has kind %q, wanted %q", task.Kind, kind))
				}
			}
		}
	}

	sh.Part = onPart

	for _, call := range tr.Calls {
		bodies = nil
		args := call.Args

		if call.Name == "bash" {
			cmd := strings.ReplaceAll(evalkit.Str(call.Args, "command"), "\r\n", "\n")
			bodies = extractHeredocBodies(cmd)
			args = map[string]any{"command": cmd}
		}

		sh.Handle(call.Name, args)
	}

	if submitted == 0 && !alreadyFailed {
		failures = append(failures, "it created no Task")
	}

	if spec != "" && submitted > 0 && !slices.ContainsFunc(specs, regexp.MustCompile(spec).MatchString) {
		failures = append(failures, fmt.Sprintf("no submitted Task's spec says /%s/", spec))
	}

	return failures
}

// parseStageArgsAndStdin strips shell redirections from words (starting at "tasks") and resolves stdin for this
// pipeline stage from `< file`, `<<HEREDOCn`, or an upstream pipe stage.
func parseStageArgsAndStdin(sh *evalkit.Shell, bodies, upstream, words []string, onPart *func(string, string),
) (clean []string, stdin string, hasStdin bool) {
	for i := 0; i < len(words); i++ {
		w := words[i]

		if m := heredocMarkRE.FindStringSubmatch(w); m != nil {
			var idx int
			if _, err := fmt.Sscanf(m[1], "%d", &idx); err == nil && idx >= 0 && idx < len(bodies) {
				stdin, hasStdin = bodies[idx], true
			}

			continue
		}

		if w == "<" || w == "0<" {
			if i+1 < len(words) {
				i++
				stdin, hasStdin = sh.Read(words[i])
			}

			continue
		}

		if rest, ok := strings.CutPrefix(w, "0<"); ok && rest != "" && !strings.HasPrefix(rest, "&") {
			stdin, hasStdin = sh.Read(rest)

			continue
		}

		if rest, ok := strings.CutPrefix(w, "<"); ok && rest != "" && !strings.HasPrefix(rest, "<") &&
			!strings.HasPrefix(rest, "&") {
			stdin, hasStdin = sh.Read(rest)

			continue
		}

		if m := outRedirRE.FindString(w); m != "" {
			if m == w && !strings.Contains(m, "&") && i+1 < len(words) {
				i++
			}

			continue
		}

		clean = append(clean, w)
	}

	if !hasStdin && len(upstream) > 0 {
		sh.Part = nil
		out, ok := sh.RunCut(strings.Join(upstream, " | "), bodies)
		sh.Part = *onPart

		if ok {
			stdin, hasStdin = out, true
		}
	}

	return clean, stdin, hasStdin
}

func parseTasksCreate(sh *evalkit.Shell, stdin string, hasStdin bool, args []string,
) (tasks []submittedTask, errs []string, ok bool) {
	if len(args) < 2 || args[0] != "tasks" || args[1] != "create" {
		return nil, nil, false
	}

	var (
		filePath string
		flags    submittedTask
		hasSpec  bool
	)

	for i := 2; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}

		if a == "--help" || a == "-h" || a == "help" {
			return nil, nil, false
		}

		if !strings.HasPrefix(a, "-") {
			continue
		}

		name := strings.TrimLeft(a, "-")
		val, hasEq := "", false

		if k, v, eq := strings.Cut(name, "="); eq {
			name, val, hasEq = k, v, true
		}

		if name == "help" || name == "h" {
			return nil, nil, false
		}

		if name == "json" {
			continue
		}

		if !hasEq && i+1 < len(args) {
			i++
			val = args[i]
		}

		switch name {
		case "file":
			filePath = val
		case "kind":
			flags.Kind = val
		case "spec":
			flags.Spec, hasSpec = val, true
		case "spec-file":
			hasSpec = true
			if flags.Spec = stdin; val != "-" {
				flags.Spec, _ = sh.Read(val)
			}
		}
	}

	if filePath != "" {
		var (
			raw   string
			found bool
		)

		if filePath == "-" {
			raw, found = stdin, hasStdin
		} else {
			raw, found = sh.Read(filePath)
		}

		if !found {
			return nil, []string{fmt.Sprintf("submitted tasks file %q was not written", filePath)}, true
		}

		var body struct {
			Tasks []submittedTask `json:"tasks"`
		}

		if err := json.Unmarshal([]byte(raw), &body); err != nil {
			return nil, []string{fmt.Sprintf("submitted tasks file %q is not valid JSON: %v", filePath, err)}, true
		}

		if len(body.Tasks) == 0 {
			return nil, []string{fmt.Sprintf("submitted tasks file %q contains no tasks", filePath)}, true
		}

		return body.Tasks, nil, true
	}

	if hasSpec {
		return []submittedTask{flags}, nil, true
	}

	return nil, nil, false
}

// extractHeredocBodies extracts heredoc bodies in the same order evalkit.Shell assigns <<HEREDOC0, <<HEREDOC1, ...
func extractHeredocBodies(line string) []string {
	var bodies []string

	for from := 0; ; {
		loc := heredocStartRE.FindStringSubmatchIndex(line[from:])
		if loc == nil {
			return bodies
		}

		for i := range loc {
			loc[i] += from
		}

		tag := line[loc[2]:loc[3]]
		rest := line[loc[1]:]

		nl := strings.Index(rest, "\n")
		if nl < 0 {
			return bodies
		}

		body := rest[nl+1:]
		end := -1

		lines := strings.Split(body, "\n")
		for i, l := range lines {
			if strings.TrimSpace(l) == tag {
				end = i

				break
			}
		}

		if end < 0 {
			return bodies
		}

		bodies = append(bodies, strings.Join(lines[:end], "\n")+"\n")
		after := strings.Join(lines[end+1:], "\n")
		mark := fmt.Sprintf("<<HEREDOC%d", len(bodies)-1)
		line = line[:loc[0]] + mark + rest[:nl] + "\n" + after
		from = loc[0] + len(mark)
	}
}

// Answer is what the Bot told the owner.
func Answer(tr evalkit.Transcript) string { return strings.Join(tr.Texts, "\n") }

// Eval is the coordinator eval on the main Bot's model and its fallbacks.
func Eval(t Texts, cases []Case) evalkit.Eval[Case] {
	return evalkit.Eval[Case]{
		Name:  "coordinator",
		Cases: cases,
		Meta:  func(c Case) evalkit.Meta { return c.Meta },
		Models: func(ctx context.Context, o *evalkit.Options) ([]evalkit.Model, error) {
			return o.ModelsOr(ctx, func(ctx context.Context) ([]evalkit.Model, error) {
				b, err := evalkit.LoadMainBot(ctx, o.Bots)

				return b.Models(), err
			})
		},
		Samples: 2,
		Run: func(ctx context.Context, env evalkit.Env, m evalkit.Model, c Case) (evalkit.Sample, error) {
			tr, err := evalkit.Play(ctx, env.Gateway, m, Scene(t, c, env.Steps))
			if err != nil {
				return evalkit.Sample{Transcript: tr}, err
			}

			return c.Grade(ctx, env.Judge, tr)
		},
	}
}

func persona(own []byte) (texts.Persona, error) {
	if len(own) == 0 {
		return texts.Hypo, nil
	}

	return texts.PersonaOf(own)
}
