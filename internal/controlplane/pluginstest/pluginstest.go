// Package pluginstest runs an example plugin's server (examples/plugins) for a test and wires the part of a control
// plane that speaks to it (issue #3081). Only tests import it: the client it makes may dial 127.0.0.1, which the
// control plane's own never may (mcpclient.New, safedial).
package pluginstest

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/coder/safedial"

	"github.com/kl3inIT/hypomnema/internal/controlplane/agentapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/integration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/mcpclient"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/serviceproxy"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

// ErrNotInstalled is an example whose packages were not installed (npm ci in its server/), or a machine without Node.
var ErrNotInstalled = errors.New("the example plugin cannot run here")

// Plugin is a running example behind a TLS server of the test's own.
type Plugin struct {
	*httptest.Server

	cmd *exec.Cmd
}

// Start runs the server of the example whose folder is dir, on a free port, and a TLS server in front of it.
func Start(ctx context.Context, dir string) (*Plugin, error) {
	server := filepath.Join(dir, "server")

	node, err := exec.LookPath("node")
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNotInstalled, err)
	}

	if _, err := os.Stat(filepath.Join(server, "node_modules")); err != nil {
		return nil, fmt.Errorf("%w: run npm ci in %s: %w", ErrNotInstalled, server, err)
	}

	cmd := exec.CommandContext(ctx, node, "server.mjs") //nolint:gosec // the repository's own example
	cmd.Dir, cmd.Env, cmd.Stderr = server, append(os.Environ(), "PORT=0", "HOST=127.0.0.1"), os.Stderr

	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}

	if err := cmd.Start(); err != nil {
		return nil, err
	}

	line, err := bufio.NewReader(out).ReadString('\n')
	address, listening := strings.CutPrefix(strings.TrimSpace(line), "listening on ")

	to, parseErr := url.Parse(address)
	if err != nil || !listening || parseErr != nil {
		_ = cmd.Process.Kill()

		return nil, fmt.Errorf("the example said %q and not where it listens: %w", line,
			errors.Join(err, parseErr, cmd.Wait()))
	}

	proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(&url.URL{Scheme: to.Scheme, Host: to.Host})
		r.Out.Host = to.Host
	}}

	return &Plugin{Server: httptest.NewTLSServer(proxy), cmd: cmd}, nil
}

// Address is the server's MCP address.
func (p *Plugin) Address() string { return p.URL + "/mcp" }

// Stop ends the example and its TLS server.
func (p *Plugin) Stop() {
	p.CloseClientConnections()
	p.Close()
	_ = p.cmd.Process.Kill()
	_ = p.cmd.Wait()
}

// Stack is what of a control plane a page opened from the menu needs.
type Stack struct {
	Integrations *integration.Service
	Agents       *agentapi.Server
	Proxy        *serviceproxy.Proxy
}

// Wire wires them on svc as serve does, with a client that trusts the plugin's certificate and may dial this machine.
func Wire(svc *orchestration.Service, secrets *vault.Service, p *Plugin, hold time.Duration) (Stack, error) {
	base, ok := p.Client().Transport.(*http.Transport)
	if !ok {
		return Stack{}, errors.New("the TLS server's client has another transport")
	}

	logger := slog.New(slog.DiscardHandler)
	integrations := integration.New(svc, secrets, platform.SystemClock{}, platform.NewID, integration.MCP()).
		WithMCP(mcpclient.New("test", base, safedial.WithAllowedPrefixes(netip.MustParsePrefix("127.0.0.1/32"))))
	agents := agentapi.New(svc, nil, logger)

	proxy, err := serviceproxy.New(serviceproxy.Config{
		Agents: agents, Store: svc, Logger: logger, Hold: hold,
		Token: func(context.Context, string, string) (string, error) { return "", nil },
	})
	if err != nil {
		return Stack{}, err
	}

	agents.WithJudge(proxy).WithRemoteMCP(integrations)

	return Stack{Integrations: integrations, Agents: agents, Proxy: proxy}, nil
}

// Connect adds the plugin's server as the owner does, under a label.
func (s Stack) Connect(ctx context.Context, p *Plugin, label string) error {
	_, err := s.Integrations.ConnectMCP(ctx, integration.MCPID, label, integration.MCPServer{URL: p.Address()})

	return err
}
