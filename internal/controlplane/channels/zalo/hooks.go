package zalo

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"sync"
	"time"
)

// What the control plane serves: each Channel's webhook, to Zalo (OpenClaw extensions/zalo/src/monitor.webhook.ts),
// and the files its bot links, to the people it sends them to, since the Bot API sends no file but a photo.

const (
	// EventsPath is where Zalo posts a Channel's updates: EventsPath + the Channel's name.
	EventsPath = "/api/v1/channels/zalo/events/"
	// FilesPath is where a file the bot links is fetched: FilesPath + its token.
	FilesPath = "/api/v1/channels/zalo/files/"
	// checkHeader carries the webhook's secret (https://bot.zapps.me/docs/apis/setWebhook/).
	checkHeader = "X-Bot-Api-Secret-Token"
	// maxUpdate bounds an update's body (MemoryOS MEM-263: 64 KB).
	maxUpdate = 64 << 10
	// fileHosted is how long a file's link works for the people it is sent to. No reference links a file the Bot
	// API cannot send; a day is how long the Channels remember a message they took (channels.forgetAfter).
	fileHosted = 24 * time.Hour
	// maxHosted and maxHostedBytes bound the files kept to be fetched, the oldest dropped first (OpenClaw
	// outbound-media.ts ZALO_OUTBOUND_MEDIA_MAX_ENTRIES 64).
	maxHosted      = 64
	maxHostedBytes = 256 << 20
)

// hooks are the webhooks of the Channels that are open, by the Channel's name, and the files being hosted.
type hooks struct {
	now func() time.Time

	mu    sync.Mutex
	open  map[string]*hook
	files map[string]*hosted
	order []string
	bytes int
}

// hook is one Channel's webhook: the secret made for its opening, kept in memory only (MemoryOS MEM-263), and what
// takes an update.
type hook struct {
	secret []byte
	take   func(update)
}

// hosted is a file kept to be fetched until it expires.
type hosted struct {
	name    string
	mime    string
	data    []byte
	expires time.Time
}

func newHooks(now func() time.Time) *hooks {
	return &hooks{now: now, open: map[string]*hook{}, files: map[string]*hosted{}}
}

// token is 32 random bytes in base64url, as an artifact link's token is (orchestration/artifactshares.go).
func token() string {
	raw := make([]byte, 32)
	_, _ = rand.Read(raw) // crypto/rand.Read never fails (Go 1.24).

	return base64.RawURLEncoding.EncodeToString(raw)
}

// listen makes a Channel's webhook with a new secret, replacing the one it had, and answers the secret.
func (h *hooks) listen(channel string, take func(update)) string {
	secret := token()

	h.mu.Lock()
	h.open[channel] = &hook{secret: []byte(secret), take: take}
	h.mu.Unlock()

	return secret
}

// close forgets a Channel's webhook, when it is still the one made with secret.
func (h *hooks) close(channel, secret string) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if hk := h.open[channel]; hk != nil && string(hk.secret) == secret {
		delete(h.open, channel)
	}
}

// ServeEvents takes an update Zalo posts to a Channel's webhook. The secret is checked, in constant time, before the
// body is read (MemoryOS MEM-263; OpenClaw monitor.webhook.ts safeEqualSecret, 401 for a wrong one); the update is
// answered 200 once the Channels have kept its message, so one Zalo posts again is answered once.
func (h *hooks) ServeEvents(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	hk := h.open[r.PathValue("channel")]
	h.mu.Unlock()

	if hk == nil {
		http.NotFound(w, r)

		return
	}

	if subtle.ConstantTimeCompare([]byte(r.Header.Get(checkHeader)), hk.secret) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)

		return
	}

	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxUpdate))
	if err != nil {
		http.Error(w, "the update is too large", http.StatusRequestEntityTooLarge)

		return
	}

	u, ok := updateOf(raw)
	if !ok {
		http.Error(w, "not an update", http.StatusBadRequest)

		return
	}

	hk.take(u)
	w.WriteHeader(http.StatusOK)
}

// updateOf reads an update, which Zalo may post inside the envelope a call answers (OpenClaw message-schema.ts
// webhookEnvelopeSchema).
func updateOf(raw []byte) (update, bool) {
	var envelope struct {
		OK     bool    `json:"ok"`
		Result *update `json:"result"`
	}

	if err := json.Unmarshal(raw, &envelope); err == nil && envelope.OK && envelope.Result != nil &&
		envelope.Result.Message != nil {
		return *envelope.Result, true
	}

	var u update
	if err := json.Unmarshal(raw, &u); err != nil || u.Message == nil {
		return update{}, false
	}

	return u, true
}

// host keeps a file to be fetched for fileHosted, and answers its token.
func (h *hooks) host(name, mediaType string, data []byte) string {
	id := token()

	h.mu.Lock()
	defer h.mu.Unlock()

	h.dropExpired()
	h.files[id] = &hosted{name: name, mime: mediaType, data: data, expires: h.now().Add(fileHosted)}
	h.order = append(h.order, id)
	h.bytes += len(data)

	for len(h.order) > maxHosted || (h.bytes > maxHostedBytes && len(h.order) > 1) {
		h.drop(h.order[0])
	}

	return id
}

// dropExpired forgets the files whose time is up; h.mu is held.
func (h *hooks) dropExpired() {
	for _, id := range append([]string(nil), h.order...) {
		if f := h.files[id]; f != nil && !h.now().Before(f.expires) {
			h.drop(id)
		}
	}
}

// drop forgets a file; h.mu is held.
func (h *hooks) drop(id string) {
	if f := h.files[id]; f != nil {
		h.bytes -= len(f.data)
		delete(h.files, id)
	}

	for i, o := range h.order {
		if o == id {
			h.order = append(h.order[:i], h.order[i+1:]...)

			break
		}
	}
}

// ServeFiles answers a file the bot sent, by its token, until it expires.
func (h *hooks) ServeFiles(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	h.dropExpired()
	f := h.files[r.PathValue("file")]
	h.mu.Unlock()

	if f == nil {
		http.NotFound(w, r)

		return
	}

	w.Header().Set("Content-Type", f.mime)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")

	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": f.name}))
	_, _ = w.Write(f.data)
}
