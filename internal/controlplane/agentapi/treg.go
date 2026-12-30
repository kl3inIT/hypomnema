package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/kl3inIT/hypomnema/internal/controlplane/treg"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// Treg is the control plane's optional, opt-in treg.to client (issue #2392).
type Treg interface {
	Enabled(ctx context.Context) bool
	SearchCatalog(ctx context.Context, query string, limit int, free bool) (treg.Answer, error)
	GetEndpoint(ctx context.Context, endpointID string) (treg.Answer, error)
	Balance(ctx context.Context) (treg.Answer, error)
	Call(ctx context.Context, req treg.CallRequest) (treg.Answer, error)
}

// WithTreg enables the optional treg_* tools while the client has a key.
func (s *Server) WithTreg(t Treg) *Server {
	s.treg = t

	return s
}

var tregToolNames = []string{
	agenttool.ToolTregCatalog,
	agenttool.ToolTregBalance,
	agenttool.ToolTregCall,
}

func (s *Server) hasTregTools(ctx context.Context, a agent) bool {
	return s.treg != nil && a.hasAgentTools() && s.treg.Enabled(ctx)
}

func tregToolList() []agenttool.BrowserTool {
	return []agenttool.BrowserTool{
		{
			Name: agenttool.ToolTregCatalog,
			Description: "Search treg.to's endpoint catalog by task, or inspect one endpoint ID, for its parameters, " +
				"price per call, measured reliability and daily_free, the free calls left (free, read-only).",
			InputSchema: json.RawMessage(`{
				"type": "object",
				"properties": {
					"query": {"type": "string", "description": "Task description to search for (e.g. 'meta ad library', 'tiktok video search')."},
					"endpoint": {"type": "string", "description": "Exact endpoint ID to inspect (e.g. 'tikhub.x.search', or its ':free' form). Takes precedence over query."},
					"free": {"type": "boolean", "description": "Search only tools with free calls."},
					"limit": {"type": "integer", "description": "Max catalog results (default 10, max 50)."}
				}
			}`),
		},
		{
			Name:        agenttool.ToolTregBalance,
			Description: "Check the remaining prepaid treg.to credit (free, read-only). Free calls do not use it.",
			InputSchema: json.RawMessage(`{"type": "object", "properties": {}}`),
		},
		{
			Name: agenttool.ToolTregCall,
			Description: "Call a treg.to endpoint (e.g. Meta Ad Library, keyword volume, SERP, AI visibility, or " +
				"social fallback). Use `<id>:free` first: it costs nothing and never turns into a paid call. When the " +
				"free allowance is used up, say so. Call the paid id, without `:free`, only when the task was asked " +
				"for knowing that it costs; it runs under a hard per-call cost cap (default $0.05, ceiling $0.25). " +
				"Inspect the endpoint with treg_catalog first and request only the rows you need.",
			InputSchema: json.RawMessage(`{
				"type": "object",
				"required": ["endpoint"],
				"properties": {
					"endpoint": {"type": "string", "description": "Endpoint ID from treg_catalog; add ':free' for a free call."},
					"method": {"type": "string", "enum": ["GET", "POST"], "description": "HTTP method (defaults to POST when body is set, else GET)."},
					"query": {"type": "object", "additionalProperties": {"type": "string"}, "description": "Query parameters."},
					"body": {"description": "JSON request body for POST endpoints."},
					"max_cost": {"type": "number", "description": "Per-call USD cost cap (default 0.05, max 0.25)."},
					"prefer": {"type": "string", "description": "Optional preferred upstream provider."},
					"exclude": {"type": "string", "description": "Optional upstream provider to exclude."}
				}
			}`),
		},
	}
}

func (s *Server) tregCall(w http.ResponseWriter, r *http.Request, a agent, call agenttool.BrowserCall) {
	var (
		ans treg.Answer
		err error
	)

	switch call.Tool {
	case agenttool.ToolTregCatalog:
		var in struct {
			Query    string `json:"query"`
			Endpoint string `json:"endpoint"`
			Limit    int    `json:"limit"`
			Free     bool   `json:"free"`
		}

		dec := json.NewDecoder(strings.NewReader(string(orEmpty(call.Arguments))))
		dec.DisallowUnknownFields()

		if decErr := dec.Decode(&in); decErr != nil {
			answerTool(w, "treg_catalog takes {query, endpoint, limit, free}: "+decErr.Error(), true)

			return
		}

		if strings.TrimSpace(in.Endpoint) != "" {
			ans, err = s.treg.GetEndpoint(r.Context(), in.Endpoint)
		} else {
			ans, err = s.treg.SearchCatalog(r.Context(), in.Query, in.Limit, in.Free)
		}
	case agenttool.ToolTregBalance:
		ans, err = s.treg.Balance(r.Context())
	case agenttool.ToolTregCall:
		var req treg.CallRequest

		dec := json.NewDecoder(strings.NewReader(string(orEmpty(call.Arguments))))
		dec.DisallowUnknownFields()

		if decErr := dec.Decode(&req); decErr != nil {
			answerTool(w, "treg_call takes {endpoint, method, query, body, max_cost, prefer, exclude}: "+decErr.Error(), true)

			return
		}

		ans, err = s.treg.Call(r.Context(), req)
	default:
		refuse(w, http.StatusNotFound, "this agent has no tool "+call.Tool)

		return
	}

	s.logger.InfoContext(r.Context(), "an agent used treg",
		slog.String("event", "agentapi.treg_call"),
		slog.String("agent", a.name),
		slog.String("tool", call.Tool),
		slog.Int("status", ans.Status),
		slog.Float64("cost_usd", ans.CostUSD))

	switch {
	case err == nil:
	case errors.Is(err, treg.ErrInvalid), errors.Is(err, treg.ErrTeam), errors.Is(err, context.DeadlineExceeded):
		answerTool(w, err.Error(), true)

		return
	default:
		s.fail(w, r, err)

		return
	}

	raw, err := json.Marshal(ans)
	if err != nil {
		s.fail(w, r, err)

		return
	}

	answerTool(w, string(raw), ans.Status >= 400)
}
