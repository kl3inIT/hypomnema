package node

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// What a node the desktop app runs says to the app (issue #2363), whose menu bar item shows it: whether the node is
// connected, how many workers it runs, and which agent CLIs it is still installing or could not. The node writes it
// in its home, whole and renamed into place, when it changes; the app reads it while the node it started runs, by the
// pid in it. OpenClaw's menu shows what its node and gateway say the same way (docs/platforms/mac/menu-bar.md:18-24);
// a file, not the node's log, so that the app reads a contract rather than log lines.

// AppStatusFile is the file in the node's home.
const AppStatusFile = "app-status.json"

const (
	appStatusEvery = 2 * time.Second
	// installingAfter is how long an install runs before it is said: one that finds its version already there ends
	// at once, and the menu does not flicker with it.
	installingAfter = time.Second
)

// The states of an agent CLI.
const (
	CLIInstalling = "installing"
	CLIReady      = "ready"
	CLIFailed     = "failed"
)

// AppStatus is the file's content.
type AppStatus struct {
	PID       int  `json:"pid"`
	Connected bool `json:"connected"`
	// Error is why the node is not connected: the last connection's failure, empty before the first.
	Error     string    `json:"error,omitempty"`
	Workers   int       `json:"workers"`
	CLIs      []AppCLI  `json:"clis"`
	UpdatedAt time.Time `json:"updated_at"`
}

// AppCLI is one agent CLI the node keeps its own copy of.
type AppCLI struct {
	Name  string `json:"name"`
	State string `json:"state"`
	// Version is the version new Dispatches use; empty while none is ready.
	Version string `json:"version,omitempty"`
	// Wanted is the version being installed or that failed.
	Wanted string `json:"wanted,omitempty"`
	Error  string `json:"error,omitempty"`
}

// appStatus keeps and writes the file. A nil one does nothing: the node of a server writes none.
type appStatus struct {
	file    string
	pid     int
	workers func() int
	now     func() time.Time

	mu     sync.Mutex
	status AppStatus
	dirty  bool
}

func newAppStatus(home string, workers func() int) *appStatus {
	return &appStatus{
		file: filepath.Join(home, AppStatusFile), pid: os.Getpid(), workers: workers, now: time.Now,
		status: AppStatus{CLIs: []AppCLI{}}, dirty: true,
	}
}

// connection is the daemon's Connection.
func (a *appStatus) connection(connected bool, err error) {
	if a == nil {
		return
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	a.status.Connected, a.status.Error = connected, ""
	if !connected && err != nil {
		a.status.Error = err.Error()
	}

	a.dirty = true
}

// install wraps an agent CLI's install: it is said to install once it has run for installingAfter, and what it
// ended with after.
func (a *appStatus) install(install func(context.Context, nodeproto.Tool) nodeproto.ToolState,
) func(context.Context, nodeproto.Tool) nodeproto.ToolState {
	if a == nil {
		return install
	}

	return func(ctx context.Context, tool nodeproto.Tool) nodeproto.ToolState {
		// Guarded by a.mu: a timer that fires as the install ends says nothing after the install's end.
		finished := false
		slow := time.AfterFunc(installingAfter, func() {
			a.mu.Lock()
			defer a.mu.Unlock()

			if !finished {
				a.set(AppCLI{Name: tool.Name, State: CLIInstalling, Version: a.version(tool.Name), Wanted: tool.Version})
			}
		})
		defer slow.Stop()

		state := install(ctx, tool)

		cli := AppCLI{Name: tool.Name, State: CLIReady, Version: state.Version}
		if state.Error != "" {
			cli.State, cli.Wanted, cli.Error = CLIFailed, state.Wanted, state.Error
		}

		a.mu.Lock()
		defer a.mu.Unlock()

		finished = true
		a.set(cli)

		return state
	}
}

// version is the version of a CLI said last; a.mu is held.
func (a *appStatus) version(name string) string {
	if i := slices.IndexFunc(a.status.CLIs, func(c AppCLI) bool { return c.Name == name }); i >= 0 {
		return a.status.CLIs[i].Version
	}

	return ""
}

// set says a CLI's state; a.mu is held.
func (a *appStatus) set(cli AppCLI) {
	if i := slices.IndexFunc(a.status.CLIs, func(c AppCLI) bool { return c.Name == cli.Name }); i >= 0 {
		a.status.CLIs[i] = cli
	} else {
		a.status.CLIs = append(a.status.CLIs, cli)
		slices.SortFunc(a.status.CLIs, func(x, y AppCLI) int { return strings.Compare(x.Name, y.Name) })
	}

	a.dirty = true
}

// run writes the file at once and then whenever it changed, until ctx ends. A write that fails is said to warn once,
// and tried again at the next turn: transient write or rename errors do not stop status updates.
func (a *appStatus) run(ctx context.Context, warn func(error)) {
	if a == nil {
		return
	}

	tick := time.NewTicker(appStatusEvery)
	defer tick.Stop()

	failing := false

	for {
		err := a.write()
		if err != nil && !failing && warn != nil {
			warn(err)
		}

		failing = err != nil

		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// write writes the file when what it says changed.
func (a *appStatus) write() error {
	a.mu.Lock()
	defer a.mu.Unlock()

	if workers := a.workers(); workers != a.status.Workers {
		a.status.Workers, a.dirty = workers, true
	}

	if !a.dirty {
		return nil
	}

	a.status.PID, a.status.UpdatedAt = a.pid, a.now().UTC()

	body, err := json.Marshal(a.status)
	if err != nil {
		return fmt.Errorf("encoding the app's status: %w", err)
	}

	tmp := a.file + ".tmp"
	if err := os.WriteFile(tmp, append(body, '\n'), 0o600); err != nil {
		return fmt.Errorf("writing the app's status: %w", err)
	}

	if err := os.Rename(tmp, a.file); err != nil {
		return fmt.Errorf("saving the app's status: %w", err)
	}

	a.dirty = false

	return nil
}
