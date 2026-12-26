package modelgateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// finishLength is the finish_reason of an answer that reached its output limit.
const finishLength = "length"

// CompleteStream is Complete told as it is written (issue #3006): the call is served as a streamed
// POST /v1/chat/completions (serveChat), so onText is told each piece of the answer's text, in order, and the whole
// text is returned at the end. body is a chat completion request; stream is the gateway's to set. An answer that
// fails or stops short is an error, a *CompletionError unless the caller's context ended it, whatever text was
// already told; it wraps ErrNoAccount too when the model has no account left, which trying again does not mend. No time
// limit is added to ctx's. onText runs on the caller's goroutine and holds back the provider's stream while it runs.
//
// A provider can quote what it was sent when it refuses it. Of a request with a picture, no word of the provider is
// recorded, logged or returned: the error keeps the status (issue #3006), as a benchmark key's records do (#2008).
func (s *Server) CompleteStream(
	ctx context.Context, keyID string, body []byte, onText func(text string),
) (string, error) {
	started := s.svc.clock.Now()

	req, err := parseChatRequest(body)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	req, err = req.streamed()
	if err != nil {
		return "", err
	}

	model, err := s.chatModel(ctx, req.model)
	if err != nil {
		return "", err
	}

	record := Usage{
		KeyID: keyID, Model: model.Name, serving: &model, Stream: true, started: started,
		Effort: requestEffort(body), Kind: RequestInternal,
	}

	account := &served{}
	callCtx := context.WithValue(withCaller(ctx), servedKey{}, account)

	pictured := req.hasPicture()
	if pictured {
		callCtx, record.omitErrorText = context.WithValue(callCtx, omitErrorTextKey{}, true), true
	}

	r, err := http.NewRequestWithContext(callCtx, http.MethodPost, "/v1/chat/completions", nil)
	if err != nil {
		return "", fmt.Errorf("building an in-process request: %w", err)
	}

	client := &textClient{ctx: ctx, header: http.Header{}, onText: onText}
	s.serveChat(client, r, req, model, Key{ID: keyID}, &record, account, nil)

	if record.Outcome == OutcomeOK && !client.streaming() {
		client.plainAnswer(&record)
	}

	account.fill(&record)
	s.recordInProcess(callCtx, &record, started)

	if pictured && record.Error != "" {
		record.Error = "a request with a picture failed"
	}

	switch record.Outcome {
	case OutcomeOK:
		if client.limited {
			return "", &CompletionError{Message: "the model's answer reached its output limit"}
		}

		return client.text.String(), nil
	case OutcomeClientGone:
		return "", ctx.Err()
	case OutcomeTruncated:
		return "", &CompletionError{Message: "the model's answer ended early: " + record.Error}
	case OutcomeTransportError:
		if record.Error == "" {
			record.Error = fmt.Sprintf("no provider of model %q could be reached", record.Model)
		}

		failed := &CompletionError{Message: record.Error}
		if record.noAccount {
			return "", fmt.Errorf("%w: %w", ErrNoAccount, failed)
		}

		return "", failed
	default:
		return "", &CompletionError{Status: client.status, Message: record.Error}
	}
}

// hasPicture says a message of the request has an image part.
func (r chatRequest) hasPicture() bool {
	var messages []struct {
		Content json.RawMessage `json:"content"`
	}

	if json.Unmarshal(r.fields["messages"], &messages) != nil {
		return false
	}

	for _, m := range messages {
		var parts []struct {
			Type string `json:"type"`
		}

		// Content that is a text is no list.
		_ = json.Unmarshal(m.Content, &parts)

		for _, p := range parts {
			if p.Type == "image_url" {
				return true
			}
		}
	}

	return false
}

// streamed is the request asking for a stream.
func (r chatRequest) streamed() (chatRequest, error) {
	r.fields["stream"] = json.RawMessage("true")

	raw, err := json.Marshal(r.fields)
	if err != nil {
		return chatRequest{}, fmt.Errorf("encoding the streamed request: %w", err)
	}

	r.raw, r.stream = raw, true

	return r, nil
}

// textClient is the chat route's client inside the control plane: it reads the answer as the route writes it. The
// route writes each event of a stream whole, in one call.
type textClient struct {
	//nolint:containedctx // Write has no context of its own, and lives no longer than the call.
	ctx    context.Context
	header http.Header
	status int
	onText func(string)
	text   strings.Builder
	// limited: the model stopped at its output limit, so the text is not its whole answer.
	limited bool
	// plain is an answer that is not an event stream: a refusal, or a provider's whole JSON completion.
	plain bytes.Buffer
}

func (c *textClient) Header() http.Header { return c.header }

func (c *textClient) WriteHeader(status int) { c.status = status }

// Flush lets the route see that what it wrote was delivered (delivered).
func (c *textClient) Flush() {}

func (c *textClient) streaming() bool {
	return c.status == http.StatusOK && c.header.Get("Content-Type") == "text/event-stream"
}

// Write fails once the caller's context has ended, as a write to a client that left does, so the route stops and
// nothing more is told.
func (c *textClient) Write(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}

	if !c.streaming() {
		return c.plain.Write(p)
	}

	for line := range bytes.Lines(p) {
		payload, ok := bytes.CutPrefix(line, []byte("data:"))
		if !ok {
			continue
		}

		var chunk struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
		}

		if json.Unmarshal(payload, &chunk) == nil && len(chunk.Choices) > 0 {
			c.tell(chunk.Choices[0].Delta.Content)
			c.limited = c.limited || chunk.Choices[0].FinishReason == finishLength
		}
	}

	return len(p), nil
}

func (c *textClient) tell(text string) {
	if text != "" {
		c.text.WriteString(text)
		c.onText(text)
	}
}

// plainAnswer tells a whole JSON completion as one piece. The route records one as ok however much of it came, so
// one that cannot be read is recorded as cut short, or as the caller leaving.
func (c *textClient) plainAnswer(record *Usage) {
	var answer struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}

	switch err := json.Unmarshal(c.plain.Bytes(), &answer); {
	case c.ctx.Err() != nil:
		record.Outcome = OutcomeClientGone
	case record.cut != nil:
		record.Outcome, record.Error = OutcomeTruncated, "the provider's answer ended before its length"
	case err != nil || len(answer.Choices) == 0:
		record.Outcome, record.Error = OutcomeTruncated, "the provider's answer is not a whole chat completion"
	default:
		c.tell(answer.Choices[0].Message.Content)
		c.limited = answer.Choices[0].FinishReason == finishLength
	}
}
