// Package dockerreap ends the Docker objects a Dispatch's worker made with it (issue #2593). The worker reaches the
// Docker Engine through a socket its shim serves (Proxy), which labels every container, network and volume created
// through it with the Dispatch and the node, as Testcontainers labels what a session creates with its session id
// (testcontainers-go internal/core/labels.go:38-44). A Reaper then removes what carries the labels of a Dispatch that
// ended, as Ryuk prunes by its session's label filter (moby-ryuk reaper.go:380-433, 673-700), and, when the node
// starts and on each cleanup pass, what carries the labels of a Dispatch the node no longer holds, as GitHub's runner
// removes its labeled containers at the next job's start (actions/runner ContainerOperationProvider.cs:74-90).
// Objects without both labels, the owner's and the node's own, are never touched.
package dockerreap

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// The labels a Dispatch's objects carry.
const (
	LabelDispatch = "hypomnema.dispatch"
	LabelNode     = "hypomnema.node"
)

// requestTimeout bounds one call to the Engine; Ryuk's RYUK_REQUEST_TIMEOUT defaults to 10s (moby-ryuk config.go), a
// forced removal of a running container takes longer when its stop is slow.
const requestTimeout = time.Minute

// Engine is a Docker Engine API reached on a unix socket.
type Engine struct {
	Socket string
	client *http.Client
}

// NewEngine is the Engine on socket.
func NewEngine(socket string) *Engine {
	return &Engine{Socket: socket, client: &http.Client{Transport: unixTransport(socket)}}
}

func unixTransport(socket string) *http.Transport {
	return &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
		DisableCompression: true,
		MaxIdleConns:       4,
		IdleConnTimeout:    30 * time.Second,
	}
}

// Container is a container as the Engine lists it.
type Container struct {
	ID     string            `json:"Id"`
	Labels map[string]string `json:"Labels"`
	SizeRw int64             `json:"SizeRw"`
	Mounts []Mount           `json:"Mounts"`
}

// Mount is one mount of a container; Name is a volume's.
type Mount struct {
	Type string `json:"Type"`
	Name string `json:"Name"`
}

// Network is a network as the Engine lists it.
type Network struct {
	ID     string            `json:"Id"`
	Labels map[string]string `json:"Labels"`
}

// Volume is a volume as the Engine lists it; Size is -1 when the Engine did not measure it.
type Volume struct {
	Name      string            `json:"Name"`
	Labels    map[string]string `json:"Labels"`
	UsageData *struct {
		Size int64 `json:"Size"`
	} `json:"UsageData"`
}

// StatusError is a status the Engine answered that is not a success.
type StatusError struct {
	Code    int
	Message string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("the Docker Engine answered %d: %s", e.Code, e.Message)
}

func status(err error, code int) bool {
	var s *StatusError
	return errors.As(err, &s) && s.Code == code
}

// Ping says whether the Engine answers.
func (e *Engine) Ping(ctx context.Context) error {
	return e.do(ctx, http.MethodGet, "/_ping", nil, nil)
}

// Containers lists every container, stopped ones too, that carries all of labels ("key=value"), with the size of its
// writable layer.
func (e *Engine) Containers(ctx context.Context, labels ...string) ([]Container, error) {
	var out []Container
	err := e.do(ctx, http.MethodGet, "/containers/json", query(labels, "all", "1", "size", "1"), &out)

	return out, err
}

// Networks lists the networks that carry all of labels.
func (e *Engine) Networks(ctx context.Context, labels ...string) ([]Network, error) {
	var out []Network
	err := e.do(ctx, http.MethodGet, "/networks", query(labels), &out)

	return out, err
}

// Volumes lists the volumes that carry all of labels.
func (e *Engine) Volumes(ctx context.Context, labels ...string) ([]Volume, error) {
	var out struct {
		Volumes []Volume `json:"Volumes"`
	}
	err := e.do(ctx, http.MethodGet, "/volumes", query(labels), &out)

	return out.Volumes, err
}

// VolumeSizes is each volume's size as the Engine measures it for `docker system df` (API 1.42 and later take the
// type; an older Engine measures images and containers too).
func (e *Engine) VolumeSizes(ctx context.Context) (map[string]int64, error) {
	var out struct {
		Volumes []Volume `json:"Volumes"`
	}
	if err := e.do(ctx, http.MethodGet, "/system/df", url.Values{"type": {"volume"}}, &out); err != nil {
		return nil, err
	}

	sizes := make(map[string]int64, len(out.Volumes))
	for _, v := range out.Volumes {
		if v.UsageData != nil && v.UsageData.Size > 0 {
			sizes[v.Name] = v.UsageData.Size
		}
	}

	return sizes, nil
}

// RemoveContainer stops and removes a container with its anonymous volumes, as `docker rm --force --volumes`, Ryuk
// (reaper.go:30) and act (pkg/container/docker_run.go:341-344) do; named volumes stay. One already gone is no error.
func (e *Engine) RemoveContainer(ctx context.Context, id string) error {
	err := e.do(ctx, http.MethodDelete, "/containers/"+url.PathEscape(id), url.Values{"force": {"1"}, "v": {"1"}}, nil)
	if status(err, http.StatusNotFound) {
		return nil
	}

	return err
}

// RemoveNetwork removes a network; one already gone is no error.
func (e *Engine) RemoveNetwork(ctx context.Context, id string) error {
	err := e.do(ctx, http.MethodDelete, "/networks/"+url.PathEscape(id), nil, nil)
	if status(err, http.StatusNotFound) {
		return nil
	}

	return err
}

// RemoveVolume removes a volume no container uses: unlike Ryuk, without force, so one a container of someone else's
// mounts stays. One already gone is no error.
func (e *Engine) RemoveVolume(ctx context.Context, name string) error {
	err := e.do(ctx, http.MethodDelete, "/volumes/"+url.PathEscape(name), nil, nil)
	if status(err, http.StatusNotFound) {
		return nil
	}

	return err
}

// volumeExists says the Engine has a volume of that name.
func (e *Engine) volumeExists(ctx context.Context, name string) (bool, error) {
	err := e.do(ctx, http.MethodGet, "/volumes/"+url.PathEscape(name), nil, nil)
	if status(err, http.StatusNotFound) {
		return false, nil
	}

	return err == nil, err
}

// volumeCreate is the body of a volume's create.
type volumeCreate struct {
	Name       string            `json:"Name"`
	Driver     string            `json:"Driver,omitempty"`
	DriverOpts map[string]string `json:"DriverOpts,omitempty"`
	Labels     map[string]string `json:"Labels"`
}

// createVolume creates a volume; the Engine answers one of that name already there with it, unchanged.
func (e *Engine) createVolume(ctx context.Context, v volumeCreate) error {
	return e.send(ctx, http.MethodPost, "/volumes/create", nil, v, nil)
}

// inspectLabels is a container's labels, from its inspection.
func (e *Engine) inspectLabels(ctx context.Context, id string) (map[string]string, error) {
	var out struct {
		Config struct {
			Labels map[string]string `json:"Labels"`
		} `json:"Config"`
	}
	err := e.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/json", nil, &out)

	return out.Config.Labels, err
}

func query(labels []string, pairs ...string) url.Values {
	q := url.Values{}
	for i := 0; i+1 < len(pairs); i += 2 {
		q.Set(pairs[i], pairs[i+1])
	}

	if len(labels) > 0 {
		filters, _ := json.Marshal(map[string][]string{"label": labels}) //nolint:errchkjson // strings only
		q.Set("filters", string(filters))
	}

	return q
}

func (e *Engine) do(ctx context.Context, method, path string, q url.Values, out any) error {
	return e.send(ctx, method, path, q, nil, out)
}

// send calls the Engine with in, when not nil, as the JSON body.
func (e *Engine) send(ctx context.Context, method, path string, q url.Values, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()

	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}

	u := url.URL{Scheme: "http", Host: "docker", Path: path, RawQuery: q.Encode()}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := e.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck // read-only body

	if resp.StatusCode/100 != 2 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		var msg struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(body, &msg) != nil || msg.Message == "" {
			msg.Message = strings.TrimSpace(string(body))
		}

		return &StatusError{Code: resp.StatusCode, Message: msg.Message}
	}

	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}

	return json.NewDecoder(resp.Body).Decode(out)
}
