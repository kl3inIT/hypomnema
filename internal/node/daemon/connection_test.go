package daemon

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/node/statedb"
	"github.com/kl3inIT/hypomnema/internal/shared/nodeproto"
)

// Scenario (issue #2363): the desktop app's menu says whether its node is connected and, when not, why. The node is
// told of a hello that failed, of one the control plane answered, of the session that ended after it, and of the
// token the control plane refused, after which the node stops.
func TestTheNodeSaysWhenItConnectsAndWhy(t *testing.T) {
	t.Parallel()

	var hellos atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != nodeproto.PathHello {
			http.NotFound(w, r)

			return
		}

		switch hellos.Add(1) {
		case 1:
			http.Error(w, "starting", http.StatusServiceUnavailable)
		case 2:
			if err := json.NewEncoder(w).Encode(nodeproto.HelloResponse{NodeID: "nod_1"}); err != nil {
				t.Error(err)
			}
		default:
			http.Error(w, "revoked", http.StatusUnauthorized)
		}
	}))
	defer server.Close()

	db, err := statedb.Open(t.Context(), filepath.Join(t.TempDir(), "state.db"), time.Now)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })

	var (
		mu   sync.Mutex
		said []string
	)

	cfg := Config{URL: server.URL, Token: "t", WorktreeRoot: t.TempDir(), Connection: func(connected bool, err error) {
		mu.Lock()
		defer mu.Unlock()

		switch {
		case connected:
			said = append(said, "connected")
		case err != nil:
			said = append(said, "lost: "+err.Error())
		default:
			said = append(said, "lost")
		}
	}}

	err = New(cfg, db, nil, slog.New(slog.DiscardHandler)).Run(t.Context())
	require.ErrorIs(t, err, ErrUnauthorized)

	mu.Lock()
	defer mu.Unlock()

	require.Len(t, said, 4, strings.Join(said, "\n"))
	assert.Contains(t, said[0], "503")
	assert.Equal(t, "connected", said[1])
	assert.True(t, strings.HasPrefix(said[2], "lost"), said[2])
	assert.Equal(t, "lost: "+ErrUnauthorized.Error(), said[3])
}
