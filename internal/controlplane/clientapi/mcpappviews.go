package clientapi

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
)

// The pages of remote MCP servers the owner opens from the menu (issue #3081), run by agentapi (mcpappviews.go there).
// Their frames load as a chat's apps do (mcpAppFrame), with the same policy.

var errNoMCPApps = fmt.Errorf("%w: this control plane runs no app's tools", orchestration.ErrUnavailable)

// ListMCPAppEntries lists what the menu offers.
func (s *Server) ListMCPAppEntries(ctx context.Context, _ openapi.ListMCPAppEntriesRequestObject,
) (openapi.ListMCPAppEntriesResponseObject, error) {
	out := openapi.MCPAppEntryList{Data: []openapi.MCPAppEntry{}}
	out.Unread = []struct {
		Error  string `json:"error"`
		Server string `json:"server"`
	}{}

	if s.mcpApps == nil {
		return openapi.ListMCPAppEntries200JSONResponse(out), nil
	}

	entries, unread, err := s.mcpApps.MCPAppEntries(ctx)
	if err != nil {
		return nil, err
	}

	for _, e := range entries {
		out.Data = append(out.Data, openapi.MCPAppEntry{Server: e.Label, Tool: e.Tool, Title: e.Title})
	}

	for _, label := range slices.Sorted(maps.Keys(unread)) {
		out.Unread = append(out.Unread, struct {
			Error  string `json:"error"`
			Server string `json:"server"`
		}{Error: unread[label], Server: label})
	}

	return openapi.ListMCPAppEntries200JSONResponse(out), nil
}

// GetMCPAppView returns what an entry was last opened with.
func (s *Server) GetMCPAppView(ctx context.Context, req openapi.GetMCPAppViewRequestObject,
) (openapi.GetMCPAppViewResponseObject, error) {
	if s.mcpApps == nil {
		return nil, errNoMCPApps
	}

	view, ok, err := s.mcpApps.KeptMCPAppView(ctx, req.Params.Server, req.Params.Tool)
	if err != nil {
		return nil, err
	}

	if !ok {
		return openapi.GetMCPAppView200JSONResponse{}, nil
	}

	out, err := s.toMCPAppView(view)

	return openapi.GetMCPAppView200JSONResponse{View: out}, err
}

// OpenMCPAppView opens an entry on the owner's click.
func (s *Server) OpenMCPAppView(ctx context.Context, req openapi.OpenMCPAppViewRequestObject,
) (openapi.OpenMCPAppViewResponseObject, error) {
	if s.mcpApps == nil {
		return nil, errNoMCPApps
	}

	view, refusal, err := s.mcpApps.OpenMCPApp(ctx, req.Body.Server, req.Body.Tool)
	if err != nil {
		return nil, err
	}

	if refusal != nil {
		return openapi.OpenMCPAppView200JSONResponse{Error: &refusal.Message, Waiting: &refusal.Waiting}, nil
	}

	out, err := s.toMCPAppView(view)

	return openapi.OpenMCPAppView200JSONResponse{View: out}, err
}

// CallMCPAppViewTool runs a tool for a page the owner opened. Its server is the page's own, as kept.
func (s *Server) CallMCPAppViewTool(ctx context.Context, req openapi.CallMCPAppViewToolRequestObject,
) (openapi.CallMCPAppViewToolResponseObject, error) {
	if s.mcpApps == nil {
		return nil, errNoMCPApps
	}

	view, err := s.svc.GetMCPAppView(ctx, req.McpAppViewId)
	if err != nil {
		return nil, err
	}

	arguments, err := appArguments(req.Body.Arguments)
	if err != nil {
		return nil, err
	}

	result, refusal, err := s.mcpApps.CallMCPAppView(ctx, view, req.Body.Name, arguments)
	if err != nil {
		return nil, err
	}

	if refusal != nil {
		return openapi.CallMCPAppViewTool200JSONResponse{Error: &refusal.Message}, nil
	}

	var out map[string]any
	if err := json.Unmarshal(result, &out); err != nil {
		return nil, fmt.Errorf("reading the tool's result: %w", err)
	}

	return openapi.CallMCPAppViewTool200JSONResponse{Result: &out}, nil
}

// toMCPAppView is a page with a fresh address for its frame.
func (s *Server) toMCPAppView(v orchestration.MCPAppView) (*openapi.MCPAppView, error) {
	token, err := s.frames.addView(v.ID, s.now())
	if err != nil {
		return nil, err
	}

	out := openapi.MCPAppView{
		Id: v.ID, Server: v.Label, Tool: v.Tool, Title: v.Title, ResourceUri: v.ResourceURI,
		FrameUrl: mcpAppFramesPath + token, PrefersBorder: v.PrefersBorder, Csp: toAppCSP(v.CSP),
		ToolInput: map[string]any{}, ToolResult: map[string]any{}, OpenedAt: v.OpenedAt,
	}
	_ = json.Unmarshal(v.ToolResult, &out.ToolResult)

	return &out, nil
}
