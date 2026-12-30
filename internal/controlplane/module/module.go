// Package module is the contract of a module: a feature compiled into the control plane, in folders of its own, which
// the core names once, in its list (internal/controlplane/modules.go; docs/decisions/2026-12-30-module-trial.md). A
// part is added here only with a module that uses it (Hermes plugins/AGENTS.md:7-15).
package module

import (
	"context"
	"database/sql"
	"io/fs"
	"log/slog"
	"net/http"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/browser"
	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/treg"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/controlplane/websearch"
	"github.com/kl3inIT/hypomnema/internal/shared/agenttool"
)

// Module is a feature as the core's list holds it.
type Module struct {
	// ID is used once: a second module with it stops the start (Caddy modules.go:138-161).
	ID string
	// Family is its tools in the tool switches, and their line in the "Tools" block.
	Family agenttool.ToolFamily
	// Skill is the folder of the skill published with it.
	Skill fs.FS
	// Open makes its parts; an error stops the start (Caddy context.go:411-512).
	Open func(ctx context.Context, h Host) (Parts, error)
}

// Parts are what an open module gives the core.
type Parts struct {
	// API is its operations of the client API and who may call each.
	API clientapi.Feature
	// Tools are its agents' tools: what is not here is neither offered nor called, whatever a stored list names.
	Tools []agentapi.ModuleTool
	// Run is its background loop, which the core starts, cancels and waits for (Sailry kernel.go:314-337).
	Run func(ctx context.Context)
}

// Host is what the core gives a module (Sailry module.go:508-516).
type Host struct {
	Logger *slog.Logger
	DB     *sql.DB
	// DataDir is the control plane's data folder, and Getenv its environment.
	DataDir string
	Getenv  func(name string) string
	// Vault is nil without a vault key, and Browser when the shared browser is off.
	Vault   *vault.Service
	Browser *browser.Engine
	// Treg is the control plane's one treg.to client, which the agents' treg tools call too.
	Treg *treg.Client
	// WebSearch is the search chain itself, recorded on no gateway key; Pages reads only where the shared browser may go.
	WebSearch *websearch.Service
	Pages     *http.Client
	// Web is the metered web and Complete a chat completion by the gateway, each call recorded on the key of who asked.
	Web      agentapi.Web
	Complete func(ctx context.Context, who agentapi.Who, body []byte) ([]byte, error)
	// TellOwner tells the owner in the main chat and by a card; failMsg and failEvent are logged when the chat is not told.
	TellOwner func(ctx context.Context, title, text, failMsg, failEvent string)
	// Service is another feature's service by its ID, or nil when it is not there: the module works without it (octo-lib
	// pkg/register/register.go:164-172).
	Service func(id string) any
}
