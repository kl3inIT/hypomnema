package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/bridge"
	"github.com/kl3inIT/hypomnema/internal/node/runner"
	"github.com/kl3inIT/hypomnema/internal/node/shim"
	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// The test binary plays three parts: the tests, the shim (`shim --dir D`),
// and a fake codex (FAKE_CODEX set) that prints what `codex exec --json` does.
func TestMain(m *testing.M) {
	if len(os.Args) == 4 && os.Args[1] == "shim" && os.Args[2] == "--dir" {
		if err := shim.Main(context.Background(), os.Args[3]); err != nil {
			os.Exit(2)
		}

		os.Exit(0)
	}

	if mode := os.Getenv("FAKE_CODEX"); mode != "" {
		os.Exit(fakeCodex(mode))
	}

	os.Exit(m.Run())
}

// fakeCodex is one turn of `codex exec --json -`: it reads the prompt to the
// end of its input, records what it was given in its cwd, and prints events.
func fakeCodex(mode string) int {
	prompt, _ := io.ReadAll(os.Stdin)

	//nolint:gosec // fixed names in the cwd
	_ = os.WriteFile("argv.txt", []byte(strings.Join(os.Args[1:], "\n")), 0o600)
	_ = os.WriteFile("prompt.txt", prompt, 0o600)
	//nolint:gosec // fixed names in the cwd
	_ = os.WriteFile("env.txt", []byte(os.Getenv(keyVariable)+"\n"+os.Getenv("CODEX_HOME")), 0o600)

	out := json.NewEncoder(os.Stdout)

	if mode == "refused" {
		emit(out, map[string]any{"type": "error", "message": "unexpected status 401 Unauthorized"})

		return 1
	}

	emit(out, map[string]any{"type": "thread.started", "thread_id": "0199-thread"})
	emit(out, map[string]any{"type": "turn.started"})
	emit(out, map[string]any{
		"type": "item.completed", "item": map[string]any{"type": "agent_message", "text": "Adding the button."},
	})

	switch mode {
	case "hang":
		time.Sleep(time.Minute)

		return 0
	case "limited":
		emit(out, map[string]any{
			"type": "turn.failed", "error": map[string]any{"message": limitMessage},
		})

		return 1
	case "rate_limited_429":
		emit(out, map[string]any{"type": "error", "message": "Reconnecting... 1/1 (" + retryLimit429Message + ")"})
		emit(out, map[string]any{"type": "error", "message": retryLimit429Message})
		emit(out, map[string]any{
			"type": "turn.failed", "error": map[string]any{"message": retryLimit429Message},
		})

		return 1
	case "stream_resumed":
		emit(out, map[string]any{"type": "error", "message": streamReconnectMessage})
		_ = bridge.Finish(bridgeDir(), bridge.Final{
			Summary:  "added the button",
			Evidence: []nodeproto.Evidence{{Kind: "pull_request", Ref: "kl3inIT/second-bite#7"}},
		})
	case "bad_gateway":
		emit(out, map[string]any{"type": "error", "message": badGateway502Message})
		emit(out, map[string]any{
			"type": "turn.failed", "error": map[string]any{"message": badGateway502Message},
		})

		return 1
	case "overflow":
		emit(out, map[string]any{"type": "error", "message": overflowMessage})
		emit(out, map[string]any{"type": "turn.failed", "error": map[string]any{"message": overflowMessage}})

		return 1
	case "nofinish":
	default:
		_ = bridge.Finish(bridgeDir(), bridge.Final{
			Summary:  "added the button",
			Evidence: []nodeproto.Evidence{{Kind: "pull_request", Ref: "kl3inIT/second-bite#7"}},
		})
	}

	emit(out, map[string]any{"type": "turn.completed", "usage": map[string]any{
		"input_tokens": 10200, "cached_input_tokens": 9000, "output_tokens": 300,
	}})

	return 0
}

// limitMessage is how the Codex CLI ends a turn on the gateway's usage limit
// (issue #756): seen of codex-cli 0.169.0 against the gateway's answer.
const limitMessage = "You’ve hit your usage limit. Try again at Nov 20th, 2099 1:12 PM."

// retryLimit429Message is how codex-cli 0.174.0 ends a turn on a plain HTTP 429
// with Retry-After after stream_max_retries=1 (issue #2318).
const retryLimit429Message = "exceeded retry limit, last status: 429 Too Many Requests"

// streamReconnectMessage is how codex-cli 0.174.0 reports a mid-stream SSE drop before
// reconnecting and completing the turn with stream_max_retries=1 (issue #2318).
const streamReconnectMessage = "Reconnecting... 1/1 (stream disconnected before completion: " +
	"stream closed before response.completed)"

// badGateway502Message is how codex-cli 0.174.0 ends a turn after HTTP 502 exhausts
// request_max_retries (issue #2318).
const badGateway502Message = "unexpected status 502 Bad Gateway: <html>502 Bad Gateway</html>"

// overflowMessage is how the Codex CLI ends a turn whose thread outgrew the
// model's context window (codex-rs/protocol/src/error.rs:146-149), as the
// reviews of 2026-11-19 failed (issue #1052).
const overflowMessage = "Codex ran out of room in the model's context window. " +
	"Start a new thread or clear earlier history before retrying."

func emit(out *json.Encoder, v map[string]any) {
	if err := out.Encode(v); err != nil {
		os.Exit(4)
	}
}

// bridgeDir is the bridge directory named in the tools server's arguments,
// as the real tools server gets it.
func bridgeDir() string {
	for _, a := range os.Args {
		raw, ok := strings.CutPrefix(a, "mcp_servers.hypomnema.args=")
		if !ok {
			continue
		}

		var args []string
		if json.Unmarshal([]byte(raw), &args) == nil && len(args) == 3 {
			return args[2]
		}
	}

	return ""
}

// reporter records what the Supervisor reports.
type reporter struct {
	mu       sync.Mutex
	started  []string
	finished []nodeproto.Finished
	exited   int
	stopped  int
	done     chan struct{}
	once     sync.Once
}

func newReporter() *reporter { return &reporter{done: make(chan struct{})} }

func (r *reporter) end() { r.once.Do(func() { close(r.done) }) }

func (r *reporter) ID() string { return "dsp_1" }

func (r *reporter) Started(_ context.Context, processRef, session string, _ *nodeproto.Checkpoint) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.started = append(r.started, strings.SplitN(processRef, ":", 2)[0]+" "+session)

	return nil
}

func (r *reporter) Ask(context.Context, int, nodeproto.Ask) (string, error) { return "rep_q", nil }
func (r *reporter) QueuedAsks(context.Context) ([]nodeproto.Report, error)  { return nil, nil }
func (r *reporter) Withdraw(context.Context, string) error                  { return nil }

func (r *reporter) AnswerReceived(context.Context, string) error             { return nil }
func (r *reporter) MessageAcked(context.Context, nodeproto.MessageAck) error { return nil }

func (r *reporter) PublishedHead(context.Context, nodeproto.PublishedHead) error     { return nil }
func (r *reporter) PublishedPRBody(context.Context, nodeproto.PublishedPRBody) error { return nil }

func (r *reporter) TurnUsage(context.Context, nodeproto.TurnUsage) error { return nil }

func (r *reporter) Finished(_ context.Context, f nodeproto.Finished) error {
	r.mu.Lock()
	r.finished = append(r.finished, f)
	r.mu.Unlock()
	r.end()

	return nil
}

func (r *reporter) Exited(context.Context, nodeproto.Exited) error {
	r.mu.Lock()
	r.exited++
	r.mu.Unlock()
	r.end()

	return nil
}

func (r *reporter) Stopped(context.Context, nodeproto.Stopped) error {
	r.mu.Lock()
	r.stopped++
	r.mu.Unlock()
	r.end()

	return nil
}

func (r *reporter) wait(t *testing.T) {
	t.Helper()

	select {
	case <-r.done:
	case <-time.After(20 * time.Second):
		t.Fatal("the worker did not end")
	}
}

type rig struct {
	t        *testing.T
	sup      *runner.Supervisor
	rt       *CodexRuntime
	worktree string
}

func socketTestHome(t *testing.T) string {
	t.Helper()

	home, err := os.MkdirTemp("", "hy-") //nolint:usetesting // The test name in t.TempDir can exceed the socket limit.
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, os.RemoveAll(home)) })

	return home
}

func newRig(t *testing.T, mode string) *rig {
	t.Helper()

	exe, err := os.Executable()
	require.NoError(t, err)

	home := socketTestHome(t)

	return &rig{
		t: t, worktree: filepath.Join(t.TempDir(), "wt"),
		sup: &runner.Supervisor{Home: home, Exe: exe, Logger: slog.New(slog.DiscardHandler)},
		rt: &CodexRuntime{
			Home: home, Exe: exe, Codex: exe, URL: "https://hypomnema.example/", Env: []string{"FAKE_CODEX=" + mode},
		},
	}
}

func (g *rig) dispatch(session string) statedb.Dispatch {
	return statedb.Dispatch{
		ID: "dsp_1", State: statedb.StateAccepted, Epoch: 1,
		Offer: nodeproto.Offer{
			DispatchID: "dsp_1", TaskID: "tsk_1", RunID: "run_1", Profile: "implementer",
			Spec: "add the Google login button", ConversationID: "cnv_1", Worktree: g.worktree, Runtime: "codex",
			AccountRef: "gateway", Model: "gpt-sol", Effort: "max", ModelKey: "hyp_gateway_v1_test",
			CLISessionRef: session,
		},
		Accepted: &nodeproto.Accepted{Epoch: 1},
	}
}

func (g *rig) file(name string) string {
	g.t.Helper()

	raw, err := os.ReadFile(filepath.Join(g.worktree, name)) //nolint:gosec // the test's own temporary directory
	require.NoError(g.t, err)

	return string(raw)
}

// Scenario (issue #2477, rows 1, 2 and 6): a fork's review on a public repository runs without Codex's read-only
// sandbox (so gh reaches GitHub), denies every code-running command from claude-code-action's untrusted-pr.ts plus
// git push and apply_patch via CODEX_HOME/rules/default.rules, and blocks edit tools via CODEX_HOME/hooks.json.
func TestAReadOnlyReviewUsesDenyRulesWithoutSandbox(t *testing.T) {
	t.Parallel()

	g := newRig(t, "success")
	r := newReporter()
	d := g.dispatch("")
	d.Offer.Profile, d.Offer.ReadOnly = "reviewer", true
	d.ReviewInstructions = "### AGENTS.md\nRoot rule.\n### web/AGENTS.md\nScoped rule."
	require.NoError(t, g.sup.Start(t.Context(), g.rt, d, r))
	r.wait(t)

	assert.Contains(t, g.file("prompt.txt"), d.ReviewInstructions)
	argv := g.file("argv.txt")
	assert.Contains(t, argv, `project_doc_fallback_filenames=["CLAUDE.md"]`)
	assert.Contains(t, argv, "--dangerously-bypass-approvals-and-sandbox")
	assert.Contains(t, argv, "--dangerously-bypass-hook-trust")
	assert.NotContains(t, argv, "--sandbox\nread-only")

	codexHome := filepath.Join(g.rt.Home, "conversations", d.Offer.ConversationID, "codex")
	rulesBytes, err := os.ReadFile(filepath.Join(codexHome, "rules", "default.rules")) //nolint:gosec // test temp dir
	require.NoError(t, err, "expected CODEX_HOME/rules/default.rules for read-only review")
	rules := string(rulesBytes)

	wantPatterns := []string{
		`["bun"]`, `["bunx"]`, `["deno"]`, `["jest"]`, `["node"]`, `["npm"]`, `["npx"]`, `["pnpm"]`,
		`["ts-node"]`, `["tsx"]`, `["vitest"]`, `["yarn"]`,
		`["hatch"]`, `["nox"]`, `["pip"]`, `["pip3"]`, `["pipenv"]`, `["poetry"]`, `["pytest"]`,
		`["python"]`, `["python3"]`, `["tox"]`, `["uv"]`, `["uvx"]`,
		`["bundle"]`, `["cargo"]`, `["cmake"]`, `["composer"]`, `["docker"]`, `["dotnet"]`, `["go"]`,
		`["gradle"]`, `["./gradlew"]`, `["java"]`, `["just"]`, `["make"]`, `["mvn"]`, `["./mvnw"]`,
		`["perl"]`, `["php"]`, `["rake"]`, `["rspec"]`, `["ruby"]`, `["task"]`,
		`["bash"]`, `["dash"]`, `["sh"]`, `["zsh"]`,
		`["git", "config"]`, `["git", "-c"]`, `["git", "push"]`, `["apply_patch"]`,
		`["glab", "mr", "approve"]`, `["glab", "mr", "merge"]`, `["glab", "mr", "accept"]`,
		`["glab", "mr", "note"]`, `["glab", "mr", "comment"]`,
	}
	for _, pat := range wantPatterns {
		assert.Contains(t, rules, `prefix_rule(pattern = `+pat+`, decision = "forbidden")`,
			"expected forbidden rule for %s", pat)
	}

	hooksBytes, err := os.ReadFile(filepath.Join(codexHome, "hooks.json")) //nolint:gosec // test temp dir
	require.NoError(t, err, "expected CODEX_HOME/hooks.json blocking edit tools")

	var hooksCfg struct {
		Hooks struct {
			PreToolUse []struct {
				Matcher string `json:"matcher"`
				Hooks   []struct {
					Type    string `json:"type"`
					Command string `json:"command"`
				} `json:"hooks"`
			} `json:"PreToolUse"`
		} `json:"hooks"`
	}
	require.NoError(t, json.Unmarshal(hooksBytes, &hooksCfg))
	require.Len(t, hooksCfg.Hooks.PreToolUse, 1)
	assert.Contains(t, hooksCfg.Hooks.PreToolUse[0].Matcher, "apply_patch")
	require.Len(t, hooksCfg.Hooks.PreToolUse[0].Hooks, 1)
	hookCmd := hooksCfg.Hooks.PreToolUse[0].Hooks[0].Command
	require.NotEmpty(t, hookCmd)

	// Codex treats PreToolUse exit 2 as a block only when stderr carries a reason; empty stderr counts as a failed
	// hook and lets apply_patch proceed (openai/codex codex-rs/hooks/src/events/pre_tool_use.rs:268-283).
	if runtime.GOOS != "windows" {
		cmd := exec.CommandContext(t.Context(), "sh", "-c", hookCmd) //nolint:gosec // test verifies generated hook
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		runErr := cmd.Run()

		var exitErr *exec.ExitError
		require.ErrorAs(t, runErr, &exitErr, "hook must exit non-zero")
		assert.Equal(t, 2, exitErr.ExitCode(), "hook must exit with code 2 to block PreToolUse")
		assert.NotEmpty(t, strings.TrimSpace(stderr.String()),
			"hook must write a non-empty reason to stderr so Codex blocks apply_patch")
	}
}

// Scenario (issue #2477, row 6): a reviewer whose offer is not read-only (a worker's own PR review, or a fork's
// review on a private repository) gets no deny rules and no edit-blocking hooks.
func TestANonReadOnlyReviewerHasNoDenyRules(t *testing.T) {
	t.Parallel()

	g := newRig(t, "success")
	r := newReporter()
	d := g.dispatch("")
	d.Offer.Profile, d.Offer.ReadOnly = "reviewer", false
	require.NoError(t, g.sup.Start(t.Context(), g.rt, d, r))
	r.wait(t)

	argv := g.file("argv.txt")
	assert.Contains(t, argv, "--dangerously-bypass-approvals-and-sandbox")
	assert.NotContains(t, argv, "--dangerously-bypass-hook-trust")

	codexHome := filepath.Join(g.rt.Home, "conversations", d.Offer.ConversationID, "codex")
	_, err := os.Stat(filepath.Join(codexHome, "rules", "default.rules"))
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = os.Stat(filepath.Join(codexHome, "hooks.json"))
	require.ErrorIs(t, err, os.ErrNotExist)
}

// Scenario: a Codex worker's turn that succeeds. The CLI is pointed at the
// control plane's gateway with the Dispatch's key in its environment, not on
// its command line; it keeps its state in the Conversation's own directory;
// it gets the prompt on its input and the tools server; its thread id is
// reported as the session, and finish's summary with the usage as the outcome.
func TestACodexWorkerRunsThroughTheGateway(t *testing.T) {
	t.Parallel()

	g := newRig(t, "success")
	r := newReporter()
	d := g.dispatch("")
	d.Offer.ModelContextWindow = 200000
	require.NoError(t, g.sup.Start(t.Context(), g.rt, d, r))
	r.wait(t)

	assert.Equal(t, []string{"shim 0199-thread"}, r.started)
	require.Len(t, r.finished, 1)

	f := r.finished[0]
	assert.Empty(t, f.Class)
	assert.Equal(t, "added the button", f.Summary)
	assert.Equal(t, []nodeproto.Evidence{{Kind: "pull_request", Ref: "kl3inIT/second-bite#7"}}, f.Evidence)
	assert.Equal(t, &nodeproto.Usage{Input: 1200, Output: 300, CacheRead: 9000}, f.Usage)

	format, err := os.ReadFile(filepath.Join(g.rt.Home, "run", "dsp_1", "format"))
	require.NoError(t, err)
	assert.Equal(t, "codex", string(format), "the journal says how it is to be read")

	argv := g.file("argv.txt")
	for _, want := range []string{
		"exec\n--json\n--skip-git-repo-check\n--ignore-user-config\n--dangerously-bypass-approvals-and-sandbox",
		`model_provider="hypomnema"`,
		`model_providers.hypomnema.base_url="https://hypomnema.example/v1"`,
		`model_providers.hypomnema.env_key="HYPOMNEMA_MODEL_KEY"`,
		`model_providers.hypomnema.wire_api="responses"`,
		`model_providers.hypomnema.supports_websockets=false`,
		`model_providers.hypomnema.request_max_retries=6`,
		`model_providers.hypomnema.stream_max_retries=1`,
		`model_providers.hypomnema.supports_standalone_web_search=true`,
		`model="gpt-sol"`,
		`model_reasoning_effort="xhigh"`,
		`mcp_servers.hypomnema.args=["mcp","--dir",`,
		"agents.enabled=false", "features.multi_agent=false", "features.multi_agent_v2=false",
		"features.plugins=false", "features.apps=false",
		"model_context_window=200000",
	} {
		assert.Contains(t, argv, want)
	}

	assert.NotContains(t, argv, "hyp_gateway_v1_test", "the key is not on the command line")
	assert.NotContains(t, argv, "\nresume\n")
	assert.True(t, strings.HasSuffix(argv, "\n-"), "the prompt is read from the input")

	env := strings.Split(g.file("env.txt"), "\n")
	assert.Equal(t, "hyp_gateway_v1_test", env[0])
	assert.Equal(t, filepath.Join(g.rt.Home, "conversations", "cnv_1", "codex"), env[1])

	assert.Contains(t, g.file("prompt.txt"), "add the Google login button")
	assert.Contains(t, g.file("prompt.txt"), "call the `finish` tool exactly once")
}

// Scenario: a follow-up Dispatch of a Conversation. The CLI resumes the
// thread it reported, from the Conversation's directory.
func TestAFollowUpResumesTheThread(t *testing.T) {
	t.Parallel()

	g := newRig(t, "success")
	r := newReporter()
	require.NoError(t, g.sup.Start(t.Context(), g.rt, g.dispatch("0199-thread"), r))
	r.wait(t)

	assert.Contains(t, g.file("argv.txt"), "\nresume\n0199-thread\n-")
	require.Len(t, r.finished, 1)
	assert.Empty(t, r.finished[0].Class)
}

// Scenario: how a turn that does not finish is reported. A key the gateway
// refuses before the thread starts is a failed start; a usage limit is a
// rate limit; a turn that ends without finish is the worker's failure, and
// one that ran out of the context window says so; a stopped worker is reported stopped; an offer with no gateway key is refused.
func TestHowACodexTurnEnds(t *testing.T) {
	t.Parallel()

	for mode, want := range map[string]string{
		"refused": "start_failed", "limited": "rate_limited", "rate_limited_429": "rate_limited",
		"bad_gateway": "worker_error", "nofinish": "worker_error",
	} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()

			g := newRig(t, mode)
			r := newReporter()
			require.NoError(t, g.sup.Start(t.Context(), g.rt, g.dispatch(""), r))
			r.wait(t)

			require.Len(t, r.finished, 1)
			assert.Equal(t, want, r.finished[0].Class, r.finished[0].Summary)
			assert.False(t, r.finished[0].ContextOverflow)

			// A runtime error is not labeled "stopped without finish", which a clean end keeps (issue #2626).
			switch mode {
			case "bad_gateway":
				assert.True(t, strings.HasPrefix(r.finished[0].Summary, "runtime error: "), r.finished[0].Summary)
			case "nofinish":
				assert.True(t, strings.HasPrefix(r.finished[0].Summary, "stopped without finish"), r.finished[0].Summary)
			}
		})
	}

	// A mid-stream SSE drop (e.g. a control-plane restart) emits a transient Reconnecting... error
	// before succeeding on retry; turn.completed clears it so the worker still finishes cleanly (issue #2318).
	t.Run("stream_resumed", func(t *testing.T) {
		t.Parallel()

		g := newRig(t, "stream_resumed")
		r := newReporter()
		require.NoError(t, g.sup.Start(t.Context(), g.rt, g.dispatch(""), r))
		r.wait(t)

		require.Len(t, r.finished, 1)
		assert.Empty(t, r.finished[0].Class)
		assert.Equal(t, "added the button", r.finished[0].Summary)
		assert.Equal(t, &nodeproto.Usage{Input: 1200, Output: 300, CacheRead: 9000}, r.finished[0].Usage)
	})

	// A thread that outgrew the window is the worker's failure, said to be one, so the next Dispatch starts a
	// new thread instead of resuming this one (issue #1052).
	t.Run("overflow", func(t *testing.T) {
		t.Parallel()

		g := newRig(t, "overflow")
		r := newReporter()
		require.NoError(t, g.sup.Start(t.Context(), g.rt, g.dispatch("0199-thread"), r))
		r.wait(t)

		require.Len(t, r.finished, 1)
		assert.Equal(t, "worker_error", r.finished[0].Class)
		assert.True(t, r.finished[0].ContextOverflow)
		assert.Contains(t, r.finished[0].Summary, "context window")
	})

	t.Run("stopped", func(t *testing.T) {
		t.Parallel()

		if runtime.GOOS == "windows" {
			t.Skip("a node runs on Linux: on Windows the shim's worker is in no group to kill")
		}

		g := newRig(t, "hang")
		r := newReporter()
		require.NoError(t, g.sup.Start(t.Context(), g.rt, g.dispatch(""), r))

		require.Eventually(t, func() bool {
			r.mu.Lock()
			defer r.mu.Unlock()

			return len(r.started) == 1
		}, 10*time.Second, 20*time.Millisecond)

		g.sup.Stop("dsp_1")
		r.wait(t)
		assert.Equal(t, 1, r.stopped)
	})

	t.Run("no key", func(t *testing.T) {
		t.Parallel()

		g := newRig(t, "success")
		d := g.dispatch("")
		d.Offer.ModelKey = ""

		err := g.sup.Start(t.Context(), g.rt, d, newReporter())
		require.ErrorContains(t, err, "no key of the model gateway")
	})
}

// Scenario: a follow-up Dispatch of a Conversation is given one skill, where
// the first was given another. Codex finds only the one now given in its
// CODEX_HOME's skills, beside its own .system (issue #21).
func TestCodexFindsTheSkillsOfItsDispatch(t *testing.T) {
	t.Parallel()

	g := newRig(t, "success")
	digest := strings.Repeat("cd", 32)
	kept := filepath.Join(g.rt.Home, "skills", digest)
	require.NoError(t, os.MkdirAll(kept, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(kept, "SKILL.md"), []byte("---\nname: pdf\n---\n"), 0o600))

	skillsDir := filepath.Join(g.rt.Home, "conversations", "cnv_1", "codex", "skills")
	require.NoError(t, os.MkdirAll(filepath.Join(skillsDir, "review-go"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(skillsDir, ".system"), 0o700))

	d := g.dispatch("0199-thread")
	d.Offer.Skills = []nodeproto.Skill{{Name: "pdf", Revision: 1, Digest: digest}}

	r := newReporter()
	require.NoError(t, g.sup.Start(t.Context(), g.rt, d, r))
	r.wait(t)

	entries, err := os.ReadDir(skillsDir)
	require.NoError(t, err)

	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}

	assert.Equal(t, []string{".system", "pdf"}, names)
}
