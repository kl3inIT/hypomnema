package clientcli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi/openapi"
)

// The pages of remote MCP servers the web's menu offers (issue #3081), from the terminal, which cannot draw one: what
// opening it answered, and the tools its page may call.

func mcpAppsList(ctx context.Context, e *env, fs *flag.FlagSet) error {
	resp, err := e.api.ListMCPAppEntriesWithResponse(ctx)
	if err != nil {
		return fmt.Errorf("listing apps: %w", err)
	}

	if resp.JSON200 == nil {
		return apiError("listing apps", resp.StatusCode(), resp.JSONDefault)
	}

	return e.print(fs, resp.JSON200, func() {
		if len(resp.JSON200.Data) == 0 {
			e.printf("no MCP server offers a page\n")
		}

		for _, a := range resp.JSON200.Data {
			e.printf("%s  %s  %s\n", a.Server, a.Tool, a.Title)
		}

		for _, u := range resp.JSON200.Unread {
			e.printf("mcp:%s could not be read: %s\n", u.Server, u.Error)
		}
	})
}

func mcpAppsOpen(ctx context.Context, e *env, fs *flag.FlagSet) error {
	server, tool := fs.Arg(0), fs.Arg(1)

	var opened *openapi.MCPAppOpened

	if boolean(fs, "kept") {
		resp, err := e.api.GetMCPAppViewWithResponse(ctx, &openapi.GetMCPAppViewParams{Server: server, Tool: tool})
		if err != nil {
			return fmt.Errorf("reading app %s of %s: %w", tool, server, err)
		}

		if resp.JSON200 == nil {
			return apiError("reading app "+tool, resp.StatusCode(), resp.JSONDefault)
		}

		opened = resp.JSON200
	} else {
		resp, err := e.api.OpenMCPAppViewWithResponse(ctx, openapi.MCPAppEntryName{Server: server, Tool: tool})
		if err != nil {
			return fmt.Errorf("opening app %s of %s: %w", tool, server, err)
		}

		if resp.JSON200 == nil {
			return apiError("opening app "+tool, resp.StatusCode(), resp.JSONDefault)
		}

		opened = resp.JSON200
	}

	if opened.Error != nil {
		return errors.New(*opened.Error)
	}

	return e.print(fs, opened, func() {
		if opened.View == nil {
			e.printf("not opened yet\n")

			return
		}

		result, _ := json.Marshal(opened.View.ToolResult) //nolint:errchkjson // decoded JSON always encodes
		e.printf("%s  %s\n%s\n", opened.View.Id, opened.View.Title, result)
	})
}

func mcpAppsCall(ctx context.Context, e *env, fs *flag.FlagSet) error {
	body := openapi.MCPAppToolCall{Name: fs.Arg(1)}

	if raw := str(fs, "arguments"); raw != "" {
		var arguments map[string]any
		if err := json.Unmarshal([]byte(raw), &arguments); err != nil {
			return fmt.Errorf("--arguments is not a JSON object: %w", err)
		}

		body.Arguments = &arguments
	}

	resp, err := e.api.CallMCPAppViewToolWithResponse(ctx, fs.Arg(0), body)
	if err != nil {
		return fmt.Errorf("calling %s: %w", body.Name, err)
	}

	if resp.JSON200 == nil {
		return apiError("calling "+body.Name, resp.StatusCode(), resp.JSONDefault)
	}

	if resp.JSON200.Error != nil {
		return errors.New(*resp.JSON200.Error)
	}

	return e.print(fs, resp.JSON200, func() {
		result, _ := json.Marshal(resp.JSON200.Result) //nolint:errchkjson // decoded JSON always encodes
		e.printf("%s\n", result)
	})
}

func mcpAppCommands() []command {
	return []command{
		{
			name: "mcp-apps", summary: "the pages your MCP servers offer in the web client's menu (owner)",
			flags: jsonFlag, run: mcpAppsList,
		},
		{
			name: "mcp-apps open", args: "<server> <tool>", min: 2, max: 2,
			summary: "open a page as the menu does: its tool is called with {} (owner)",
			flags: func(fs *flag.FlagSet) {
				fs.Bool("kept", false, "show what it was last opened with, without calling the tool")
				jsonFlag(fs)
			},
			run: mcpAppsOpen,
		},
		{
			name: "mcp-apps call", args: "<view_id> <tool>", min: 2, max: 2,
			summary: "run a tool of an opened page's server that the page may run (owner)",
			flags: func(fs *flag.FlagSet) {
				fs.String("arguments", "", "the tool's arguments, a JSON object")
				jsonFlag(fs)
			},
			run: mcpAppsCall,
		},
	}
}
