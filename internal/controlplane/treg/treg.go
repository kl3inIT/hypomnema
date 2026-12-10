// Package treg is the control plane's optional, opt-in client for treg.to
// (issue #2392, refs #781, #1537).
//
// Design learned from:
//   - OpenMausBot docs/superpowers/plans/2026-10-08-x-research-tools.md:21-24:
//     base URL https://treg.to, X-Treg-Token header, X-Treg-Route-Max-Cost: 0.05
//     hard per-call spend ceiling, 30s timeout, redirect refusal, 2 MiB body cap.
//   - superdesigndev/treg docs/context/architecture/proxy-model.md:184-201:
//     scrubbing exact spellings of injected credentials from upstream 4xx/5xx
//     error bodies before returning to agents.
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
)

// ErrInvalid reports a rejected request parameter (never charged upstream).
var ErrInvalid = errors.New("invalid treg request")

// Config configures a Client. Empty Token leaves the client disabled (opt-in).
type Config struct {
	Token          string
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
}

// CallRequest describes one paid `/call/<endpoint>` invocation.
type CallRequest struct {
	Endpoint string            `json:"endpoint"`
	Method   string            `json:"method,omitempty"`
	Query    map[string]string `json:"query,omitempty"`
	Body     json.RawMessage   `json:"body,omitempty"`
	MaxCost  float64           `json:"max_cost,omitempty"`
	Prefer   string            `json:"prefer,omitempty"`
	Exclude  string            `json:"exclude,omitempty"`
}

// New builds a Client. A blank Token yields a disabled client (Enabled() == false).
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
		hc = &http.Client{
			Timeout: timeout,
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
		baseURL:        base,
		defaultMaxCost: defMax,
		maxCostCeiling: ceiling,
		maxBodyBytes:   maxBody,
		httpClient:     hc,
		logger:         logger,
	}
}

// Enabled reports whether a treg token is configured.
func (c *Client) Enabled() bool { return c != nil && c.token != "" }

// SearchCatalog searches treg's endpoint catalog by task description (free, read-only).
func (c *Client) SearchCatalog(ctx context.Context, query string, limit int) (Answer, error) {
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

	return c.do(ctx, http.MethodGet, "/catalog/search?"+params.Encode(), nil, nil)
}

// GetEndpoint returns parameters, pricing, and measured stats for one endpoint ID (free, read-only).
func (c *Client) GetEndpoint(ctx context.Context, endpointID string) (Answer, error) {
	id, err := validateEndpointID(endpointID)
	if err != nil {
		return Answer{}, err
	}

	return c.do(ctx, http.MethodGet, "/catalog/endpoints/"+url.PathEscape(id), nil, nil)
}

// Balance returns the team's remaining prepaid treg balance (free, read-only).
func (c *Client) Balance(ctx context.Context) (Answer, error) {
	return c.do(ctx, http.MethodGet, "/balance", nil, nil)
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

	started := time.Now()
	ans, err := c.do(ctx, method, target, body, headers)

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

func (c *Client) do(
	ctx context.Context,
	method, pathAndQuery string,
	body []byte,
	extraHeaders map[string]string,
) (Answer, error) {
	if !c.Enabled() {
		return Answer{}, fmt.Errorf("%w: treg is not configured", ErrInvalid)
	}

	var bodyReader io.Reader
	if len(body) > 0 {
		bodyReader = bytes.NewReader(body)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+pathAndQuery, bodyReader)
	if err != nil {
		return Answer{}, err
	}

	req.Header.Set("X-Treg-Token", c.token)
	req.Header.Set("Accept", "application/json")

	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}

	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return Answer{}, err
	}
	defer resp.Body.Close() //nolint:errcheck // Closing read response body.

	raw, err := io.ReadAll(io.LimitReader(resp.Body, c.maxBodyBytes+1))
	if err != nil {
		return Answer{}, err
	}

	if int64(len(raw)) > c.maxBodyBytes {
		return Answer{Status: resp.StatusCode}, fmt.Errorf("treg response exceeded %d bytes", c.maxBodyBytes)
	}

	// Scrub injected token from upstream error bodies (treg proxy-model.md:184-201).
	if resp.StatusCode >= 400 {
		raw = scrubToken(raw, c.token)
	}

	ans := Answer{
		Status:      resp.StatusCode,
		ContentType: resp.Header.Get("Content-Type"),
		Body:        string(raw),
	}

	if hdrCost := strings.TrimSpace(resp.Header.Get("X-Treg-Cost")); hdrCost != "" {
		if v, parseErr := strconv.ParseFloat(hdrCost, 64); parseErr == nil && !math.IsNaN(v) && !math.IsInf(v, 0) {
			ans.CostUSD = v
		}
	}

	extractMeta(raw, &ans)

	return ans, nil
}

func validateEndpointID(raw string) (string, error) {
	id := strings.TrimSpace(raw)
	if id == "" || len(id) > 160 {
		return "", fmt.Errorf("%w: endpoint id must be 1..160 chars", ErrInvalid)
	}

	for i := range len(id) {
		ch := id[i]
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
	if esc := url.QueryEscape(token); esc != token {
		out = bytes.ReplaceAll(out, []byte(esc), []byte("[REDACTED]"))
	}

	return out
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
