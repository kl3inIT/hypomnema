// Command plugins is the control plane the browser test of a page opened from the menu runs against (issue #3081): the
// client API and the built web client over a fresh database, with the example plugin of examples/plugins/hello run as
// its own server. It is not `hypomnema serve`, as tests/server is, because serve never dials this machine, and no
// setting may let it. A second copy of the example is connected as "offline" and stopped before anything is served.
//
// It is run by playwright.config.ts, after the build, from web/: go run ./tests/plugins.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/clientapi"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/controlplane/pluginstest"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
	"github.com/kl3inIT/hypomnema/internal/controlplane/webui"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/web"
)

// addr is what playwright.config.ts names; hold is short, so that a test sees a card outlive the call that asked.
const (
	addr = "127.0.0.1:4181"
	hold = 8 * time.Second
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() (err error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	dir, err := os.MkdirTemp("", "hypomnema-plugin-tests-")
	if err != nil {
		return err
	}

	defer func() { _ = os.RemoveAll(dir) }()

	db, err := sqlite.Open(ctx, sqlite.Config{Path: filepath.Join(dir, "hypomnema.db")})
	if err != nil {
		return err
	}

	defer func() { err = errors.Join(err, db.Close()) }()

	if err := orchestration.Migrate(ctx, db); err != nil {
		return err
	}

	svc := orchestration.New(db, platform.SystemClock{}, platform.NewID)
	if _, err := svc.Users().AddUser(ctx, "owner", "browser tests"); err != nil {
		return err
	}

	example := filepath.FromSlash("../examples/plugins/hello")

	hello, err := pluginstest.Start(ctx, example)
	if err != nil {
		return err
	}
	defer hello.Stop()

	entry, err := vault.GenerateKey("plugins")
	if err != nil {
		return err
	}

	keys, err := vault.ParseKeyring(entry, "plugins")
	if err != nil {
		return err
	}

	secrets := vault.New(db, platform.SystemClock{}, platform.NewID, keys, nil)

	stack, err := pluginstest.Wire(svc, secrets, hello, hold)
	if err != nil {
		return err
	}
	defer stack.Integrations.CloseMCP()

	if err := stack.Connect(ctx, hello, "hello"); err != nil {
		return err
	}

	// httptest's servers share one certificate, so the client that trusts hello's trusts this one's.
	offline, err := pluginstest.Start(ctx, example)
	if err != nil {
		return err
	}

	err = stack.Connect(ctx, offline, "offline")
	if err == nil {
		_, err = stack.Integrations.MCPTools(ctx, "offline")
	}

	offline.Stop()

	if err != nil {
		return err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })

	api := clientapi.New(svc, slog.New(slog.NewTextHandler(os.Stderr, nil)), ctx.Done()).
		WithIntegrations(stack.Integrations).WithApprovals(stack.Proxy).WithMCPApps(stack.Agents)
	if err := api.Register(mux); err != nil {
		return err
	}

	assets := web.Dist()
	if !webui.Available(assets) {
		return errors.New("the web client is not built")
	}

	mux.Handle("/", webui.Handler(assets))

	server := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}

	go func() {
		<-ctx.Done()
		_ = server.Close()
	}()

	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}

	return nil
}
