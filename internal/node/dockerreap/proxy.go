package dockerreap

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

// SocketFile is the socket a shim serves its worker the Docker Engine on, in its socket directory.
const SocketFile = "docker.sock"

// maxCreateBody bounds the body of a create the proxy reads to label it.
const maxCreateBody = 32 << 20

// The paths the proxy acts on, with or without the API's version, matched as Tecnativa's docker-socket-proxy matches
// them (system_files/usr/local/etc/haproxy/haproxy.cfg.template:51-54 at 8dbf60785172).
var (
	createPath    = regexp.MustCompile(`^(/v[0-9.]+)?/(containers|networks|volumes)/create$`)
	containerPath = regexp.MustCompile(`^(/v[0-9.]+)?/containers/([^/]+)$`)
	attachPath    = regexp.MustCompile(`^(/v[0-9.]+)?/containers/[^/]+/attach$`)
	execStartPath = regexp.MustCompile(`^(/v[0-9.]+)?/exec/[^/]+/start$`)
)

// Proxy serves the Docker Engine at Upstream to one Dispatch's worker. Each container, network and volume created
// through it gets Labels, replacing any the worker set for the same keys. A named volume a container's create mounts
// and the Engine does not have yet, which the Engine would make without labels, is made first with them, as compose
// creates a project's volumes with its labels before their containers (docker/compose pkg/compose/create.go:294,
// 1618-1631 at 0efe34149d01; issue #2604). Removing one of its own containers also
// removes its anonymous volumes, as `docker run --rm` and Ryuk do, so a `docker rm` or a `compose down` without -v
// leaves none behind (the Engine keeps one another container still uses, moby daemon/mounts.go:64-78 at
// 9dffb89638cd). Everything else passes as it came, the streams of attach, a non-detached exec and BuildKit's session
// included; a detached exec is an ordinary request, so the connection stays fit for the next call on it.
type Proxy struct {
	Upstream string
	Labels   map[string]string

	engine  *Engine
	forward *httputil.ReverseProxy
}

// Listen serves a Proxy on the unix socket path until the returned closer is closed.
func Listen(ctx context.Context, path, upstream string, labels map[string]string) (io.Closer, error) {
	_ = os.Remove(path)

	ln, err := (&net.ListenConfig{}).Listen(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("listening on the Docker socket of the worker: %w", err)
	}

	p := NewProxy(upstream, labels)
	srv := &http.Server{Handler: p, ReadHeaderTimeout: time.Minute}
	go func() { _ = srv.Serve(ln) }()

	return closer(func() error {
		err := srv.Close()
		_ = os.Remove(path)

		return err
	}), nil
}

type closer func() error

func (c closer) Close() error { return c() }

// NewProxy is the Proxy of upstream that applies labels.
func NewProxy(upstream string, labels map[string]string) *Proxy {
	target := &url.URL{Scheme: "http", Host: "docker"}
	forward := httputil.NewSingleHostReverseProxy(target)
	forward.Transport = unixTransport(upstream)
	// Logs, events and stats stream: each chunk goes on as it comes.
	forward.FlushInterval = -1

	return &Proxy{Upstream: upstream, Labels: labels, engine: NewEngine(upstream), forward: forward}
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Header.Get("Upgrade") != "" || (r.Method == http.MethodPost && attachPath.MatchString(r.URL.Path)):
		p.hijack(w, r)

		return
	case r.Method == http.MethodPost && execStartPath.MatchString(r.URL.Path):
		detached, err := p.detached(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)

			return
		}

		if !detached {
			p.hijack(w, r)

			return
		}
	case r.Method == http.MethodPost && createPath.MatchString(r.URL.Path):
		if err := p.label(r, createPath.FindStringSubmatch(r.URL.Path)[2]); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)

			return
		}
	case r.Method == http.MethodDelete:
		if m := containerPath.FindStringSubmatch(r.URL.Path); m != nil {
			p.withVolumes(r, m[2])
		}
	}

	p.forward.ServeHTTP(w, r)
}

// detached reads an exec start and says it asks the Engine to detach, which is answered as an ordinary 200 rather
// than taken over. The body is left behind for the forward.
func (p *Proxy) detached(r *http.Request) (bool, error) {
	raw, err := p.readBody(r)
	if err != nil {
		return false, err
	}

	var start struct {
		Detach bool `json:"Detach"`
	}

	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &start); err != nil {
			return false, fmt.Errorf("decoding the exec start: %w", err)
		}
	}

	return start.Detach, nil
}

// readBody reads a request's body, and leaves a fresh one for the forward.
func (p *Proxy) readBody(r *http.Request) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxCreateBody+1))
	_ = r.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("reading the request: %w", err)
	}

	if len(raw) > maxCreateBody {
		return nil, errors.New("the request is too large")
	}

	r.Body = io.NopCloser(bytes.NewReader(raw))
	r.ContentLength = int64(len(raw))
	r.Header.Set("Content-Length", fmt.Sprint(len(raw)))
	r.Header.Del("Transfer-Encoding")
	r.TransferEncoding = nil

	return raw, nil
}

// label puts the Dispatch's labels in a create's body of kind (containers, networks or volumes).
func (p *Proxy) label(r *http.Request, kind string) error {
	raw, err := p.readBody(r)
	if err != nil {
		return err
	}

	body := map[string]json.RawMessage{}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			return fmt.Errorf("decoding the create: %w", err)
		}
	}

	labels := map[string]string{}
	if l, ok := body["Labels"]; ok && !bytes.Equal(bytes.TrimSpace(l), []byte("null")) {
		if err := json.Unmarshal(l, &labels); err != nil {
			return fmt.Errorf("decoding the create's labels: %w", err)
		}
	}

	for k, v := range p.Labels {
		labels[k] = v
	}

	if kind == "containers" {
		p.makeVolumes(r.Context(), body["HostConfig"])
	}

	encoded, err := json.Marshal(labels)
	if err != nil {
		return err
	}

	body["Labels"] = encoded

	out, err := json.Marshal(body)
	if err != nil {
		return err
	}

	r.Body = io.NopCloser(bytes.NewReader(out))
	r.ContentLength = int64(len(out))
	r.Header.Set("Content-Length", fmt.Sprint(len(out)))
	r.Header.Del("Transfer-Encoding")
	r.TransferEncoding = nil

	if r.Header.Get("Content-Type") == "" {
		r.Header.Set("Content-Type", "application/json")
	}

	return nil
}

// makeVolumes makes, with the Dispatch's labels, the named volumes a container's create mounts that the Engine does not
// have. Whatever fails here is left to the Engine, which then makes the volume as it would without the proxy.
func (p *Proxy) makeVolumes(ctx context.Context, raw json.RawMessage) {
	var host struct {
		Binds        []string `json:"Binds"`
		VolumeDriver string   `json:"VolumeDriver"`
		Mounts       []struct {
			Type          string `json:"Type"`
			Source        string `json:"Source"`
			VolumeOptions *struct {
				Labels       map[string]string `json:"Labels"`
				DriverConfig *struct {
					Name    string            `json:"Name"`
					Options map[string]string `json:"Options"`
				} `json:"DriverConfig"`
			} `json:"VolumeOptions"`
		} `json:"Mounts"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &host) != nil {
		return
	}

	var volumes []volumeCreate
	// A bind "source:target[:mode]" whose source is not a host path names a volume.
	for _, bind := range host.Binds {
		if src, _, ok := strings.Cut(bind, ":"); ok && src != "" && !strings.HasPrefix(src, "/") {
			volumes = append(volumes, volumeCreate{Name: src, Driver: host.VolumeDriver})
		}
	}

	for _, m := range host.Mounts {
		if m.Type != "volume" || m.Source == "" {
			continue
		}

		v := volumeCreate{Name: m.Source}
		if o := m.VolumeOptions; o != nil {
			v.Labels = o.Labels
			if o.DriverConfig != nil {
				v.Driver, v.DriverOpts = o.DriverConfig.Name, o.DriverConfig.Options
			}
		}
		volumes = append(volumes, v)
	}

	made := map[string]bool{}
	for _, v := range volumes {
		if made[v.Name] {
			continue
		}
		made[v.Name] = true

		if exists, err := p.engine.volumeExists(ctx, v.Name); err != nil || exists {
			continue
		}

		labels := maps.Clone(v.Labels)
		if labels == nil {
			labels = map[string]string{}
		}
		maps.Copy(labels, p.Labels)
		v.Labels = labels

		_ = p.engine.createVolume(ctx, v)
	}
}

// withVolumes asks the removal of one of the Dispatch's own containers to take its anonymous volumes with it.
func (p *Proxy) withVolumes(r *http.Request, id string) {
	labels, err := p.engine.inspectLabels(r.Context(), id)
	if err != nil || !p.owns(labels) {
		return
	}

	q := r.URL.Query()
	q.Set("v", "1")
	r.URL.RawQuery = q.Encode()
}

func (p *Proxy) owns(labels map[string]string) bool {
	if len(p.Labels) == 0 {
		return false
	}

	for k, v := range p.Labels {
		if labels[k] != v {
			return false
		}
	}

	return true
}

// hijack splices a request whose connection the Engine takes over (attach, a non-detached exec, an upgrade to
// BuildKit's session): the request goes to the Engine as it came, then bytes go both ways. The worker's end of the
// input closing is passed on as a half-close, as the docker CLI closes its write side when its stdin ends, so the
// Engine still sends what the command printed after it.
func (p *Proxy) hijack(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxCreateBody))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)

		return
	}

	// The server cancels a request's context when it reads the client's EOF, which a half-close right behind the
	// request's bytes brings before the handler dials; the attach must still reach the Engine.
	up, err := (&net.Dialer{}).DialContext(context.WithoutCancel(r.Context()), "unix", p.Upstream)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)

		return
	}

	out := r.Clone(r.Context())
	// An empty body is none: Request.Write sends a body of unknown length chunked, and the Engine would take the
	// chunk's end for the stream's first bytes.
	out.Body, out.ContentLength = nil, 0
	if len(body) > 0 {
		out.Body, out.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	}
	out.TransferEncoding = nil
	out.Header.Del("Transfer-Encoding")
	out.URL.Scheme, out.URL.Host, out.Host = "", "", "docker"

	if err := out.Write(up); err != nil {
		_ = up.Close()
		http.Error(w, err.Error(), http.StatusBadGateway)

		return
	}

	conn, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		_ = up.Close()

		return
	}

	splice(conn, buffered.Reader, up)
}

func splice(client net.Conn, fromClient *bufio.Reader, up net.Conn) {
	var wg sync.WaitGroup
	wg.Go(func() {
		_, _ = io.Copy(up, fromClient)
		closeWrite(up)
	})

	_, _ = io.Copy(client, up)
	_ = client.Close()
	_ = up.Close()
	wg.Wait()
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
}

// DockerHost is the DOCKER_HOST of a worker served on path.
func DockerHost(path string) string { return "unix://" + path }

// isUnixHost says the DOCKER_HOST value names a unix socket, and which.
func isUnixHost(host string) (string, bool) {
	path, ok := strings.CutPrefix(host, "unix://")

	return path, ok && path != ""
}
