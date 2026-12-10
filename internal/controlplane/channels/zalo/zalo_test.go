package zalo

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const botToken = "1234567890:zalo-token-never-printed"

// A call that cannot reach Zalo says why without its address, which holds the token (issue #2267).
func TestAFailedCallNeverCarriesTheToken(t *testing.T) {
	t.Parallel()

	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()

	c := client{base: gone.URL, token: botToken, http: gone.Client()}
	_, err := c.getMe(t.Context())
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "never-printed")
	assert.Contains(t, err.Error(), "zalo getMe")

	refusing := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.WriteHeader(http.StatusUnauthorized)
		_, _ = rw.Write([]byte(`{"ok":false,"error_code":401,"description":"Unauthorized"}`))
	}))
	t.Cleanup(refusing.Close)

	c = client{base: refusing.URL, token: botToken, http: refusing.Client()}
	_, err = c.getMe(t.Context())
	require.EqualError(t, err, "zalo getMe: 401 Unauthorized")
}

// A webhook's update larger than 64 KB is refused, and one the right secret posts is taken (MemoryOS MEM-263).
func TestAWebhookTakesOnlyABoundedUpdateWithItsSecret(t *testing.T) {
	t.Parallel()

	h := newHooks(time.Now)

	var (
		mu    sync.Mutex
		taken []string
	)

	secret := h.listen("zl", func(u update) {
		mu.Lock()
		taken = append(taken, u.Message.MessageID)
		mu.Unlock()
	})

	mux := http.NewServeMux()
	mux.HandleFunc("POST "+EventsPath+"{channel}", h.ServeEvents)

	post := func(channel, secret, body string) int {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, EventsPath+channel, strings.NewReader(body))
		req.Header.Set(checkHeader, secret)

		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		return rec.Code
	}

	update := `{"event_name":"message.text.received","message":{"message_id":"m1","chat":{"id":"u1"},"from":{"id":"u1"}}}`

	assert.Equal(t, http.StatusNotFound, post("other", secret, update), "a Channel with no webhook")
	assert.Equal(t, http.StatusUnauthorized, post("zl", secret+"x", update))
	assert.Equal(t, http.StatusRequestEntityTooLarge, post("zl", secret, strings.Repeat(" ", maxUpdate+1)))
	assert.Equal(t, http.StatusBadRequest, post("zl", secret, `{"event_name":"x"}`), "an update with no message")
	assert.Equal(t, http.StatusOK, post("zl", secret, `{"ok":true,"result":`+update+`}`), "inside its envelope")
	assert.Equal(t, http.StatusOK, post("zl", secret, update))

	mu.Lock()
	assert.Equal(t, []string{"m1", "m1"}, taken, "the Channels, not the webhook, take an update once")
	mu.Unlock()

	h.close("zl", "an older secret")
	assert.Equal(t, http.StatusOK, post("zl", secret, update), "closing an older opening keeps this one")
	h.close("zl", secret)
	assert.Equal(t, http.StatusNotFound, post("zl", secret, update))
}

// A file's link works for a day, then not (issue #2267).
func TestHostedFilesExpire(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC)

	var mu sync.Mutex

	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()

		return now
	}
	later := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	h := newHooks(clock)
	file := h.host("report.csv", "text/csv", []byte("a,b"))

	get := func(id string) (int, string) {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, FilesPath+id, nil)
		req.SetPathValue("file", id)

		rec := httptest.NewRecorder()
		h.ServeFiles(rec, req)

		return rec.Code, rec.Header().Get("Content-Disposition")
	}

	later(fileHosted - time.Minute)

	code, disposition := get(file)
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, `attachment; filename=report.csv`, disposition)

	later(time.Minute)

	code, _ = get(file)
	assert.Equal(t, http.StatusNotFound, code, "a file's link is gone after a day")

	for range maxHosted + 1 {
		h.host("f", "text/plain", bytes.Repeat([]byte("x"), 10))
	}

	h.mu.Lock()
	assert.Len(t, h.files, maxHosted, "the oldest file goes past the bound")
	h.mu.Unlock()
}
