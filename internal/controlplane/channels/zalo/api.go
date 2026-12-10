package zalo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// The Zalo Bot API (https://bot.zapps.me/docs), as OpenClaw's client calls it (extensions/zalo/src/api.ts): a POST of
// JSON to <base>/bot<token>/<method>, answered {ok, result, error_code, description}. The token is in the address, so
// an error never carries the address: what net/http says about a request is cut to its cause.

// DefaultAPIBase is the Bot API's address (OpenClaw api.ts ZALO_API_BASE).
const DefaultAPIBase = "https://bot-api.zaloplatforms.com"

const (
	// requestTimeout bounds a call (OpenClaw timeouts.ts ZALO_DEFAULT_REQUEST_TIMEOUT_MS).
	requestTimeout = 30 * time.Second
	// pollSeconds is how long a getUpdates waits for an update (OpenClaw api.ts getUpdates; MemoryOS MEM-263).
	pollSeconds = 30
	// maxAnswer bounds an answer read.
	maxAnswer = 1 << 20
)

// apiError is the Bot API refusing a call.
type apiError struct {
	Method      string
	Code        int
	Description string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("zalo %s: %d %s", e.Method, e.Code, e.Description)
}

// noUpdate says a getUpdates answered that nothing waits: 408 (OpenClaw api.ts isPollingTimeout).
func noUpdate(err error) bool {
	var ae *apiError

	return errors.As(err, &ae) && ae.Code == http.StatusRequestTimeout
}

// client calls the Bot API as one bot.
type client struct {
	base  string
	token string
	http  *http.Client
}

// call calls a method with body as JSON and reads its result into out, when out is not nil.
func (c *client) call(ctx context.Context, method string, body, out any, timeout time.Duration) error {
	payload := []byte("{}")

	if body != nil {
		var err error

		if payload, err = json.Marshal(body); err != nil {
			return fmt.Errorf("zalo %s: %w", method, err)
		}
	}

	return c.post(ctx, method, "application/json", payload, out, timeout)
}

// post posts a method's payload of a content type and reads its result into out, when out is not nil.
func (c *client) post(ctx context.Context, method, contentType string, payload []byte, out any,
	timeout time.Duration,
) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/bot"+c.token+"/"+method,
		bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("zalo %s: the request could not be made", method)
	}

	req.Header.Set("Content-Type", contentType)

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("zalo %s: %w", method, withoutAddress(err))
	}
	defer resp.Body.Close() //nolint:errcheck // Read to its end or bounded; nothing to report.

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if err != nil {
		return fmt.Errorf("zalo %s: reading the answer: %w", method, withoutAddress(err))
	}

	var answer struct {
		OK          bool            `json:"ok"`
		Result      json.RawMessage `json:"result"`
		ErrorCode   int             `json:"error_code"`
		Description string          `json:"description"`
	}

	if err := json.Unmarshal(raw, &answer); err != nil {
		return &apiError{Method: method, Code: resp.StatusCode, Description: http.StatusText(resp.StatusCode)}
	}

	if !answer.OK || resp.StatusCode >= http.StatusBadRequest {
		code := answer.ErrorCode
		if code == 0 {
			code = resp.StatusCode
		}

		return &apiError{Method: method, Code: code, Description: oneLine(answer.Description)}
	}

	if out == nil || len(answer.Result) == 0 {
		return nil
	}

	if err := json.Unmarshal(answer.Result, out); err != nil {
		return fmt.Errorf("zalo %s: reading the result: %w", method, err)
	}

	return nil
}

// withoutAddress is what net/http says of a request, without the address, which holds the token.
func withoutAddress(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}

	return err
}

// oneLine is what Zalo says, on one line and bounded.
func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200]) + "…"
	}

	return s
}

// botInfo is what getMe answers (MemoryOS MEM-263, what a real bot showed: id, account_name, display_name).
type botInfo struct {
	ID          string `json:"id"`
	AccountName string `json:"account_name"`
	DisplayName string `json:"display_name"`
}

// name is the bot's name as members type it after @: its display name (MemoryOS MEM-263).
func (b botInfo) name() string {
	if strings.TrimSpace(b.DisplayName) != "" {
		return strings.TrimSpace(b.DisplayName)
	}

	return strings.TrimSpace(b.AccountName)
}

func (c *client) getMe(ctx context.Context) (botInfo, error) {
	var b botInfo
	if err := c.call(ctx, "getMe", nil, &b, requestTimeout); err != nil {
		return botInfo{}, err
	}

	if b.ID == "" {
		return botInfo{}, errors.New("zalo getMe: the answer names no bot")
	}

	return b, nil
}

// update is one update (OpenClaw message-schema.ts webhookUpdateSchema).
type update struct {
	EventName string       `json:"event_name"`
	Message   *zaloMessage `json:"message"`
}

// zaloMessage is a message an update carries (OpenClaw message-schema.ts webhookMessageSchema; MemoryOS MEM-263: a
// photo has photo_url and caption).
type zaloMessage struct {
	MessageID string `json:"message_id"`
	From      struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		DisplayName string `json:"display_name"`
		IsBot       bool   `json:"is_bot"`
	} `json:"from"`
	Chat struct {
		ID       string `json:"id"`
		ChatType string `json:"chat_type"`
	} `json:"chat"`
	Text     string `json:"text"`
	PhotoURL string `json:"photo_url"`
	Caption  string `json:"caption"`
}

// getUpdates waits for the next update: Zalo answers one update a call, not a list (OpenClaw api.ts getUpdates).
// An update without a message, Message nil, says none came.
func (c *client) getUpdates(ctx context.Context) (update, error) {
	var u update

	err := c.call(ctx, "getUpdates", map[string]string{"timeout": fmt.Sprint(pollSeconds)}, &u,
		(pollSeconds+5)*time.Second)
	if noUpdate(err) {
		return update{}, nil
	}

	return u, err
}

func (c *client) setWebhook(ctx context.Context, address, secret string) error {
	return c.call(ctx, "setWebhook", map[string]string{"url": address, "secret_token": secret}, nil, requestTimeout)
}

func (c *client) deleteWebhook(ctx context.Context) error {
	return c.call(ctx, "deleteWebhook", nil, nil, requestTimeout)
}

// sent is what a send answers.
type sent struct {
	MessageID string `json:"message_id"`
}

func (c *client) sendMessage(ctx context.Context, chatID, text string) (string, error) {
	var s sent
	// Zalo shows bold, italics and lists of Markdown, and a link as typed with its address made tappable (MemoryOS
	// MEM-263, what a real bot showed).
	err := c.call(ctx, "sendMessage", map[string]string{"chat_id": chatID, "text": text, "parse_mode": "markdown"},
		&s, requestTimeout)

	return s.MessageID, err
}

// sendPhoto uploads a photo as multipart/form-data, its file in the field photo, which needs no address Zalo can
// reach and takes up to 10 MB, against 2 MB by a link (https://docs.zaloplatforms.com/docs/BOT/apis/sendPhoto).
func (c *client) sendPhoto(ctx context.Context, chatID, name string, photo []byte) error {
	var body bytes.Buffer

	form := multipart.NewWriter(&body)
	if err := form.WriteField("chat_id", chatID); err != nil {
		return fmt.Errorf("zalo sendPhoto: %w", err)
	}

	part, err := form.CreateFormFile("photo", name)
	if err == nil {
		_, err = part.Write(photo)
	}

	if err == nil {
		err = form.Close()
	}

	if err != nil {
		return fmt.Errorf("zalo sendPhoto: %w", err)
	}

	return c.post(ctx, "sendPhoto", form.FormDataContentType(), body.Bytes(), nil, 2*requestTimeout)
}

func (c *client) typing(ctx context.Context, chatID string) error {
	return c.call(ctx, "sendChatAction", map[string]string{"chat_id": chatID, "action": "typing"}, nil, typingTimeout)
}
