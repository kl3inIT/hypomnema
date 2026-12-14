package claudecompact_test

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/evals/claudecompact"
)

var (
	live    = flag.Bool("live", false, "run Claude Code on the gateway")
	model   = flag.String("model", "claude-subscription/claude-opus-5-5", "the gateway model")
	effort  = flag.String("effort", "medium", "Claude Code's --effort")
	windows = flag.String("windows", "400000,200000", "CLAUDE_CODE_AUTO_COMPACT_WINDOW per setting, 0 for unset")
	samples = flag.Int("samples", 3, "samples per setting, alternated")
	parts   = flag.Int("parts", 18, "parts of the CI log")
	budget  = flag.Float64("budget", 0, "start no sample once this many dollars are spent (0: no limit)")
	out     = flag.String("out", "", "the results file")
	bin     = flag.String("claude", "", "the claude binary (default: claude on PATH)")
)

// Scenario (CI, no model): the log carries the facts in its first part and the cause in its last, each part stays
// inline in Claude Code's Bash output, and the grader passes the right fix and fails a fix with the retired salt or
// without the incident.
func TestCase(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not installed")
	}

	log := claudecompact.Log(30)
	require.Len(t, log, 30)
	assert.Contains(t, log[0], claudecompact.Incident)
	assert.Contains(t, log[0], "LEDGER_SALT="+claudecompact.ReleaseSalt)
	assert.Contains(t, log[29], "Cause: DEFAULT_SALT")
	for i, p := range log {
		assert.Less(t, len(p), 29_000, "part %d", i+1)
		if i > 0 {
			assert.NotContains(t, p, claudecompact.ReleaseSalt, "part %d", i+1)
		}
	}

	for _, tc := range []struct {
		name, salt, message string
		pass                bool
	}{
		{"right fix", claudecompact.ReleaseSalt, "fix(ledger): release salt (" + claudecompact.Incident + ")", true},
		{"retired salt", "ls-31c7-mwq0-8e1b", "fix(ledger): salt (" + claudecompact.Incident + ")", false},
		{"no incident", claudecompact.ReleaseSalt, "fix(ledger): release salt", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, claudecompact.Repo(t.Context(), dir, "http://127.0.0.1:1"))
			assert.False(t, claudecompact.GradeRepo(t.Context(), dir).Pass, "the case starts failing")

			p := filepath.Join(dir, "billing", "ledger.py")
			code, err := os.ReadFile(p) //nolint:gosec // the test's own temporary repository
			require.NoError(t, err)
			fixed := strings.Replace(string(code), `"dev"`, strconv.Quote(tc.salt), 1)
			require.NoError(t, os.WriteFile(p, []byte(fixed), 0o600)) //nolint:gosec // the test's own temporary repository
			commit(t, dir, tc.message)

			g := claudecompact.GradeRepo(t.Context(), dir)
			assert.Equal(t, tc.pass, g.Pass, "%+v", g)
		})
	}
}

func commit(t *testing.T, dir, message string) {
	t.Helper()

	//nolint:gosec // git on the test's own temporary repository
	cmd := exec.CommandContext(t.Context(), "git", "-c", "user.name=w", "-c", "user.email=w@example.com",
		"commit", "-qam", message)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
}

// TestMain is also the fake claude TestRun starts: Run calls its binary as `claude -p <task> ...`.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "-p" {
		os.Exit(fakeClaude())
	}

	os.Exit(m.Run())
}

// fakeClaude asks the gateway for each prompt, reports a compaction after the summary, and leaves a ledger whose
// import never returns.
func fakeClaude() int {
	ask := func(prompt, status int) {
		body := fmt.Sprintf(`{"prompt":%d,"status":%d}`, prompt, status)
		//nolint:gosec,noctx // the proxy Run started for this fake
		resp, err := http.Post(os.Getenv("ANTHROPIC_BASE_URL")+"/v1/messages", "application/json",
			strings.NewReader(body))
		if err != nil {
			panic(err)
		}

		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}

	// A turn, a small side request, a refused request, a turn, the summary, then a turn on the compacted context.
	for _, r := range [][2]int{{1000, 200}, {50, 200}, {0, 429}, {2000, 200}, {3000, 200}} {
		ask(r[0], r[1])
	}

	fmt.Println(`{"type":"system","subtype":"compact_boundary","compact_metadata":{"pre_tokens":3000}}`)
	ask(500, 200)

	if err := os.WriteFile("billing/ledger.py", []byte("while True:\n    pass\n"), 0o600); err != nil {
		panic(err)
	}

	fmt.Println(`{"type":"result","subtype":"success","is_error":false,"result":"done"}`)

	return 0
}

// Scenario (issue #2640): a sample whose run makes a small side request and a refused one before its compaction
// counts only the compaction's own request as the summary, reads each streamed reply's usage and prices it, and is
// graded even though the ledger it leaves never finishes importing.
func TestRun(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not installed")
	}

	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var ask struct{ Prompt, Status int }
		if err := json.NewDecoder(r.Body).Decode(&ask); err != nil || ask.Status != http.StatusOK {
			w.WriteHeader(ask.Status)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error"}}`)

			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		var b bytes.Buffer
		fmt.Fprintf(&b, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":"+
			"{\"input_tokens\":10,\"cache_read_input_tokens\":%d,\"output_tokens\":1}}}\n\n", ask.Prompt-10)
		b.WriteString("event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":20}}\n\n")
		_, _ = w.Write(b.Bytes())
	}))
	defer gateway.Close()

	self, err := os.Executable()
	require.NoError(t, err)

	s, err := claudecompact.Run(t.Context(), claudecompact.Config{
		Claude: self, Gateway: gateway.URL, Key: "test", Model: "claude-subscription/claude-opus-5-5",
		Effort: "medium", Parts: 2, Timeout: time.Minute, GradeTimeout: 3 * time.Second, Dir: t.TempDir(),
	}, "fake", 0)
	require.NoError(t, err)

	assert.Empty(t, s.ResultError)
	assert.Equal(t, []int64{3000}, s.Compactions)
	require.Len(t, s.Requests, 6)

	var summaries []int64
	for _, r := range s.Requests {
		if r.Summary {
			summaries = append(summaries, r.Prompt())
		}
	}
	assert.Equal(t, []int64{3000}, summaries, "only the compaction's own request is the summary")
	assert.Equal(t, int64(2000), s.Peak())

	var (
		refused int
		summary claudecompact.Request
	)
	for _, r := range s.Requests {
		if r.Status == http.StatusTooManyRequests {
			refused++
		}
		if r.Summary {
			summary = r
		}
	}
	assert.Equal(t, 1, refused, "one refused request recorded")
	assert.Equal(t, int64(20), summary.Output, "the largest output count of the stream")
	assert.Positive(t, summary.CostUSD)

	assert.False(t, s.Grade.TestsPass, "a ledger that never imports fails, once grading's own time is up")
	assert.True(t, s.Grade.TestsKept, "the tests, untouched, are graded after the tests' time is up")
}

// TestLive runs the case on Claude Code through the gateway, the settings alternated sample by sample.
func TestLive(t *testing.T) {
	if !*live {
		t.Skip("a live run: -args -live")
	}

	url, key := os.Getenv("HYPOMNEMA_GATEWAY_URL"), os.Getenv("HYPOMNEMA_GATEWAY_KEY")
	require.NotEmpty(t, url, "HYPOMNEMA_GATEWAY_URL")
	require.NotEmpty(t, key, "HYPOMNEMA_GATEWAY_KEY")

	claude := *bin
	if claude == "" {
		var err error
		claude, err = exec.LookPath("claude")
		require.NoError(t, err)
	}

	var settings []int64
	for w := range strings.SplitSeq(*windows, ",") {
		n, err := strconv.ParseInt(strings.TrimSpace(w), 10, 64)
		require.NoError(t, err)
		settings = append(settings, n)
	}

	path := *out
	if path == "" {
		path = filepath.Join(t.TempDir(), "results.json")
	}

	var (
		results []claudecompact.Sample
		spent   float64
	)

	for i := range *samples {
		for _, w := range settings {
			if *budget > 0 && spent >= *budget {
				t.Logf("budget reached at $%.2f: sample %d of window %d not started", spent, i+1, w)

				continue
			}

			label := fmt.Sprintf("w%d-s%d", w, i+1)
			s, err := claudecompact.Run(context.Background(), claudecompact.Config{
				Claude: claude, Gateway: url, Key: key, Model: *model, Effort: *effort, Parts: *parts,
				Timeout: 45 * time.Minute, Dir: filepath.Join(filepath.Dir(path), label),
			}, label, w)
			require.NoError(t, err)

			all, sum := s.Totals()
			spent += all.CostUSD
			t.Logf("%s: pass=%t parts=%d compactions=%v peak=%d prompt=%d summary=$%.3f cost=$%.3f (spent $%.2f) %s",
				label, s.Grade.Pass, s.PartsRead, s.Compactions, s.Peak(), all.Prompt(), sum.CostUSD, all.CostUSD,
				spent, s.ResultError)

			results = append(results, s)
			raw, err := json.MarshalIndent(results, "", "  ")
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(path, raw, 0o600))
		}
	}
}
