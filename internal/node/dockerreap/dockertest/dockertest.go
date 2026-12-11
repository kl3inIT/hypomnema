// Package dockertest is a fake Docker Engine API on a unix socket, for the tests of what the node does with a
// Dispatch's Docker objects (issue #2593). It keeps containers, networks and volumes in memory and answers the calls
// internal/node/dockerreap makes, and the creates a worker's docker client makes.
package dockertest

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
)

// Container is a fake container: Volumes are the names of the volumes it mounts.
type Container struct {
	ID      string
	Labels  map[string]string
	SizeRw  int64
	Volumes []string
}

// Volume is a fake volume.
type Volume struct {
	Name   string
	Labels map[string]string
	Size   int64
}

// Network is a fake network.
type Network struct {
	ID     string
	Labels map[string]string
}

// Engine is the fake Engine.
type Engine struct {
	Socket string

	mu         sync.Mutex
	containers map[string]*Container
	networks   map[string]*Network
	volumes    map[string]*Volume
	// Creates are the bodies of the creates it was sent, in order.
	creates []map[string]any
	// Deletes are the container removals it was sent, with their query.
	deletes []string
	// measured counts the calls to /system/df.
	measured int
}

// Start serves a fake Engine on a socket in a short temporary directory until the test ends.
func Start(t testing.TB) *Engine {
	t.Helper()

	return StartAt(t, filepath.Join(Dir(t), "docker.sock"))
}

// Dir is a short temporary directory, removed when the test ends, for a socket.
func Dir(t testing.TB) string {
	t.Helper()

	dir, err := os.MkdirTemp("", "dk-") //nolint:usetesting // t.TempDir's path can pass the socket limit
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	return dir
}

// StartAt serves a fake Engine on socket until the test ends.
func StartAt(t testing.TB, socket string) *Engine {
	t.Helper()

	e := &Engine{
		Socket:     socket,
		containers: map[string]*Container{}, networks: map[string]*Network{}, volumes: map[string]*Volume{},
	}

	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", e.Socket)
	if err != nil {
		t.Fatal(err)
	}

	srv := &http.Server{Handler: e} //nolint:gosec // a test server
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	return e
}

// AddContainer puts a container in the Engine, with an anonymous volume of anonSize bytes when anonSize > 0, and
// returns its id.
func (e *Engine) AddContainer(labels map[string]string, sizeRw, anonSize int64) string {
	e.mu.Lock()
	defer e.mu.Unlock()

	c := &Container{ID: newID(), Labels: labels, SizeRw: sizeRw}
	if anonSize > 0 {
		v := &Volume{Name: newID(), Labels: map[string]string{"com.docker.volume.anonymous": ""}, Size: anonSize}
		e.volumes[v.Name] = v
		c.Volumes = append(c.Volumes, v.Name)
	}

	e.containers[c.ID] = c

	return c.ID
}

// AddVolume puts a named volume in the Engine.
func (e *Engine) AddVolume(name string, labels map[string]string, size int64) {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.volumes[name] = &Volume{Name: name, Labels: labels, Size: size}
}

// AddNetwork puts a network in the Engine and returns its id.
func (e *Engine) AddNetwork(labels map[string]string) string {
	e.mu.Lock()
	defer e.mu.Unlock()

	n := &Network{ID: newID(), Labels: labels}
	e.networks[n.ID] = n

	return n.ID
}

// HasContainer says the container is still there.
func (e *Engine) HasContainer(id string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.containers[id] != nil
}

// HasVolume says the volume is still there.
func (e *Engine) HasVolume(name string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.volumes[name] != nil
}

// HasNetwork says the network is still there.
func (e *Engine) HasNetwork(id string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.networks[id] != nil
}

// VolumesOf are the volumes a container mounts.
func (e *Engine) VolumesOf(id string) []string {
	e.mu.Lock()
	defer e.mu.Unlock()

	if c := e.containers[id]; c != nil {
		return append([]string(nil), c.Volumes...)
	}

	return nil
}

// Containers are the ids of the containers there.
func (e *Engine) Containers() []string {
	e.mu.Lock()
	defer e.mu.Unlock()

	ids := make([]string, 0, len(e.containers))
	for id := range e.containers {
		ids = append(ids, id)
	}

	return ids
}

// Creates are the bodies of the creates the Engine was sent.
func (e *Engine) Creates() []map[string]any {
	e.mu.Lock()
	defer e.mu.Unlock()

	return append([]map[string]any(nil), e.creates...)
}

// Measured is how many times the Engine was asked to measure its volumes (/system/df).
func (e *Engine) Measured() int {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.measured
}

// VolumeLabels are a volume's labels; nil when it is not there.
func (e *Engine) VolumeLabels(name string) map[string]string {
	e.mu.Lock()
	defer e.mu.Unlock()

	if v := e.volumes[name]; v != nil {
		return v.Labels
	}

	return nil
}

// Deletes are the container removals the Engine was sent, as "id?query".
func (e *Engine) Deletes() []string {
	e.mu.Lock()
	defer e.mu.Unlock()

	return append([]string(nil), e.deletes...)
}

func newID() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)

	return hex.EncodeToString(b)
}

var (
	versioned   = regexp.MustCompile(`^/v[0-9.]+`)
	createRe    = regexp.MustCompile(`^/(containers|networks|volumes)/create$`)
	itemRe      = regexp.MustCompile(`^/(containers|networks|volumes)/([^/]+)(/json)?$`)
	execStartRe = regexp.MustCompile(`^/exec/[^/]+/start$`)
)

func (e *Engine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := versioned.ReplaceAllString(r.URL.Path, "")

	e.mu.Lock()
	defer e.mu.Unlock()

	switch {
	case path == "/_ping":
		_, _ = w.Write([]byte("OK"))
	case r.Method == http.MethodPost && createRe.MatchString(path):
		e.create(w, r, createRe.FindStringSubmatch(path)[1])
	case r.Method == http.MethodGet && path == "/containers/json":
		e.listContainers(w, r)
	case r.Method == http.MethodGet && path == "/networks":
		e.listNetworks(w, r)
	case r.Method == http.MethodGet && path == "/volumes":
		e.listVolumes(w, r)
	case r.Method == http.MethodGet && path == "/system/df":
		e.df(w)
	case r.Method == http.MethodPost && execStartRe.MatchString(path):
		e.execStart(w, r)
	case itemRe.MatchString(path):
		m := itemRe.FindStringSubmatch(path)
		e.item(w, r, m[1], m[2])
	default:
		http.Error(w, `{"message":"not faked"}`, http.StatusNotImplemented)
	}
}

func (e *Engine) create(w http.ResponseWriter, r *http.Request, kind string) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, `{"message":"bad json"}`, http.StatusBadRequest)
		return
	}

	e.creates = append(e.creates, body)

	labels := map[string]string{}
	if l, ok := body["Labels"].(map[string]any); ok {
		for k, v := range l {
			s, _ := v.(string)
			labels[k] = s
		}
	}

	switch kind {
	case "containers":
		c := &Container{ID: newID(), Labels: labels, Volumes: e.mountVolumes(body)}
		e.containers[c.ID] = c
		writeJSON(w, http.StatusCreated, map[string]any{"Id": c.ID})
	case "networks":
		n := &Network{ID: newID(), Labels: labels}
		e.networks[n.ID] = n
		writeJSON(w, http.StatusCreated, map[string]any{"Id": n.ID})
	case "volumes":
		name, _ := body["Name"].(string)
		if name == "" {
			name = newID()
		}
		e.volumes[name] = &Volume{Name: name, Labels: labels}
		writeJSON(w, http.StatusCreated, map[string]any{"Name": name, "Labels": labels})
	}
}

// mountVolumes makes, as the Engine does, the named volumes a container's create mounts that are not there yet: with
// no label, since a bind's syntax has none, and the labels of a mount's VolumeOptions. It returns the names mounted.
func (e *Engine) mountVolumes(body map[string]any) []string {
	host, _ := body["HostConfig"].(map[string]any)

	var names []string
	add := func(name string, labels map[string]string) {
		if e.volumes[name] == nil {
			e.volumes[name] = &Volume{Name: name, Labels: labels}
		}
		names = append(names, name)
	}

	binds, _ := host["Binds"].([]any)
	for _, b := range binds {
		bind, _ := b.(string)
		if src, _, ok := strings.Cut(bind, ":"); ok && src != "" && !strings.HasPrefix(src, "/") {
			add(src, map[string]string{})
		}
	}

	mounts, _ := host["Mounts"].([]any)
	for _, m := range mounts {
		mount, _ := m.(map[string]any)
		src, _ := mount["Source"].(string)
		if mount["Type"] != "volume" || src == "" {
			continue
		}

		labels := map[string]string{}
		opts, _ := mount["VolumeOptions"].(map[string]any)
		if l, ok := opts["Labels"].(map[string]any); ok {
			for k, v := range l {
				labels[k], _ = v.(string)
			}
		}
		add(src, labels)
	}

	return names
}

func (e *Engine) item(w http.ResponseWriter, r *http.Request, kind, id string) {
	switch {
	case kind == "containers" && r.Method == http.MethodGet:
		c := e.containers[id]
		if c == nil {
			http.Error(w, `{"message":"no such container"}`, http.StatusNotFound)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"Id": c.ID, "Config": map[string]any{"Labels": c.Labels}})
	case kind == "containers" && r.Method == http.MethodDelete:
		e.deletes = append(e.deletes, id+"?"+r.URL.RawQuery)
		c := e.containers[id]
		if c == nil {
			http.Error(w, `{"message":"no such container"}`, http.StatusNotFound)
			return
		}
		delete(e.containers, id)
		if r.URL.Query().Get("v") == "1" || r.URL.Query().Get("v") == "true" {
			for _, name := range c.Volumes {
				if v := e.volumes[name]; v != nil && hasKey(v.Labels, "com.docker.volume.anonymous") && !e.inUse(name) {
					delete(e.volumes, name)
				}
			}
		}
		w.WriteHeader(http.StatusNoContent)
	case kind == "volumes" && r.Method == http.MethodGet:
		v := e.volumes[id]
		if v == nil {
			http.Error(w, `{"message":"get `+id+`: no such volume"}`, http.StatusNotFound)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"Name": v.Name, "Labels": v.Labels})
	case kind == "networks" && r.Method == http.MethodDelete:
		if e.networks[id] == nil {
			http.Error(w, `{"message":"no such network"}`, http.StatusNotFound)
			return
		}
		delete(e.networks, id)
		w.WriteHeader(http.StatusNoContent)
	case kind == "volumes" && r.Method == http.MethodDelete:
		if e.volumes[id] == nil {
			http.Error(w, `{"message":"no such volume"}`, http.StatusNotFound)
			return
		}
		if e.inUse(id) {
			http.Error(w, `{"message":"volume is in use"}`, http.StatusConflict)
			return
		}
		delete(e.volumes, id)
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, `{"message":"not faked"}`, http.StatusNotImplemented)
	}
}

// execStart answers as the Engine does: a detached start with 200 and a JSON body on the connection, an attached one
// by taking the connection over.
func (e *Engine) execStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Detach bool `json:"Detach"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"message":"bad json"}`, http.StatusBadRequest)

		return
	}

	if req.Detach {
		writeJSON(w, http.StatusOK, map[string]any{"ID": "exec"})

		return
	}

	conn, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer conn.Close() //nolint:errcheck // test
	_, _ = conn.Write([]byte("HTTP/1.1 101 UPGRADED\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n"))
}

func (e *Engine) inUse(volume string) bool {
	for _, c := range e.containers {
		for _, v := range c.Volumes {
			if v == volume {
				return true
			}
		}
	}

	return false
}

func hasKey(m map[string]string, k string) bool {
	_, ok := m[k]
	return ok
}

// matches says labels carry every filter "key=value" of the request's filters.
func matches(r *http.Request, labels map[string]string) bool {
	raw := r.URL.Query().Get("filters")
	if raw == "" {
		return true
	}

	var filters map[string][]string
	if json.Unmarshal([]byte(raw), &filters) != nil {
		return false
	}

	for _, f := range filters["label"] {
		k, v, hasValue := strings.Cut(f, "=")
		got, ok := labels[k]
		if !ok || (hasValue && got != v) {
			return false
		}
	}

	return true
}

func (e *Engine) listContainers(w http.ResponseWriter, r *http.Request) {
	out := []map[string]any{}
	for _, c := range e.containers {
		if !matches(r, c.Labels) {
			continue
		}

		mounts := []map[string]any{}
		for _, v := range c.Volumes {
			mounts = append(mounts, map[string]any{"Type": "volume", "Name": v})
		}

		item := map[string]any{"Id": c.ID, "Labels": c.Labels, "Mounts": mounts}
		if r.URL.Query().Get("size") == "1" {
			item["SizeRw"] = c.SizeRw
		}
		out = append(out, item)
	}

	writeJSON(w, http.StatusOK, out)
}

func (e *Engine) listNetworks(w http.ResponseWriter, r *http.Request) {
	out := []map[string]any{}
	for _, n := range e.networks {
		if matches(r, n.Labels) {
			out = append(out, map[string]any{"Id": n.ID, "Labels": n.Labels})
		}
	}

	writeJSON(w, http.StatusOK, out)
}

func (e *Engine) listVolumes(w http.ResponseWriter, r *http.Request) {
	out := []map[string]any{}
	for _, v := range e.volumes {
		if matches(r, v.Labels) {
			out = append(out, map[string]any{"Name": v.Name, "Labels": v.Labels})
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{"Volumes": out})
}

func (e *Engine) df(w http.ResponseWriter) {
	e.measured++

	out := []map[string]any{}
	for _, v := range e.volumes {
		out = append(out, map[string]any{"Name": v.Name, "Labels": v.Labels, "UsageData": map[string]any{"Size": v.Size}})
	}

	writeJSON(w, http.StatusOK, map[string]any{"Volumes": out})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		panic(err)
	}
}
