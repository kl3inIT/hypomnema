package agentapi

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// ModuleTool is a tool of a module (internal/controlplane/module), given as the gateway's tools are (web.go): to a
// worker by its runtime, a Bot's pi and the owner; not to a Routine's script or a coordinator's token.
type ModuleTool struct {
	Name string
	// Definition is the tool as it is offered now; false: it is not.
	Definition func(ctx context.Context) (agenttool.BrowserTool, bool)
	// Call answers the tool's text and whether it is an error for the agent to read; err is the control plane's failure.
	Call func(ctx context.Context, call ModuleCall) (text string, isError bool, err error)
}

// ModuleCall is one call: who asked, for the gateway key it is recorded on, and by its name, for the log.
type ModuleCall struct {
	Who       Who
	Agent     string
	Arguments json.RawMessage
}

// WithModuleTools adds a module's tools.
func (s *Server) WithModuleTools(tools ...ModuleTool) *Server {
	s.moduleTools = append(s.moduleTools, tools...)

	return s
}

// withModuleTools adds the modules' tools to the gateway tools of an agent that gets any.
func (s *Server) withModuleTools(named []string) []string {
	if len(named) > 0 {
		for _, t := range s.moduleTools {
			named = append(slices.Clip(named), t.Name)
		}
	}

	return named
}

func (s *Server) moduleTool(name string) (ModuleTool, bool) {
	i := slices.IndexFunc(s.moduleTools, func(t ModuleTool) bool { return t.Name == name })
	if i < 0 {
		return ModuleTool{}, false
	}

	return s.moduleTools[i], true
}

func (s *Server) moduleCall(w http.ResponseWriter, r *http.Request, a agent, t ModuleTool, call agenttool.BrowserCall) {
	// It may read longer than the server's write timeout.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})

	text, isError, err := t.Call(r.Context(), ModuleCall{Who: a.who(), Agent: a.name, Arguments: orEmpty(call.Arguments)})
	if err != nil {
		s.fail(w, r, err)

		return
	}

	answerTool(w, text, isError)
}
