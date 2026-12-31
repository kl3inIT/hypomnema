package agentapi

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kl3inIT/hypomnema/internal/controlplane/integration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/serviceproxy"
)

// A page opened from the menu (issue #3081). A remote MCP server's tool that declares a "global" entrypoint is offered
// in the owner's menu; on his click the control plane calls it with {} and keeps the page with the result. This is the
// DRAFT of MCP Apps (mcpclient.EntryTitle), and OpenClaw's launch
// (src/gateway/server-methods/mcp-app-extensions.ts:115-181,296-353 at 7e0abb30): find the tool among those the caller
// may use, require the entrypoint it declares, approve the call, call, and only then read the page.
//
// Here no agent takes part. The calls, the opening one and the page's own, are the owner's: they reach the one server
// the page is of, at the address it was opened at, and are decided as an agent's are, by the owner's answer for each
// tool and on his card when it asks. Such a card is of no chat (its asked_by is "owner"); it shows beside the page and
// in the Inbox.

// ErrNoEntry is an entry that is not there: its server or its tool is gone, or the tool declares no entrypoint now.
var ErrNoEntry = fmt.Errorf("%w: no such page is offered", orchestration.ErrNotFound)

// entriesWithin bounds how long a server that does not answer holds back the menu's other entries.
const entriesWithin = 10 * time.Second

// MCPAppEntry is a page the owner's menu offers.
type MCPAppEntry struct {
	Label string
	Tool  string
	Title string
}

// MCPAppEntries are the entries of every server connected, by server and title, and what each server that could not be
// asked said, by its label. Reading them calls no tool. An entry whose tool the owner set to never is left out: a host
// must not offer one it would not let him call (draft, "Host behavior").
func (s *Server) MCPAppEntries(ctx context.Context) ([]MCPAppEntry, map[string]string, error) {
	unread := map[string]string{}

	if s.remote == nil {
		return nil, unread, nil
	}

	servers, err := s.store.ConnectionsOf(ctx, integration.MCPID)
	if err != nil {
		return nil, nil, err
	}

	// The limit is the servers' alone: what the owner set is read without it, or one slow server would fail them all.
	listCtx, cancel := context.WithTimeout(ctx, entriesWithin)
	defer cancel()

	var (
		mu     sync.Mutex
		wg     sync.WaitGroup
		out    []MCPAppEntry
		failed error
	)

	for _, server := range servers {
		wg.Go(func() {
			tools, listErr := s.remote.MCPTools(listCtx, server.Label)
			set, setErr := s.store.ActionPolicies(ctx, integration.MCPID, server.Label)

			mu.Lock()
			defer mu.Unlock()

			if setErr != nil {
				failed = setErr
			}

			if listErr != nil {
				unread[server.Label] = s.mask.String(listErr.Error())
			}

			for _, t := range tools {
				if t.Entry != "" && set[t.Tool] != orchestration.PolicyNever {
					out = append(out, MCPAppEntry{Label: server.Label, Tool: t.Tool, Title: s.mask.String(t.Entry)})
				}
			}
		})
	}

	wg.Wait()

	slices.SortFunc(out, func(a, b MCPAppEntry) int {
		return cmp.Or(strings.Compare(a.Label, b.Label), strings.Compare(a.Title, b.Title),
			strings.Compare(a.Tool, b.Tool))
	})

	return out, unread, failed
}

// MCPAppRefusal is why a call of the owner's did not give a result, said to him.
type MCPAppRefusal struct {
	// Waiting says that the call waits for his approval and has not run.
	Waiting bool
	Message string
}

// OpenMCPApp opens an entry on the owner's click: its tool is called with {}, its page read, and both kept in place of
// what the entry was last opened with. An opening that was refused or failed keeps nothing.
func (s *Server) OpenMCPApp(ctx context.Context, label, name string,
) (orchestration.MCPAppView, *MCPAppRefusal, error) {
	none := orchestration.MCPAppView{}

	if s.remote == nil {
		return none, nil, fmt.Errorf("%w: no MCP server is wired", orchestration.ErrUnavailable)
	}

	conn, err := s.store.ConnectionOf(ctx, integration.MCPID, label)
	if err != nil {
		return none, nil, err
	}

	// The tool's visibility does not apply to the opening call (draft, "Host behavior").
	wanted := func(t integration.MCPTool) bool { return t.Tool == name && t.Entry != "" }
	a := ownerIn(label, conn.Address)

	tool, ok, err := s.mcpToolOf(ctx, a, label, wanted)
	if err != nil {
		return none, s.unreached(label, err), nil
	}

	if !ok {
		return none, nil, ErrNoEntry
	}

	res, failure, err := s.runMCP(ctx, a, nil, label, tool, wanted, []byte(`{}`))
	if refusal := toldOwner(label, tool.Tool, err); refusal != nil {
		return none, refusal, nil
	}

	switch {
	case errors.Is(err, ErrNoAppTool):
		return none, nil, ErrNoEntry
	case err != nil:
		return none, nil, err
	case failure != "":
		return none, s.failed(label, tool.Tool, failure), nil
	case res.IsError:
		return none, s.failed(label, tool.Tool, saidIn(res)), nil
	}

	readCtx, cancel := context.WithTimeout(ctx, mcpAppReadTimeout)
	defer cancel()

	page, err := s.remote.ReadMCPApp(readCtx, label, tool.App)
	if err != nil {
		return none, &MCPAppRefusal{Message: s.mask.String("its page could not be shown: " + err.Error())}, nil
	}

	csp, _ := json.Marshal(page.CSP) //nolint:errchkjson // lists of strings always encode
	result, err := json.Marshal(res) //nolint:musttag // the SDK's type, with its own JSON names
	if err != nil {
		return none, nil, err
	}

	view, err := s.store.KeepMCPAppView(ctx, orchestration.MCPAppView{
		Label: label, Address: conn.Address, Tool: tool.Tool, Title: s.mask.String(tool.Entry), ResourceURI: tool.App,
		HTML: s.mask.String(page.HTML), CSP: csp, PrefersBorder: page.PrefersBorder, ToolResult: s.mask.JSON(result),
	})
	if err != nil {
		return none, nil, err
	}

	s.logger.InfoContext(ctx, "the owner opened an MCP server's app", slog.String("event", "agentapi.mcp_app_opened"),
		slog.String("connection", orchestration.Use(integration.MCPID, label)), slog.String("tool", tool.Tool),
		slog.String("view", view.ID), slog.String("csp", string(csp)))

	return view, nil, nil
}

// KeptMCPAppView is what an entry was last opened with, for a reload, which calls nothing; ok is false when there is
// none to show. It is shown only while the owner could still open it (draft, "Host behavior"): not of a server that was
// moved, nor of an entry its server no longer declares or he set to never. A server that is off hides nothing.
func (s *Server) KeptMCPAppView(ctx context.Context, label, name string) (orchestration.MCPAppView, bool, error) {
	view, ok, err := s.store.MCPAppViewOf(ctx, label, name)
	if err != nil || !ok || s.remote == nil {
		return orchestration.MCPAppView{}, false, err
	}

	conn, err := s.store.ConnectionOf(ctx, integration.MCPID, label)
	if errors.Is(err, orchestration.ErrNotFound) || err == nil && conn.Address != view.Address {
		return orchestration.MCPAppView{}, false, nil
	}

	if err != nil {
		return orchestration.MCPAppView{}, false, err
	}

	set, err := s.store.ActionPolicies(ctx, integration.MCPID, label)
	if err != nil {
		return orchestration.MCPAppView{}, false, err
	}

	if set[name] == orchestration.PolicyNever {
		return orchestration.MCPAppView{}, false, nil
	}

	tools, err := s.remote.MCPTools(ctx, label)
	if err != nil {
		return view, true, nil //nolint:nilerr // The server is off; its page's own calls will say so.
	}

	declared := slices.ContainsFunc(tools, func(t integration.MCPTool) bool { return t.Tool == name && t.Entry != "" })

	return view, declared, nil
}

// CallMCPAppView runs a tool for a page the owner opened, as the owner: a tool of the page's own server that the
// server lets a page call, decided by his answer for it. The page chooses the tool and its arguments and nothing else.
func (s *Server) CallMCPAppView(ctx context.Context, view orchestration.MCPAppView, name string,
	arguments json.RawMessage,
) (json.RawMessage, *MCPAppRefusal, error) {
	if s.remote == nil {
		return nil, nil, fmt.Errorf("%w: no MCP server is wired", orchestration.ErrUnavailable)
	}

	if _, err := s.remote.MCPTools(ctx, view.Label); err != nil {
		if errors.Is(err, orchestration.ErrNotFound) {
			return nil, nil, err
		}

		return nil, s.unreached(view.Label, err), nil
	}

	result, failure, err := s.callAppTool(ctx, ownerIn(view.Label, view.Address), view.Label, name, arguments)
	if refusal := toldOwner(view.Label, name, err); refusal != nil {
		return nil, refusal, nil
	}

	if err != nil {
		return nil, nil, err
	}

	if failure != "" {
		return nil, s.failed(view.Label, name, failure), nil
	}

	return result, nil, nil
}

// ownerIn is the owner in a page of one server: his calls reach that server and no other, and it only while it is at
// the address the page came from. Both are read again once an approval was waited for (runMCP).
func ownerIn(label, address string) agent {
	return agent{
		name: "the owner in an app of " + orchestration.Use(integration.MCPID, label), owner: true, viewOf: address,
		may: func(c orchestration.Connection) bool {
			return c.Integration == integration.MCPID && c.Label == label && c.Address == address
		},
	}
}

func (s *Server) unreached(label string, err error) *MCPAppRefusal {
	return &MCPAppRefusal{Message: s.mask.String(orchestration.Use(integration.MCPID, label) +
		" could not be reached: " + err.Error())}
}

func (s *Server) failed(label, tool, said string) *MCPAppRefusal {
	return &MCPAppRefusal{Message: s.mask.String(tool + " on " + orchestration.Use(integration.MCPID, label) +
		" failed: " + said)}
}

// toldOwner is a refusal of the service proxy in words for the owner; nil when err is none.
func toldOwner(label, tool string, err error) *MCPAppRefusal {
	var refused *serviceproxy.RefusedError
	if !errors.As(err, &refused) {
		return nil
	}

	switch refused.Verdict {
	case "waiting":
		return &MCPAppRefusal{Waiting: true, Message: fmt.Sprintf(
			"%s waits for your approval and has not run. Approve it, then try again: it runs once.", tool)}
	case "rejected":
		return &MCPAppRefusal{Message: fmt.Sprintf("You declined %s. It has not run.", tool)}
	case serviceproxy.VerdictNever:
		return &MCPAppRefusal{Message: fmt.Sprintf("You set %s to Never for %s. It has not run.", tool,
			orchestration.Use(integration.MCPID, label))}
	case "used":
		return &MCPAppRefusal{Message: fmt.Sprintf("%s was approved once and that call has run. Try again to ask again.",
			tool)}
	}

	return &MCPAppRefusal{Message: refused.Message}
}

// saidIn is the text of a tool's error.
func saidIn(res *mcp.CallToolResult) string {
	var said []string

	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok && strings.TrimSpace(t.Text) != "" {
			said = append(said, t.Text)
		}
	}

	return cmp.Or(shown([]byte(strings.Join(said, "\n"))), "the tool failed and did not say why")
}
