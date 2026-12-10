package modelgateway_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
)

// parkedEgress records one Park call made against fakeEgress.
type parkedEgress struct {
	provider string
	node     string
	until    time.Time
	code     modelgateway.CoolingCode
	reason   string
}

// fakeEgress is a node pool in the test: it names a node and dials the target through it (or fails).
type fakeEgress struct {
	node    string
	err     error
	dials   atomic.Int64
	exclude []map[string]bool
	free    []string
	// nodes names each account's node when the accounts differ; down holds the nodes that cannot be dialed now.
	nodes  map[string]string
	mu     sync.Mutex
	down   map[string]bool
	parked []parkedEgress
}

func (e *fakeEgress) setDown(node string, down bool) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.down == nil {
		e.down = map[string]bool{}
	}

	e.down[node] = down
}

func (e *fakeEgress) NodeForAccount(_ context.Context, _, _, account string) (string, error) {
	if node, ok := e.nodes[account]; ok {
		return node, nil
	}

	return e.node, nil
}

func (e *fakeEgress) NodeForFree(_ context.Context, _ string, excluded map[string]bool) (string, error) {
	e.exclude = append(e.exclude, excluded)
	if len(e.free) == 0 {
		return "", nil
	}

	for _, node := range e.free {
		if !excluded[node] {
			return node, nil
		}
	}

	return "", nil
}

func (e *fakeEgress) Dial(ctx context.Context, node, addr string) (net.Conn, error) {
	e.dials.Add(1)

	if e.err != nil {
		return nil, e.err
	}

	e.mu.Lock()
	down := e.down[node]
	e.mu.Unlock()

	if down {
		return nil, errors.New("node " + node + " is not connected")
	}

	return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
}

func (e *fakeEgress) Park(
	_ context.Context, provider, node string, until time.Time, code modelgateway.CoolingCode, reason string,
) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.parked = append(e.parked, parkedEgress{
		provider: provider, node: node, until: until, code: code, reason: reason,
	})

	return nil
}

func (e *fakeEgress) parkedCalls() []parkedEgress {
	e.mu.Lock()
	defer e.mu.Unlock()

	out := make([]parkedEgress, len(e.parked))
	copy(out, e.parked)

	return out
}

// Scenario: an account's request leaves through its node, and a node that cannot be reached cools the account and
// never falls back to the control plane's own address (issue #1825).
func TestAnAccountsRequestLeavesThroughItsNode(t *testing.T) {
	t.Parallel()

	backend, got := claudeBackend(t, stream(claudeHello...))
	pool := &fakeEgress{node: "node_a"}
	g := newClaudeGateway(t, backend, &accounts{}, func(cfg *modelgateway.Config) { cfg.Egress = pool })

	status, _, body := g.call(t, g.key, askClaude+`,"stream":true}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Positive(t, pool.dials.Load(), "the request was dialed through the node")
	_, sent := got.last(t)
	assert.NotEmpty(t, sent, "the backend saw it")
}

// Scenario (issue #1950): the only account's node is down. The request ends with the gateway's own answer, a 429
// that asks to retry in about 30 s, nothing reaches the provider directly, and the account is not cooled.
func TestAnUnreachableNodeNeitherCoolsTheAccountNorGoesDirect(t *testing.T) {
	t.Parallel()

	backend, got := claudeBackend(t, stream(claudeHello...))
	pool := &fakeEgress{node: "node_a", err: errors.New("node gone")}
	accounts := &accounts{}
	g := newClaudeGateway(t, backend, accounts, func(cfg *modelgateway.Config) { cfg.Egress = pool })

	status, headers, body := g.call(t, g.key, askClaude+`,"stream":true}`)
	require.Equal(t, http.StatusTooManyRequests, status, body)

	wait, err := strconv.Atoi(headers.Get("Retry-After"))
	require.NoError(t, err, headers)
	assert.InDelta(t, 30, wait, 2, "the rest is the transient cooldown")

	got.mu.Lock()
	reached := len(got.bodies)
	got.mu.Unlock()
	assert.Zero(t, reached, "nothing reached the provider directly")
	assert.Empty(t, accounts.cooled, "the account is not cooled: the node failed, not it")
}

// Scenario (issue #1950): account A's node is down, account B's is up. B answers, A is not cooled, and once A's node
// is back the next request uses A again.
func TestAnAccountOnADownNodeIsSkippedNotParked(t *testing.T) {
	t.Parallel()

	backend, _ := claudeBackend(t, stream(claudeHello...))
	pool := &fakeEgress{nodes: map[string]string{"acc_1": "node_a", "acc_2": "node_b"}}
	pool.setDown("node_a", true)

	accounts := &accounts{ids: []string{"acc_1", "acc_2"}}
	g := newClaudeGateway(t, backend, accounts, func(cfg *modelgateway.Config) { cfg.Egress = pool })

	status, _, body := g.call(t, g.key, askClaude+`,"stream":true}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Empty(t, accounts.cooled, "A is not cooled")

	pool.setDown("node_a", false)

	before := pool.dials.Load()
	status, _, body = g.call(t, g.key, askClaude+`,"stream":true}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, before+1, pool.dials.Load(), "one dial, and it succeeded on A's node")
	assert.Empty(t, accounts.cooled)
}

// Scenario: a free provider's 429 parks that node for that provider and the same request retries the next node; the
// answer comes back with no account involved.
func TestAFreeTierRefusalRetriesTheNextNodeInTheSameRequest(t *testing.T) {
	t.Parallel()

	var hits atomic.Int64

	relay := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxy, _ := url.Parse(r.Header.Get("X-Opencode-Relay-Proxy"))

		n := hits.Add(1)
		if n == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":"FreeUsageLimitError","message":"free usage limit"}}`))

			return
		}

		assert.NotNil(t, proxy, "the relay got the node's proxy")
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	})

	pool := &fakeEgress{free: []string{"node_a", "node_b"}}
	g := newFreeGateway(t, relay, func(cfg *modelgateway.Config) {
		cfg.Egress = pool
		cfg.EgressRelayProxy = func(node string) string { return "http://" + node + ":pass@127.0.0.1:1" }
	})

	ask := `{"model":"opencode-free/hy4-flash-free","messages":[{"role":"user","content":"hi"}],"stream":true}`
	status, _, body := g.call(t, g.key, ask)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, int64(2), hits.Load())
}

// Scenario (issue #2555): the Bun relay answers 502 "relay upstream failure" for one dead egress node (both with
// the X-Opencode-Relay-Error header and without it for legacy relays). The adapter parks that node for 5 minutes,
// logs the failing node without the proxy URL, retries the next node in the same request, and leaves the model's
// circuit breaker unchanged.
func TestRelayUpstreamFailureParksNodeRetriesNextAndLeavesBreakerUnchanged(t *testing.T) {
	t.Parallel()

	for name, setHeader := range map[string]bool{
		"with_relay_error_header": true,
		"legacy_body_fallback":    false,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var hits atomic.Int64

			relay := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				proxy, err := url.Parse(r.Header.Get("X-Opencode-Relay-Proxy"))
				assert.NoError(t, err)
				hits.Add(1)

				if proxy != nil && proxy.User != nil && proxy.User.Username() == "node_dead" {
					if setHeader {
						w.Header().Set("X-Opencode-Relay-Error", "transport")
					}
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusBadGateway)
					_, _ = w.Write([]byte(`{"error":"relay upstream failure"}`))

					return
				}

				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"}}]}\n\n"))
				_, _ = w.Write([]byte("data: [DONE]\n\n"))
			})

			pool := &fakeEgress{free: []string{"node_dead", "node_live"}}
			g := newFreeGateway(t, relay, func(cfg *modelgateway.Config) {
				cfg.Egress = pool
				cfg.EgressRelayProxy = func(node string) string {
					return "http://" + node + ":secret-proxy-pass@127.0.0.1:1"
				}
			})

			ask := `{"model":"opencode-free/hy4-flash-free","messages":[{"role":"user","content":"hi"}],"stream":true}`
			before := time.Now()
			status, _, body := g.call(t, g.key, ask)
			require.Equal(t, http.StatusOK, status, body)
			assert.Equal(t, int64(2), hits.Load(), "retried on node_live after node_dead failed")

			parked := pool.parkedCalls()
			require.Len(t, parked, 1, "node_dead was parked")
			assert.Equal(t, "opencode-free", parked[0].provider)
			assert.Equal(t, "node_dead", parked[0].node)
			assert.InDelta(t, (5 * time.Minute).Seconds(), parked[0].until.Sub(before).Seconds(), 5,
				"parked for 5 minutes (egressDeadCooldown)")

			assert.Empty(t, g.server.ListModelBreakers(), "model circuit breaker is unchanged")

			logged := g.logs.String()
			assert.Contains(t, logged, `"event":"modelgateway.egress_node_parked"`)
			assert.Contains(t, logged, `"provider":"opencode-free"`)
			assert.Contains(t, logged, `"node_id":"node_dead"`)
			assert.NotContains(t, logged, "secret-proxy-pass", "proxy URL/password must never be logged")
		})
	}
}

// Scenario (issue #2555, control): a 502 from OpenCode itself, passed through the relay without
// X-Opencode-Relay-Error and without the relay's error body, must NOT park the node.
func TestOpenCode502DoesNotParkNode(t *testing.T) {
	t.Parallel()

	var hits atomic.Int64

	relay := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":{"type":"server_error","message":"opencode upstream bad gateway"}}`))
	})

	pool := &fakeEgress{free: []string{"node_a", "node_b"}}
	g := newFreeGateway(t, relay, func(cfg *modelgateway.Config) {
		cfg.Egress = pool
		cfg.EgressRelayProxy = func(node string) string { return "http://" + node + ":pass@127.0.0.1:1" }
	})

	ask := `{"model":"opencode-free/hy4-flash-free","messages":[{"role":"user","content":"hi"}],"stream":true}`
	status, _, body := g.call(t, g.key, ask)
	require.Equal(t, http.StatusBadGateway, status, body)
	assert.Equal(t, int64(1), hits.Load(), "OpenCode's own 502 is not retried on another node")
	assert.Empty(t, pool.parkedCalls(), "OpenCode's own 502 must not park the node")
}
