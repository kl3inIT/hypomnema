// Package treg is the control plane's optional, opt-in client for treg.to
// (issue #2392, refs #781, #1537). Its rules for free calls (issue #3057): https://treg.to/calling.md.
//
// Design learned from:
//   - OpenMausBot docs/superpowers/plans/2026-10-08-x-research-tools.md:21-24:
//     base URL https://treg.to, X-Treg-Token header, X-Treg-Route-Max-Cost: 0.05
//     hard per-call spend ceiling, 30s timeout, redirect refusal, 2 MiB body cap.
//   - superdesigndev/treg docs/context/architecture/proxy-model.md:184-201:
//     scrubbing exact spellings of injected credentials from upstream answers
//     before returning to agents.
package treg

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
)

const (
	// DefaultBaseURL is treg.to's hosted registry base URL.
	DefaultBaseURL = "https://treg.to"
	// DefaultMaxCost is the default per-call USD spend ceiling (OpenMausBot: $0.05).
	DefaultMaxCost = 0.05
	// MaxCostCeiling is the hard upper bound any caller may request per call.
	MaxCostCeiling = 0.25
	// DefaultTimeout bounds one treg HTTP request (OpenMausBot: 30s).
	DefaultTimeout = 30 * time.Second
	// MaxBodyBytes caps a single treg response body (OpenMausBot: 2 MiB).
	MaxBodyBytes = 2 << 20
	// KeySecret is the vault's generic secret that holds the owner's treg API key.
	KeySecret = "treg-api-key" //nolint:gosec // The secret's name, not its value.
	// freeSuffix marks a call treg never charges for (superdesigndev/treg src/treg/call_variant.py).
	freeSuffix = ":free"
)

var (
	// ErrInvalid reports a rejected request parameter (never charged upstream).
	ErrInvalid = errors.New("invalid treg request")
	// ErrTeam reports that treg's answers do not say which team's balance to read.
	ErrTeam = errors.New("cannot tell which treg team")
)

// Secrets is the part of the vault the client reads the owner's key from.
type Secrets interface {
	// Get describes a secret without opening it.
	Get(ctx context.Context, name string) (vault.Secret, error)
	Open(ctx context.Context, name string) (vault.Opened, error)
}

// Config configures a Client. With no Token and no key in Secrets it is disabled (opt-in).
type Config struct {
	// Token is the key from the environment; set, it wins over the vault's.
	Token string
	// Secrets is the vault, read at each use so that a key added, changed or removed takes effect at once; nil: none.
	Secrets        Secrets
	BaseURL        string
	DefaultMaxCost float64
	MaxCostCeiling float64
	Timeout        time.Duration
	MaxBodyBytes   int64
	HTTPClient     *http.Client
	Logger         *slog.Logger
}

// Client calls treg.to with server-side X-Treg-Token injection and per-call spend caps.
type Client struct {
	token          string
	secrets        Secrets
	baseURL        string
	defaultMaxCost float64
	maxCostCeiling float64
	maxBodyBytes   int64
	httpClient     *http.Client
	logger         *slog.Logger
}

// Answer is the normalized response from a treg catalog, balance, or tool call.
type Answer struct {
	Status      int     `json:"status"`
	ContentType string  `json:"content_type,omitempty"`
	Body        string  `json:"body"`
	CostUSD     float64 `json:"cost_usd,omitempty"`
	ServedBy    string  `json:"served_by,omitempty"`
	RetryAfterS int     `json:"retry_after_s,omitempty"`
	// Note explains a free call that treg refused, or a free route that stopped before asking every provider.
	Note string `json:"note,omitempty"`
}

// CallRequest describes one `/call/<endpoint>` invocation, free when the id ends in `:free`.
type CallRequest struct {
	Endpoint string            `json:"endpoint"`
	Method   string            `json:"method,omitempty"`
	Query    map[string]string `json:"query,omitempty"`
	Body     json.RawMessage   `json:"body,omitempty"`
	MaxCost  float64           `json:"max_cost,omitempty"`
	Prefer   string            `json:"prefer,omitempty"`
	Exclude  string            `json:"exclude,omitempty"`
}

// New builds a Client.
func New(cfg Config) *Client {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		base = DefaultBaseURL
	}

	defMax := cfg.DefaultMaxCost
	if math.IsNaN(defMax) || math.IsInf(defMax, 0) || defMax <= 0 {
		defMax = DefaultMaxCost
	}

	ceiling := cfg.MaxCostCeiling
	if math.IsNaN(ceiling) || math.IsInf(ceiling, 0) || ceiling <= 0 {
		ceiling = MaxCostCeiling
	}

	if defMax > ceiling {
		defMax = ceiling
	}

	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}

	maxBody := cfg.MaxBodyBytes
	if maxBody <= 0 {
		maxBody = MaxBodyBytes
	}

	hc := cfg.HTTPClient
	if hc == nil {
		// net/http sends a GET again by itself when a reused HTTP/1.1 connection drops before the answer; a call
		// reaches treg once, so no connection is used twice.
		transport := http.DefaultTransport.(*http.Transport).Clone() //nolint:forcetypeassert // net/http's own.
		transport.DisableKeepAlives = true
		hc = &http.Client{
			Transport: transport,
			Timeout:   timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errors.New("treg redirects are refused")
			},
		}
	}

	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}

	return &Client{
		token:          strings.TrimSpace(cfg.Token),
		secrets:        cfg.Secrets,
		baseURL:        base,
		defaultMaxCost: defMax,
		maxCostCeiling: ceiling,
		maxBodyBytes:   maxBody,
		httpClient:     hc,
		logger:         logger,
	}
}

// Enabled reports whether there is a key to call treg with, from the vault secret's metadata alone: the key is not
// opened to list tools (as listening/keys.go hasKey).
func (c *Client) Enabled(ctx context.Context) bool {
	switch {
	case c == nil:
		return false
	case c.token != "":
		return true
	case c.secrets == nil:
		return false
	}

	info, err := c.secrets.Get(ctx, KeySecret)
	if err != nil {
		if !errors.Is(err, vault.ErrNotFound) {
			c.logger.WarnContext(ctx, "treg's key could not be looked up",
				slog.String("event", "treg.key_lookup_failed"), slog.String("error", err.Error()))
		}

		return false
	}

	return !info.KeyMissing && info.Kind == vault.KindGeneric
}

// key opens the key for one use; an error never carries it.
func (c *Client) key(ctx context.Context) (string, error) {
	notConfigured := fmt.Errorf("%w: treg is not configured", ErrInvalid)

	switch {
	case c == nil:
		return "", notConfigured
	case c.token != "":
		return c.token, nil
	case c.secrets == nil:
		return "", notConfigured
	}

	opened, err := c.secrets.Open(ctx, KeySecret)
	if errors.Is(err, vault.ErrNotFound) {
		return "", notConfigured
	}

	if err != nil {
		return "", fmt.Errorf("opening treg's key: %w", err)
	}

	key := strings.TrimSpace(opened.Payload[vault.KeyValue])
	if key == "" {
		return "", notConfigured
	}

	return key, nil
}

// SearchCatalog searches treg's endpoint catalog by task description (free, read-only); free keeps only the tools
// with free calls.
func (c *Client) SearchCatalog(ctx context.Context, query string, limit int, free bool) (Answer, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return Answer{}, fmt.Errorf("%w: query is required", ErrInvalid)
	}

	if limit <= 0 {
		limit = 10
	} else if limit > 50 {
		limit = 50
	}

	params := url.Values{"q": {q}, "limit": {strconv.Itoa(limit)}}
	if free {
		params.Set("free", "true")
	}

	return c.get(ctx, "/catalog/search?"+params.Encode())
}

// GetEndpoint returns parameters, pricing, and measured stats for one endpoint ID (free, read-only).
func (c *Client) GetEndpoint(ctx context.Context, endpointID string) (Answer, error) {
	id, err := validateEndpointID(endpointID)
	if err != nil {
		return Answer{}, err
	}

	return c.get(ctx, "/catalog/endpoints/"+url.PathEscape(id))
}

// Balance returns the prepaid credit left to the key's team (free, read-only), and nothing else treg says about it:
// its balance answer also carries the ledger and user ids.
func (c *Client) Balance(ctx context.Context) (Answer, error) {
	key, err := c.key(ctx)
	if err != nil {
		return Answer{}, err
	}

	ans, err := c.do(ctx, key, http.MethodGet, "/orgs", nil, nil)
	if err != nil || ans.Status >= 400 {
		return ans, err
	}

	var teams []struct {
		OrgID  int64 `json:"org_id"`
		Active bool  `json:"active"`
	}
	if json.Unmarshal([]byte(ans.Body), &teams) != nil || len(teams) == 0 {
		return Answer{}, fmt.Errorf("%w: treg listed no readable team for this key", ErrTeam)
	}

	team := teams[0].OrgID

	// treg's "active" is the key's own team (superdesigndev/treg src/treg/domain/governance/teams.py,
	// list_user_orgs).
	if len(teams) > 1 {
		marked := 0

		for _, t := range teams {
			if t.Active {
				team, marked = t.OrgID, marked+1
			}
		}

		if marked != 1 {
			return Answer{}, fmt.Errorf("%w: the key belongs to %d teams and treg marks %d of them active",
				ErrTeam, len(teams), marked)
		}
	}

	ans, err = c.do(ctx, key, http.MethodGet, "/orgs/"+strconv.FormatInt(team, 10)+"/balance", nil, nil)
	if err != nil || ans.Status >= 400 {
		return ans, err
	}

	var balance struct {
		Micro *int64 `json:"balance_micro"`
	}
	if json.Unmarshal([]byte(ans.Body), &balance) != nil || balance.Micro == nil {
		return Answer{}, errors.New("treg's balance answer holds no readable balance_micro")
	}

	ans.Body = `{"balance_usd":` + strconv.FormatFloat(float64(*balance.Micro)/1e6, 'f', -1, 64) + `}`

	return ans, nil
}

// Call invokes one treg endpoint under a hard X-Treg-Route-Max-Cost spend ceiling.
func (c *Client) Call(ctx context.Context, req CallRequest) (Answer, error) {
	id, err := validateEndpointID(req.Endpoint)
	if err != nil {
		return Answer{}, err
	}

	method := strings.ToUpper(strings.TrimSpace(req.Method))
	if method == "" {
		if len(bytes.TrimSpace(req.Body)) > 0 {
			method = http.MethodPost
		} else {
			method = http.MethodGet
		}
	}

	if method != http.MethodGet && method != http.MethodPost {
		return Answer{}, fmt.Errorf("%w: method must be GET or POST", ErrInvalid)
	}

	maxCost := req.MaxCost
	if math.IsNaN(maxCost) || math.IsInf(maxCost, 0) || maxCost < 0 {
		return Answer{}, fmt.Errorf("%w: max_cost must be a finite positive number", ErrInvalid)
	}

	if maxCost == 0 {
		maxCost = c.defaultMaxCost
	}

	if maxCost > c.maxCostCeiling {
		return Answer{}, fmt.Errorf("%w: max_cost %.4f exceeds ceiling %.4f", ErrInvalid, maxCost, c.maxCostCeiling)
	}

	target := "/call/" + url.PathEscape(id)
	if len(req.Query) > 0 {
		qv := url.Values{}
		for k, v := range req.Query {
			qv.Set(k, v)
		}

		target += "?" + qv.Encode()
	}

	headers := map[string]string{
		"X-Treg-Route-Max-Cost": strconv.FormatFloat(maxCost, 'f', -1, 64),
	}
	if p := strings.TrimSpace(req.Prefer); p != "" {
		headers["X-Treg-Route-Prefer"] = p
	}

	if ex := strings.TrimSpace(req.Exclude); ex != "" {
		headers["X-Treg-Route-Exclude"] = ex
	}

	var body []byte
	if method == http.MethodPost && len(bytes.TrimSpace(req.Body)) > 0 {
		body = req.Body
	}

	key, err := c.key(ctx)
	if err != nil {
		return Answer{}, err
	}

	started := time.Now()
	ans, err := c.do(ctx, key, method, target, body, headers)

	c.logger.InfoContext(ctx, "treg endpoint called",
		slog.String("event", "treg.call"),
		slog.String("endpoint", id),
		slog.String("method", method),
		slog.Int("status", ans.Status),
		slog.Float64("max_cost", maxCost),
		slog.Float64("cost_usd", ans.CostUSD),
		slog.String("served_by", ans.ServedBy),
		slog.Int64("duration_ms", time.Since(started).Milliseconds()),
		slog.Bool("ok", err == nil && ans.Status >= 200 && ans.Status < 300))

	return ans, err
}

func (c *Client) get(ctx context.Context, pathAndQuery string) (Answer, error) {
	key, err := c.key(ctx)
	if err != nil {
		return Answer{}, err
	}

	return c.do(ctx, key, http.MethodGet, pathAndQuery, nil, nil)
}

func (c *Client) do(
	ctx context.Context,
	key, method, pathAndQuery string,
	body []byte,
	extraHeaders map[string]string,
) (Answer, error) {
	var bodyReader io.Reader
	if len(body) > 0 {
		bodyReader = bytes.NewReader(body)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+pathAndQuery, bodyReader)
	if err != nil {
		return Answer{}, scrubError(err, key)
	}

	req.Header.Set("X-Treg-Token", key)
	req.Header.Set("Accept", "application/json")

	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}

	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return Answer{}, scrubError(err, key)
	}
	defer resp.Body.Close() //nolint:errcheck // Closing read response body.

	raw, err := io.ReadAll(io.LimitReader(resp.Body, c.maxBodyBytes+1))
	if err != nil {
		return Answer{}, scrubError(err, key)
	}

	if int64(len(raw)) > c.maxBodyBytes {
		return Answer{Status: resp.StatusCode}, fmt.Errorf("treg response exceeded %d bytes", c.maxBodyBytes)
	}

	// Scrub the injected key from what comes back (treg proxy-model.md:184-201), a success included: a relayed
	// endpoint may echo its request.
	raw = scrubToken(raw, key)

	ans := Answer{
		Status:      resp.StatusCode,
		ContentType: string(scrubToken([]byte(resp.Header.Get("Content-Type")), key)),
		Body:        string(raw),
	}

	if hdrCost := strings.TrimSpace(resp.Header.Get("X-Treg-Cost")); hdrCost != "" {
		if v, parseErr := strconv.ParseFloat(hdrCost, 64); parseErr == nil && !math.IsNaN(v) && !math.IsInf(v, 0) {
			ans.CostUSD = v
		}
	}

	extractMeta(raw, &ans)

	if resp.StatusCode == http.StatusTooManyRequests {
		if s, parseErr := strconv.Atoi(resp.Header.Get("Retry-After")); parseErr == nil && s > 0 {
			ans.RetryAfterS = s
		}

		if strings.HasSuffix(req.URL.Path, freeSuffix) {
			ans.Note = freeRefusal(resp.Header.Get("X-Treg-Error-Code"), raw)
		}
	}

	// Only a routed endpoint (`treg.<job>`) stops early; a relayed provider's copy of the header is not treg's word.
	if resp.StatusCode < 300 && strings.HasPrefix(req.URL.Path, "/call/treg.") &&
		strings.HasSuffix(req.URL.Path, freeSuffix) {
		freeRouteStop(resp.Header.Get("X-Treg-Route-Stopped"), raw, &ans)
	}

	return ans, nil
}

// What treg's refusals and route stops of a free call mean, as treg's MCP server words its guidance
// (superdesigndev/treg 091aae60 src/treg/mcp.py _free_stop_kind and _free_handoff_guidance).
const (
	paidGuard = " Nothing was charged. Say so; do not call an id without :free unless the task was asked for " +
		"knowing that it costs."
	toolUsedUp = "The free allowance of this tool is used up. Do not retry this :free id before it resets." + paidGuard
	teamUsedUp = "The free allowance is used up. Do not retry a priced tool's :free id before it resets; a tool " +
		"whose price is $0 still runs." + paidGuard
	onlyBusy = "Too many free calls at once, not a used-up allowance. Try this :free id again after retry_after_s."
)

func scopeNote(scope string) string {
	switch scope {
	case "endpoint":
		return toolUsedUp
	case "team":
		return teamUsedUp
	case "concurrency":
		return onlyBusy
	}

	return ""
}

// freeRefusal explains treg's own refusal of a free call (the body is superdesigndev/treg
// src/treg/application/call/sponsored.py admit). Anything else, a provider's 429 or an unknown scope, gets no note:
// treg's message is all there is to say.
func freeRefusal(code string, body []byte) string {
	var refusal struct {
		Detail struct {
			Scope string `json:"limit_scope"`
		} `json:"detail"`
	}
	if code != "sponsored_refused" || json.Unmarshal(body, &refusal) != nil {
		return ""
	}

	return scopeNote(refusal.Detail.Scope)
}

// freeRouteStop marks a free route's miss that did not ask every provider, which treg answers with 200
// (superdesigndev/treg src/treg/application/call/route.py _free_limit_stop).
func freeRouteStop(stopped string, body []byte, ans *Answer) {
	const partial = "The free route stopped before every provider was asked: this is not a full search and does " +
		"not mean there is no match. "

	switch stopped {
	case "free_call_max":
		ans.Note = partial + "The next provider costs more than a free call covers." + paidGuard
	case "free_call_limit":
		var miss struct {
			Treg struct {
				Scope      string `json:"limit_scope"`
				RetryAfter int    `json:"retry_after_s"`
			} `json:"_treg"`
		}
		// An unreadable body still leaves the header's word that the route stopped.
		if json.Unmarshal(body, &miss) != nil {
			miss.Treg.Scope, miss.Treg.RetryAfter = "", 0
		}

		ans.RetryAfterS = miss.Treg.RetryAfter

		why := scopeNote(miss.Treg.Scope)
		if why == "" {
			why = "A free call was refused; treg's message says why." + paidGuard
		}

		ans.Note = partial + why
	}
}

func validateEndpointID(raw string) (string, error) {
	id := strings.TrimSpace(raw)
	if id == "" || len(id) > 160 {
		return "", fmt.Errorf("%w: endpoint id must be 1..160 chars", ErrInvalid)
	}

	// ':' is taken only as the free variant's suffix; treg's paid route variants (`:pro`, `:flash`) are not offered.
	name := strings.TrimSuffix(id, freeSuffix)
	if name == "" {
		return "", fmt.Errorf("%w: invalid endpoint id %q", ErrInvalid, id)
	}

	for i := range len(name) {
		ch := name[i]
		ok := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') ||
			(ch >= '0' && ch <= '9') || ch == '.' || ch == '-' || ch == '_'
		if !ok {
			return "", fmt.Errorf("%w: invalid character in endpoint id %q", ErrInvalid, id)
		}
	}

	if strings.Contains(id, "..") {
		return "", fmt.Errorf("%w: endpoint id cannot contain '..'", ErrInvalid)
	}

	return id, nil
}

func scrubToken(body []byte, token string) []byte {
	if token == "" || len(body) == 0 {
		return body
	}

	out := bytes.ReplaceAll(body, []byte(token), []byte("[REDACTED]"))

	quoted, err := json.Marshal(token)
	if err != nil {
		quoted = nil
	}

	for _, spelled := range []string{url.QueryEscape(token), url.PathEscape(token), strings.Trim(string(quoted), `"`)} {
		if spelled != "" && spelled != token {
			out = bytes.ReplaceAll(out, []byte(spelled), []byte("[REDACTED]"))
		}
	}

	return out
}

// scrubbedError is a transport error whose text had the key taken out; errors.Is still sees its cause.
type scrubbedError struct {
	text  string
	cause error
}

func (e *scrubbedError) Error() string        { return e.text }
func (e *scrubbedError) Is(target error) bool { return errors.Is(e.cause, target) }

// A redirect's URL, which an error quotes, is the server's to choose.
func scrubError(err error, key string) error {
	return &scrubbedError{text: string(scrubToken([]byte(err.Error()), key)), cause: err}
}

func extractMeta(raw []byte, ans *Answer) {
	var env struct {
		Treg *struct {
			Cost     float64 `json:"cost"`
			ServedBy string  `json:"served_by"`
		} `json:"_treg"`
	}

	if json.Unmarshal(raw, &env) != nil || env.Treg == nil {
		return
	}

	if ans.CostUSD == 0 && env.Treg.Cost > 0 {
		ans.CostUSD = env.Treg.Cost
	}

	if env.Treg.ServedBy != "" {
		ans.ServedBy = env.Treg.ServedBy
	}
}
