// Package evalkit is the runner every prompt eval shares (issue #945): the model gateway's client, a scene played
// against a model with tools whose results are scripted, samples with a third on disagreement, a blind judge, the
// cases' files, the flags, the role routing the models are read from, and the results and baseline files. Its shape
// is t3code's evals/ (a runner, cases as data, --model, --case, --samples, --baseline, --out; README.md there);
// the samples and the ALWAYS/USUALLY marks are gemini-cli's (evals/README.md).
package evalkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// Environment of a live run: the gateway and the key every model is called with (a Dispatch's key reaches every
// gateway model, docs/internals/model-gateway.md, issue #2400).
const (
	EnvGatewayURL = "HYPOMNEMA_GATEWAY_URL"
	EnvGatewayKey = "HYPOMNEMA_GATEWAY_KEY"
)

// ErrNoGateway is returned when a live run has no gateway to call.
var ErrNoGateway = errors.New(EnvGatewayURL + " and " + EnvGatewayKey + " are required for a live run")

// Gateway calls Hypomnema's model gateway.
type Gateway struct {
	URL  string
	Key  string
	HTTP *http.Client
}

// GatewayFromEnv is the gateway named by the environment.
func GatewayFromEnv() (Gateway, error) {
	g := Gateway{URL: os.Getenv(EnvGatewayURL), Key: os.Getenv(EnvGatewayKey)}
	if g.URL == "" || g.Key == "" {
		return Gateway{}, ErrNoGateway
	}

	return g, nil
}

func (g Gateway) client() *http.Client {
	if g.HTTP != nil {
		return g.HTTP
	}

	return &http.Client{Timeout: 15 * time.Minute}
}

// Post sends body to path on the gateway and returns the answer of a 200.
func (g Gateway) Post(ctx context.Context, path string, body []byte) ([]byte, error) {
	endpoint := strings.TrimRight(g.URL, "/") + path

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+g.Key)

	resp, err := g.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != http.StatusOK {
		snippet := string(respBody)
		if len(snippet) > 300 {
			snippet = snippet[:300]
		}

		return nil, fmt.Errorf("the gateway answered %d: %s", resp.StatusCode, snippet)
	}

	return respBody, nil
}

// Message is one message of an OpenAI chat completion. An assistant message keeps the reasoning it came with and
// sends it back, as pi does on the Bots' chat path (pi-ai api/openai-completions.js:937-982): reasoning_details
// carries Claude's signed thinking through the gateway (issue #2528), reasoning_content another vendor's.
type Message struct {
	Role             string          `json:"role"`
	Content          string          `json:"content"`
	ReasoningContent string          `json:"reasoning_content,omitempty"`
	ReasoningDetails json.RawMessage `json:"reasoning_details,omitempty"`
	ToolCalls        []ToolCall      `json:"tool_calls,omitempty"`
	ToolCallID       string          `json:"tool_call_id,omitempty"`
	Name             string          `json:"name,omitempty"`
	// Image is a picture sent after the content, as a data URL.
	Image string `json:"-"`
}

// MarshalJSON writes the message, its content as a text and an image part when it has a picture.
func (m Message) MarshalJSON() ([]byte, error) {
	type plain Message
	if m.Image == "" {
		return json.Marshal(plain(m))
	}

	return json.Marshal(struct {
		plain

		Content []any `json:"content"`
	}{plain(m), []any{
		map[string]any{"type": "text", "text": m.Content},
		map[string]any{"type": "image_url", "image_url": map[string]any{"url": m.Image}},
	}})
}

// ToolCall is a model's call of a tool, as the chat completion gives it.
type ToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// Tool is a tool the model is given: its name, description and JSON schema.
type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

type chatTool struct {
	Type     string `json:"type"`
	Function Tool   `json:"function"`
}

type chatRequest struct {
	Model           string     `json:"model"`
	Messages        []Message  `json:"messages"`
	Tools           []chatTool `json:"tools,omitempty"`
	MaxTokens       int        `json:"max_tokens,omitempty"`
	ReasoningEffort string     `json:"reasoning_effort,omitempty"`
}

// Usage is what a call or a run spent: tokens, and its cost in US dollars at the vendor's API prices.
type Usage struct {
	PromptTokens       int     `json:"prompt_tokens"`
	CompletionTokens   int     `json:"completion_tokens"`
	CachedTokens       int     `json:"cached_tokens,omitempty"`
	CacheWriteTokens   int     `json:"cache_write_tokens,omitempty"`
	CacheWrite1hTokens int     `json:"cache_write_1h_tokens,omitempty"`
	CostUSD            float64 `json:"cost_usd"`
}

// Add adds u2 to u.
func (u *Usage) Add(u2 Usage) {
	u.PromptTokens += u2.PromptTokens
	u.CompletionTokens += u2.CompletionTokens
	u.CachedTokens += u2.CachedTokens
	u.CacheWriteTokens += u2.CacheWriteTokens
	u.CacheWrite1hTokens += u2.CacheWrite1hTokens
	u.CostUSD += u2.CostUSD
}

type chatUsage struct {
	PromptTokens        int      `json:"prompt_tokens"`
	CompletionTokens    int      `json:"completion_tokens"`
	Cost                *float64 `json:"cost"`
	CacheCreationTokens int      `json:"cache_creation_input_tokens"`
	PromptTokensDetails struct {
		CachedTokens              int `json:"cached_tokens"`
		CacheCreationTokenDetails *struct {
			Ephemeral1hInputTokens int `json:"ephemeral_1h_input_tokens"`
		} `json:"cache_creation_token_details"`
	} `json:"prompt_tokens_details"`
}

type chatResponse struct {
	Choices []struct {
		Message      Message `json:"message"`
		FinishReason string  `json:"finish_reason"`
	} `json:"choices"`
	Usage chatUsage `json:"usage"`
}

// Chat asks model for the next message after messages, with tools.
func (g Gateway) Chat(ctx context.Context, m Model, messages []Message, tools []Tool) (Message, Usage, error) {
	req := chatRequest{Model: m.ID(), Messages: messages, MaxTokens: 8192, ReasoningEffort: m.Effort}
	for _, t := range tools {
		req.Tools = append(req.Tools, chatTool{Type: "function", Function: t})
	}

	body, err := json.Marshal(req)
	if err != nil {
		return Message{}, Usage{}, err
	}

	raw, err := g.Post(ctx, "/v1/chat/completions", body)
	if err != nil {
		return Message{}, Usage{}, err
	}

	var resp chatResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return Message{}, Usage{}, fmt.Errorf("reading the gateway's answer: %w", err)
	}

	if len(resp.Choices) == 0 {
		return Message{}, Usage{}, errors.New("the gateway's answer has no choice")
	}

	return resp.Choices[0].Message, usageOf(m, resp.Usage), nil
}
