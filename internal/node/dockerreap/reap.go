package dockerreap

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"runtime"
	"time"
)

// AnonymousLabel marks a volume the Engine made for a container's VOLUME or a -v without a name (moby
// daemon/volume/service/service.go:63 at 9dffb89638cd).
const AnonymousLabel = "com.docker.volume.anonymous"

// Setup is what the node found of the Docker Engine its workers reach (Probe).
type Setup struct {
	// Socket is the Engine's unix socket; empty: the node labels and removes nothing, for Reason.
	Socket string
	// Node is the value of LabelNode on what this node's workers make: its home, which no other node on the machine
	// shares, so one node never removes what another's live Dispatch made.
	Node   string
	Reason string
}

// On says the node's workers reach the Engine through their shim's socket and what they make there is removed.
func (s Setup) On() bool { return s.Socket != "" }

// Labels are the labels the objects of Dispatch id carry.
func (s Setup) Labels(id string) map[string]string {
	return map[string]string{LabelNode: s.Node, LabelDispatch: id}
}

// probeTimeout bounds the node's first ping of the Engine.
const probeTimeout = 5 * time.Second

// Probe finds the Engine the node's workers reach: the unix socket the node's DOCKER_HOST names, else the default one.
// Only on Linux: there the Engine runs on the node's own machine and can mount a socket under the node's home into a
// container, as Testcontainers mounts DOCKER_HOST's socket into Ryuk (testcontainers-go reaper.go:876-891); Docker
// Desktop's VM cannot.
func Probe(ctx context.Context, node string) Setup {
	if runtime.GOOS != "linux" {
		return Setup{Node: node, Reason: "workers' Docker objects are cleaned on Linux nodes only"}
	}

	socket := "/var/run/docker.sock"
	if host := os.Getenv("DOCKER_HOST"); host != "" {
		path, ok := isUnixHost(host)
		if !ok {
			return Setup{Node: node, Reason: "DOCKER_HOST is not a unix socket"}
		}

		socket = path
	}

	if _, err := os.Stat(socket); err != nil { //nolint:gosec // the node's own DOCKER_HOST
		return Setup{Node: node, Reason: "no Docker Engine socket: " + err.Error()}
	}

	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	if err := NewEngine(socket).Ping(ctx); err != nil {
		return Setup{Node: node, Reason: "the Docker Engine does not answer the node: " + err.Error()}
	}

	return Setup{Socket: socket, Node: node}
}

// Reaper removes the Docker objects of this node's Dispatches.
type Reaper struct {
	Engine *Engine
	Node   string
	Logger *slog.Logger
}

// Reaper is the Reaper of s; nil when s is off.
func (s Setup) Reaper(logger *slog.Logger) *Reaper {
	if !s.On() {
		return nil
	}

	return &Reaper{Engine: NewEngine(s.Socket), Node: s.Node, Logger: logger}
}

// Usage is what one Dispatch holds in the Engine: Bytes are its containers' writable layers, the anonymous volumes
// they mount and the volumes it created.
type Usage struct {
	Containers, Networks, Volumes int
	Bytes                         int64
}

func (r *Reaper) nodeLabel() string { return LabelNode + "=" + r.Node }

// Usage is what each of this node's Dispatches holds in the Engine, by Dispatch.
func (r *Reaper) Usage(ctx context.Context) (map[string]*Usage, error) {
	containers, err := r.Engine.Containers(ctx, r.nodeLabel())
	if err != nil {
		return nil, err
	}

	networks, err := r.Engine.Networks(ctx, r.nodeLabel())
	if err != nil {
		return nil, err
	}

	volumes, err := r.Engine.Volumes(ctx, r.nodeLabel())
	if err != nil {
		return nil, err
	}

	usage := map[string]*Usage{}
	of := func(labels map[string]string) *Usage {
		id := labels[LabelDispatch]
		if id == "" {
			return nil
		}

		if usage[id] == nil {
			usage[id] = &Usage{}
		}

		return usage[id]
	}

	if len(containers) == 0 && len(volumes) == 0 && len(networks) == 0 {
		return usage, nil
	}

	// The sizes are measured only when this node has something there: the Engine walks every volume for them.
	sizes, err := r.Engine.VolumeSizes(ctx)
	if err != nil {
		r.warn(ctx, "measuring the Docker volumes", err)
	}

	counted := map[string]bool{}
	for _, c := range containers {
		u := of(c.Labels)
		if u == nil {
			continue
		}

		u.Containers++
		u.Bytes += max(c.SizeRw, 0)

		for _, m := range c.Mounts {
			if m.Type == "volume" && m.Name != "" && !counted[m.Name] && anonymous(m.Name) {
				counted[m.Name] = true
				u.Bytes += sizes[m.Name]
			}
		}
	}

	for _, n := range networks {
		if u := of(n.Labels); u != nil {
			u.Networks++
		}
	}

	for _, v := range volumes {
		if u := of(v.Labels); u != nil {
			u.Volumes++
			if !counted[v.Name] {
				counted[v.Name] = true
				u.Bytes += sizes[v.Name]
			}
		}
	}

	return usage, nil
}

// anonymous says a volume's name is one the Engine made up: 64 hex digits. The Engine's own mark of an anonymous
// volume is a label the container list does not show.
func anonymous(name string) bool {
	if len(name) != 64 {
		return false
	}

	for _, c := range name {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}

	return true
}

// Remove stops and removes the containers of Dispatch id with their anonymous volumes, then its networks, then the
// volumes it created; the order is Ryuk's (reaper.go:673-700). Each is tried once; what could not be removed is in
// the error, and a later pass tries again.
func (r *Reaper) Remove(ctx context.Context, id string) (Usage, error) {
	var done Usage
	if id == "" {
		return done, errors.New("no Dispatch to remove the Docker objects of")
	}

	labels := []string{r.nodeLabel(), LabelDispatch + "=" + id}

	var errs []error

	containers, err := r.Engine.Containers(ctx, labels...)
	errs = append(errs, err)
	for _, c := range containers {
		if err := r.Engine.RemoveContainer(ctx, c.ID); err != nil {
			errs = append(errs, fmt.Errorf("container %.12s: %w", c.ID, err))
			continue
		}

		done.Containers++
	}

	networks, err := r.Engine.Networks(ctx, labels...)
	errs = append(errs, err)
	for _, n := range networks {
		if err := r.Engine.RemoveNetwork(ctx, n.ID); err != nil {
			errs = append(errs, fmt.Errorf("network %.12s: %w", n.ID, err))
			continue
		}

		done.Networks++
	}

	volumes, err := r.Engine.Volumes(ctx, labels...)
	errs = append(errs, err)
	for _, v := range volumes {
		if err := r.Engine.RemoveVolume(ctx, v.Name); err != nil {
			errs = append(errs, fmt.Errorf("volume %s: %w", v.Name, err))
			continue
		}

		done.Volumes++
	}

	err = errors.Join(errs...)
	if done.Containers+done.Networks+done.Volumes > 0 || err != nil {
		attrs := []any{
			slog.String("event", "node.docker_removed"), slog.String("dispatch_id", id),
			slog.Int("containers", done.Containers), slog.Int("networks", done.Networks),
			slog.Int("volumes", done.Volumes),
		}
		if err != nil {
			attrs = append(attrs, slog.String("error", err.Error()))
		}

		r.logger().InfoContext(ctx, "removed what a Dispatch made in Docker", attrs...)
	}

	return done, err
}

func (r *Reaper) warn(ctx context.Context, what string, err error) {
	r.logger().WarnContext(ctx, what, slog.String("event", "node.docker_failed"), slog.String("error", err.Error()))
}

func (r *Reaper) logger() *slog.Logger {
	if r.Logger == nil {
		return slog.New(slog.DiscardHandler)
	}

	return r.Logger
}
