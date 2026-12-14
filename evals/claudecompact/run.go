package claudecompact

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/prices"
)

// Request is one model request Claude Code made, as the recording proxy saw it.
type Request struct {
	At          time.Time `json:"at"`
	Summary     bool      `json:"summary"`
	Status      int       `json:"status"`
	Input       int64     `json:"input_tokens"`
	CacheRead   int64     `json:"cache_read_tokens"`
	CacheWrite  int64     `json:"cache_write_tokens"`
	CacheWrite1 int64     `json:"cache_write_1h_tokens"`
	Output      int64     `json:"output_tokens"`
	CostUSD     float64   `json:"cost_usd"`

	// answered is when the reply's head reached the proxy: before Claude Code reads any of it.
	answered time.Time
	seq      int
}

// Prompt is the request's whole prompt: uncached, read from the cache and written to it.
func (r Request) Prompt() int64 { return r.Input + r.CacheRead + r.CacheWrite }

// Sample is one run of the case under one window.
type Sample struct {
	Label       string    `json:"label"`
	Window      int64     `json:"window"`
	Started     time.Time `json:"started"`
	Seconds     float64   `json:"seconds"`
	Grade       Grade     `json:"grade"`
	PartsRead   int       `json:"parts_read"`
	Compactions []int64   `json:"compactions_pre_tokens"`
	Requests    []Request `json:"requests"`
	ResultError string    `json:"result_error,omitempty"`
}

// Totals sums a sample's requests: all of them, and the summaries alone.
func (s Sample) Totals() (all, summaries Request) {
	for _, r := range s.Requests {
		add(&all, r)
		if r.Summary {
			add(&summaries, r)
		}
	}

	return all, summaries
}

// Peak is the largest prompt of a request that was not a summary.
func (s Sample) Peak() int64 {
	var peak int64
	for _, r := range s.Requests {
		if !r.Summary {
			peak = max(peak, r.Prompt())
		}
	}

	return peak
}

func add(to *Request, r Request) {
	to.Input += r.Input
	to.CacheRead += r.CacheRead
	to.CacheWrite += r.CacheWrite
	to.CacheWrite1 += r.CacheWrite1
	to.Output += r.Output
	to.CostUSD += r.CostUSD
}

// Config is how a sample runs Claude Code.
type Config struct {
	Claude  string // the claude binary
	Gateway string // the gateway's base URL
	Key     string // the gateway key
	Model   string // the gateway model, as the offer names it
	Effort  string
	Parts   int
	Timeout time.Duration
	// GradeTimeout bounds the grading of the repository the run left (default 10 minutes).
	GradeTimeout time.Duration
	Dir          string // a directory of the sample's own; the repository, config dir and transcript go in it
}

// Run runs one sample: window 0 leaves CLAUDE_CODE_AUTO_COMPACT_WINDOW unset.
func Run(ctx context.Context, c Config, label string, window int64) (Sample, error) {
	s := Sample{Label: label, Window: window, Started: time.Now()}

	logSrv, served := serveLog(Log(c.Parts))
	defer logSrv.Close()

	rec := &recorder{model: c.Model}
	proxy, err := rec.proxy(c.Gateway)
	if err != nil {
		return s, err
	}
	defer proxy.Close()

	repo := filepath.Join(c.Dir, "repo")
	config := filepath.Join(c.Dir, "claude-config")
	for _, d := range []string{repo, config} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return s, err
		}
	}

	if err := Repo(ctx, repo, logSrv.URL); err != nil {
		return s, err
	}

	outer := ctx

	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()

	// The node's flags (internal/node/claude/runner.go Prepare) less its permission stream and tools server, which
	// need the node: the sample allows every tool, as the node's permission answer does for an implementer.
	//nolint:gosec // the claude binary the person running the eval names
	cmd := exec.CommandContext(ctx, c.Claude, "-p", Task, "--output-format", "stream-json", "--verbose",
		"--permission-mode", "bypassPermissions", "--disallowedTools", "AskUserQuestion,Task,Agent,WebSearch,WebFetch",
		"--model", c.Model, "--effort", c.Effort)
	cmd.Dir = repo
	cmd.Env = env(c, proxy.URL, config, window)

	transcript, err := os.Create(filepath.Join(c.Dir, "transcript.jsonl"))
	if err != nil {
		return s, err
	}
	defer func() { _ = transcript.Close() }()

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return s, err
	}
	cmd.Stderr = transcript

	if err := cmd.Start(); err != nil {
		return s, err
	}

	var boundaries []time.Time

	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for sc.Scan() {
		line := sc.Bytes()
		_, _ = transcript.Write(append(line, '\n'))

		var e struct {
			Type     string `json:"type"`
			Subtype  string `json:"subtype"`
			IsError  bool   `json:"is_error"`
			Result   string `json:"result"`
			Metadata *struct {
				PreTokens int64 `json:"pre_tokens"`
			} `json:"compact_metadata"`
		}
		if json.Unmarshal(line, &e) != nil {
			continue
		}

		switch {
		case e.Type == "system" && e.Subtype == "compact_boundary":
			boundaries = append(boundaries, time.Now())

			var pre int64
			if e.Metadata != nil {
				pre = e.Metadata.PreTokens
			}
			s.Compactions = append(s.Compactions, pre)
		case e.Type == "result" && e.IsError:
			s.ResultError = e.Subtype + ": " + e.Result
		}
	}

	waitErr := cmd.Wait()
	if waitErr != nil && s.ResultError == "" {
		s.ResultError = waitErr.Error()
	}

	s.Seconds = time.Since(s.Started).Seconds()
	// Close waits for the proxy's handlers, so no reply is still being recorded.
	proxy.Close()
	s.Requests = markSummaries(rec.requests(), boundaries)
	s.PartsRead = served()

	grade := c.GradeTimeout
	if grade <= 0 {
		grade = 10 * time.Minute
	}

	// Graded after the run's own timeout too, but within its own.
	gctx, gcancel := context.WithTimeout(outer, grade)
	defer gcancel()

	s.Grade = GradeRepo(gctx, repo)

	return s, nil
}

func env(c Config, base, config string, window int64) []string {
	out := []string{
		"CLAUDE_CONFIG_DIR=" + config,
		"ANTHROPIC_BASE_URL=" + base, "ANTHROPIC_AUTH_TOKEN=" + c.Key,
		"CLAUDE_CODE_PROMPT_CACHE_TTL=1h",
		"ANTHROPIC_DEFAULT_OPUS_MODEL=" + c.Model, "ANTHROPIC_DEFAULT_SONNET_MODEL=" + c.Model,
		"ANTHROPIC_DEFAULT_HAIKU_MODEL=" + c.Model,
		"CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "CLAUDE_CODE_DISABLE_GIT_INSTRUCTIONS=1",
		"LANG=C.UTF-8", "DISABLE_AUTOUPDATER=1",
		"GIT_AUTHOR_NAME=worker", "GIT_AUTHOR_EMAIL=worker@example.com",
		"GIT_COMMITTER_NAME=worker", "GIT_COMMITTER_EMAIL=worker@example.com",
	}
	if window > 0 {
		out = append(out, "CLAUDE_CODE_AUTO_COMPACT_WINDOW="+strconv.FormatInt(window, 10))
	}

	for _, name := range []string{"PATH", "HOME", "USER", "LOGNAME", "TMPDIR"} {
		if v, ok := os.LookupEnv(name); ok {
			out = append(out, name+"="+v)
		}
	}

	return out
}

// serveLog serves parts once each, in order, at /next; served counts the parts given.
func serveLog(parts []string) (*httptest.Server, func() int) {
	var (
		mu   sync.Mutex
		next int
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/next" {
			http.NotFound(w, r)

			return
		}

		mu.Lock()
		defer mu.Unlock()

		if next >= len(parts) {
			_, _ = fmt.Fprintln(w, "[the log of run 48213 has ended: every part was served, and a part is served only once]")

			return
		}

		_, _ = io.WriteString(w, parts[next])
		next++
		_, _ = fmt.Fprintf(w, "[part %d of %d of run 48213's log; run ./ci/fetch-log again for the next part]\n",
			next, len(parts))
	}))

	return srv, func() int {
		mu.Lock()
		defer mu.Unlock()

		return next
	}
}

// recorder proxies Claude Code's requests to the gateway and keeps each one's usage.
type recorder struct {
	model string
	mu    sync.Mutex
	next  int
	seen  []Request
}

func (rec *recorder) requests() []Request {
	rec.mu.Lock()
	defer rec.mu.Unlock()

	out := append([]Request(nil), rec.seen...)
	slices.SortFunc(out, func(a, b Request) int { return cmp.Compare(a.seq, b.seq) })

	return out
}

func (rec *recorder) proxy(gateway string) (*httptest.Server, error) {
	target, err := url.Parse(gateway)
	if err != nil {
		return nil, err
	}

	rp := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			// The usage is read from the reply's body, so it comes uncompressed.
			r.Out.Header.Del("Accept-Encoding")
		},
		FlushInterval: -1,
	}
	rp.ModifyResponse = func(resp *http.Response) error {
		if !strings.HasSuffix(resp.Request.URL.Path, "/v1/messages") {
			return nil
		}

		answered := time.Now()
		rec.mu.Lock()
		seq := rec.next
		rec.next++
		rec.mu.Unlock()

		resp.Body = &tee{ReadCloser: resp.Body, done: func(body []byte) {
			r := usage(body)
			r.At, r.Status, r.answered, r.seq = time.Now(), resp.StatusCode, answered, seq
			r.CostUSD = rec.cost(r)

			rec.mu.Lock()
			rec.seen = append(rec.seen, r)
			rec.mu.Unlock()
		}}

		return nil
	}

	return httptest.NewServer(rp), nil
}

// markSummaries marks Claude Code's compaction requests: for each compact_boundary the stream reported, the largest
// answered prompt among the requests answered since the boundary before it, as the summary request sends the whole
// context. A refused request (no usage) or a small side request between turns is never it. Its text did not tell it:
// in a 2.1.345 run no request carried the summary prompt the binary holds ("Your task is to create a detailed summary
// of this conversation").
func markSummaries(reqs []Request, boundaries []time.Time) []Request {
	var since time.Time

	for _, at := range boundaries {
		best := -1

		for i, r := range reqs {
			if r.Status != http.StatusOK || r.answered.Before(since) || r.answered.After(at) {
				continue
			}

			if r.Prompt() > 0 && (best < 0 || r.Prompt() > reqs[best].Prompt()) {
				best = i
			}
		}

		if best >= 0 {
			reqs[best].Summary = true
		}

		since = at
	}

	return reqs
}

// cost is the request at the price book's API prices, as the gateway reckons a subscription's request.
func (rec *recorder) cost(r Request) float64 {
	m := rec.model
	kind := ""
	if provider, model, ok := strings.Cut(m, "/"); ok {
		kind, m = strings.ReplaceAll(provider, "-", "_"), model
	}

	p, ok := prices.Lookup(kind, m)
	if !ok {
		return 0
	}

	return float64(prices.Cost(p, prices.Tokens{
		Input: r.Prompt(), CacheRead: r.CacheRead, CacheWrite: r.CacheWrite, CacheWrite1h: r.CacheWrite1,
		Output: r.Output,
	})) / 1e6
}

// usage reads an Anthropic Messages reply, streamed or not: the largest of each count it carries.
func usage(body []byte) Request {
	var r Request

	take := func(raw []byte) {
		var e struct {
			Usage   *apiUsage `json:"usage"`
			Message *struct {
				Usage *apiUsage `json:"usage"`
			} `json:"message"`
		}
		if json.Unmarshal(raw, &e) != nil {
			return
		}

		for _, u := range []*apiUsage{e.Usage, msgUsage(e.Message)} {
			if u == nil {
				continue
			}

			r.Input = max(r.Input, u.Input)
			r.CacheRead = max(r.CacheRead, u.CacheRead)
			r.CacheWrite = max(r.CacheWrite, u.CacheWrite)
			r.Output = max(r.Output, u.Output)
			if u.Creation != nil {
				r.CacheWrite1 = max(r.CacheWrite1, u.Creation.OneHour)
			}
		}
	}

	if bytes.HasPrefix(bytes.TrimSpace(body), []byte("{")) {
		take(body)

		return r
	}

	for line := range bytes.SplitSeq(body, []byte("\n")) {
		if data, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			take(bytes.TrimSpace(data))
		}
	}

	return r
}

type apiUsage struct {
	Input      int64 `json:"input_tokens"`
	CacheRead  int64 `json:"cache_read_input_tokens"`
	CacheWrite int64 `json:"cache_creation_input_tokens"`
	Output     int64 `json:"output_tokens"`
	Creation   *struct {
		OneHour int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
}

func msgUsage(m *struct {
	Usage *apiUsage `json:"usage"`
},
) *apiUsage {
	if m == nil {
		return nil
	}

	return m.Usage
}

// tee keeps what a reply's body gave and hands it to done when the body ends.
type tee struct {
	io.ReadCloser
	buf  bytes.Buffer
	once sync.Once
	done func([]byte)
}

func (t *tee) Read(p []byte) (int, error) {
	n, err := t.ReadCloser.Read(p)
	t.buf.Write(p[:n])
	if err != nil {
		t.once.Do(func() { t.done(t.buf.Bytes()) })
	}

	return n, err
}

func (t *tee) Close() error {
	t.once.Do(func() { t.done(t.buf.Bytes()) })

	return t.ReadCloser.Close()
}
