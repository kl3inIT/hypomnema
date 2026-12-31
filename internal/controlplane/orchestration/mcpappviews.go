package orchestration

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration/internal/store"
)

// MCPAppViewIDPrefix starts the id of every page the owner opened.
const MCPAppViewIDPrefix = "apv"

// MCPAppView is the page of a remote MCP server's tool the owner opened from the menu (issue #3081), kept with the
// tool's result. It is of no chat, Bot or message: its calls are the owner's. An MCPApp is what a Bot's call showed in
// its chat.
type MCPAppView struct {
	ID string
	// Label is the server's Connection, mcp:<Label>, Address where it was when the page was opened, and Tool the
	// tool's own name.
	Label   string
	Address string
	Tool    string
	Title   string

	ResourceURI string
	HTML        string
	// CSP is the origins the page declared, as JSON (the integration's mcpclient.AppCSP).
	CSP           json.RawMessage
	PrefersBorder *bool
	// ToolResult is the tool's result, an MCP CallToolResult.
	ToolResult json.RawMessage
	OpenedAt   time.Time
}

// KeepMCPAppView keeps the page an entry was opened with in place of the one before, and returns it with its id. One
// whose Connection was removed or moved to another address meanwhile is refused.
func (s *Service) KeepMCPAppView(ctx context.Context, v MCPAppView) (MCPAppView, error) {
	if !strings.HasPrefix(v.ResourceURI, "ui://") {
		return MCPAppView{}, fmt.Errorf("%w: an app's page is at a ui:// address", ErrInvalid)
	}

	if len(v.HTML)+len(v.ToolResult) > MaxMCPAppBytes {
		return MCPAppView{}, fmt.Errorf("%w: an app keeps at most %d bytes", ErrInvalid, MaxMCPAppBytes)
	}

	if !json.Valid(v.CSP) || !json.Valid(v.ToolResult) {
		return MCPAppView{}, fmt.Errorf("%w: an app's data is not JSON", ErrInvalid)
	}

	var border sql.NullInt64
	if v.PrefersBorder != nil {
		border = sql.NullInt64{Int64: boolInt(*v.PrefersBorder), Valid: true}
	}

	var out MCPAppView

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		conn, err := q.GetConnection(ctx, store.GetConnectionParams{Integration: MCPIntegration, Label: v.Label})
		if err != nil {
			return notFound(err, "connection", Use(MCPIntegration, v.Label))
		}

		if conn.Address.String != v.Address {
			return fmt.Errorf("%w: %s was moved to another address", ErrConflict, Use(MCPIntegration, v.Label))
		}

		row, err := q.PutMCPAppView(ctx, store.PutMCPAppViewParams{
			ID: s.newID(MCPAppViewIDPrefix), Label: v.Label, Tool: v.Tool, Address: v.Address,
			Title: clipAppTitle(v.Title), ResourceUri: v.ResourceURI, Html: v.HTML, Csp: string(v.CSP),
			PrefersBorder: border, ToolResult: string(v.ToolResult), Now: now,
		})
		out = mcpAppViewFromRow(row)

		return err
	})
	if err != nil {
		return MCPAppView{}, fmt.Errorf("keeping an opened app: %w", err)
	}

	return out, nil
}

// GetMCPAppView returns a page the owner opened, by its id.
func (s *Service) GetMCPAppView(ctx context.Context, id string) (MCPAppView, error) {
	row, err := s.read().GetMCPAppView(ctx, id)
	if err != nil {
		return MCPAppView{}, notFound(err, "opened app", id)
	}

	return mcpAppViewFromRow(row), nil
}

// MCPAppViewOf returns the page kept of an entry; ok is false when the owner has not opened it.
func (s *Service) MCPAppViewOf(ctx context.Context, label, tool string) (view MCPAppView, ok bool, err error) {
	row, err := s.read().MCPAppViewOf(ctx, store.MCPAppViewOfParams{Label: label, Tool: tool})
	if errors.Is(err, sql.ErrNoRows) {
		return MCPAppView{}, false, nil
	}

	if err != nil {
		return MCPAppView{}, false, fmt.Errorf("reading the opened app %s of %s: %w", tool, label, err)
	}

	return mcpAppViewFromRow(row), true, nil
}

func mcpAppViewFromRow(r store.McpAppView) MCPAppView {
	out := MCPAppView{
		ID: r.ID, Label: r.Label, Address: r.Address, Tool: r.Tool, Title: r.Title, ResourceURI: r.ResourceUri,
		HTML: r.Html, CSP: json.RawMessage(r.Csp), ToolResult: json.RawMessage(r.ToolResult), OpenedAt: millis(r.OpenedAt),
	}

	if r.PrefersBorder.Valid {
		b := r.PrefersBorder.Int64 == 1
		out.PrefersBorder = &b
	}

	return out
}
