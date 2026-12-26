package modelgateway_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
)

func textChunk(text string) string {
	return `data: {"choices":[{"index":0,"delta":{"content":"` + text + `"}}]}` + "\n\n"
}

const (
	roleChunk   = `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":""}}]}` + "\n\n"
	finishChunk = `data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n"
	usageChunk  = `data: {"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":5}}` + "\n\n"
	doneChunk   = "data: [DONE]\n\n"
)

// told collects the pieces of text a caller of CompleteStream is told.
type told []string

func (p *told) add(text string) { *p = append(*p, text) }

// Scenario (issue #3006): the control plane asks a chat model and is told each piece of text as it comes, then the
// whole of it. The first target is overloaded, so the next one answers. The call is recorded on the key as Complete's
// are, with its tokens and the time to its first token.
func TestCompleteStreamTellsTheTextInOrderFromTheTargetThatAnswers(t *testing.T) {
	t.Parallel()

	overloaded, first := provider(t, plain(http.StatusServiceUnavailable, `{"error":{"message":"overloaded"}}`))
	healthy, got := provider(t, stream(roleChunk, textChunk("hel"), textChunk("lo"), finishChunk, usageChunk, doneChunk))
	g := newChatGateway(t, modelgateway.Config{}, overloaded, healthy)
	keyID := keyOf(t, g)

	var pieces told

	text, err := g.server.CompleteStream(t.Context(), keyID, askModel("gpt"), pieces.add)
	require.NoError(t, err)
	assert.Equal(t, told{"hel", "lo"}, pieces)
	assert.Equal(t, "hello", text)
	assert.Equal(t, 1, first.calls())

	_, sent := got.last(t)
	assert.JSONEq(t, `{"model":"up-2","stream":true,"stream_options":{"include_usage":true},`+
		`"messages":[{"role":"user","content":"hi"}]}`, sent)

	u := g.lastUsage(t)
	assert.Equal(t, keyID, u.KeyID)
	assert.Equal(t, 2, u.Attempts)
	assert.Equal(t, int64(12), u.Tokens.Prompt)
	assert.Equal(t, int64(5), u.Tokens.Completion)
	assert.Equal(t, modelgateway.OutcomeOK, u.Outcome)
	assert.Equal(t, modelgateway.RequestInternal, u.Kind)
	assert.True(t, u.Stream)
	assert.NotNil(t, u.TTFT)
}

// Scenario (issue #3006): a stream that stops short is an error, not a whole answer, and once text was told the next
// target is not asked, whatever ended it. Nor is it after a first event with no text, as the chat route does not
// (first_event.go): that is an error too, never an empty answer.
func TestCompleteStreamEndsWithAnErrorWhenTheAnswerStopsShort(t *testing.T) {
	t.Parallel()

	errorFrame := `data: {"error":{"type":"server_error","message":"lost"}}` + "\n\n"

	for _, c := range []struct {
		name   string
		frames []string
		why    string
		told   told
	}{
		{"closed early", []string{textChunk("hel")}, "upstream closed before a finish reason or [DONE]", told{"hel"}},
		{"an error inside", []string{textChunk("hel"), errorFrame}, "server_error: lost", told{"hel"}},
		{"closed before any text", []string{roleChunk}, "upstream closed before a finish reason or [DONE]", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			cut, _ := provider(t, stream(c.frames...))
			spare, second := provider(t, stream(textChunk("other"), finishChunk, doneChunk))
			g := newChatGateway(t, modelgateway.Config{}, cut, spare)

			var pieces told

			text, err := g.server.CompleteStream(t.Context(), keyOf(t, g), askModel("gpt"), pieces.add)

			var failed *modelgateway.CompletionError
			require.ErrorAs(t, err, &failed)
			assert.Contains(t, failed.Message, c.why)
			assert.Empty(t, text)
			assert.Equal(t, c.told, pieces)
			assert.Zero(t, second.calls(), "no second target after the first event")

			u := g.lastUsage(t)
			assert.Equal(t, modelgateway.OutcomeTruncated, u.Outcome)
			assert.Equal(t, 1, u.Attempts)
			assert.Positive(t, u.Tokens.Prompt)
		})
	}
}

// Scenario (issue #3006): a translated answer (Codex's) is told the same way, and cut short it is an error.
func TestCompleteStreamOverATranslatedStream(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name    string
		events  []string
		outcome modelgateway.Outcome
	}{
		{"whole", helloEvents, modelgateway.OutcomeOK},
		{"cut short", helloEvents[:2], modelgateway.OutcomeTruncated},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			upstream := httptest.NewServer(stream(c.events...))
			t.Cleanup(upstream.Close)
			g := newCodexGateway(t, upstream, &accounts{})

			var pieces told

			text, err := g.server.CompleteStream(t.Context(), keyOf(t, g), askModel("sol"), pieces.add)
			if c.outcome == modelgateway.OutcomeOK {
				require.NoError(t, err)
				assert.Equal(t, "hello", text)
				assert.Equal(t, told{"hel", "lo"}, pieces)
			} else {
				require.Error(t, err)
				assert.Equal(t, told{"hel"}, pieces)
			}

			assert.Equal(t, c.outcome, g.lastUsage(t).Outcome)
		})
	}
}

// Scenario (issue #3006): no text comes: a refusal keeps its status and message, a gateway that reaches no provider
// says so, and a model the gateway does not serve or a body it cannot read is refused before any call.
func TestCompleteStreamEndsWithTheProvidersRefusal(t *testing.T) {
	t.Parallel()

	refusing, _ := provider(t, plain(http.StatusUnauthorized, `{"error":{"message":"bad key"}}`))
	g := newChatGateway(t, modelgateway.Config{}, refusing)
	keyID := keyOf(t, g)
	never := func(string) { t.Error("no text was sent") }

	// The provider that refused was given the request; below, none is.
	given := 0
	ctx := modelgateway.WithGiven(t.Context(), func() { given++ })

	_, err := g.server.CompleteStream(ctx, keyID, askModel("gpt"), never)

	var answered *modelgateway.CompletionError
	require.ErrorAs(t, err, &answered)
	assert.Equal(t, 1, given)
	assert.Equal(t, http.StatusUnauthorized, answered.Status)
	assert.Equal(t, "bad key", answered.Message)
	assert.Equal(t, modelgateway.OutcomeUpstreamError, g.lastUsage(t).Outcome)

	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()

	unreached := newChatGateway(t, modelgateway.Config{}, gone)
	_, err = unreached.server.CompleteStream(ctx, keyOf(t, unreached), askModel("gpt"), never)
	require.ErrorAs(t, err, &answered)
	assert.Zero(t, answered.Status)
	assert.Contains(t, answered.Message, "no provider")
	require.NotErrorIs(t, err, modelgateway.ErrNoAccount, "a provider that is down has its account")
	assert.Equal(t, modelgateway.OutcomeTransportError, unreached.lastUsage(t).Outcome)

	// Every account of a subscription resting is the gateway's 429, as Complete gives it.
	limited := httptest.NewServer(plain(http.StatusTooManyRequests, `{"error":{"message":"no"}}`))
	t.Cleanup(limited.Close)

	resting := newCodexGateway(t, limited, &accounts{})
	_, err = resting.server.CompleteStream(t.Context(), keyOf(t, resting), askModel("sol"), never)
	require.ErrorAs(t, err, &answered)
	assert.Equal(t, http.StatusTooManyRequests, answered.Status)
	assert.NotEmpty(t, answered.Message)
	assert.Equal(t, modelgateway.OutcomeNoAccount, resting.lastUsage(t).Outcome)
	require.NotErrorIs(t, err, modelgateway.ErrNoAccount, "it has one, which rests")

	_, err = g.server.CompleteStream(ctx, keyID, askModel("nope"), never)
	require.ErrorIs(t, err, modelgateway.ErrNotFound)
	assert.Equal(t, 1, given)

	_, err = g.server.CompleteStream(t.Context(), keyID, []byte(`[]`), never)
	require.ErrorIs(t, err, modelgateway.ErrInvalid)
}

// Scenario (issue #3006): no account of the model's provider is left. The caller is told so apart from a provider that
// is down; what an HTTP client is answered, and what is recorded, stay as they were.
func TestCompleteStreamSaysNoAccountIsLeft(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(stream(helloEvents...))
	t.Cleanup(upstream.Close)
	g := newCodexGateway(t, upstream, &accounts{none: true})

	_, err := g.server.CompleteStream(t.Context(), keyOf(t, g), askModel("sol"),
		func(string) { t.Error("no text was sent") })
	require.ErrorIs(t, err, modelgateway.ErrNoAccount)

	var answered *modelgateway.CompletionError
	require.ErrorAs(t, err, &answered)
	assert.Zero(t, answered.Status)
	assert.Equal(t, modelgateway.OutcomeTransportError, g.lastUsage(t).Outcome)
}

// Scenario (issue #3006): a provider that answers a streamed request with one JSON completion, which the chat route
// passes on as it came, is told as one piece; one that is not a whole completion is an error.
func TestCompleteStreamOfAPlainAnswer(t *testing.T) {
	t.Parallel()

	whole, _ := provider(t, plain(http.StatusOK, answer))
	g := newChatGateway(t, modelgateway.Config{}, whole)

	var pieces told

	text, err := g.server.CompleteStream(t.Context(), keyOf(t, g), askModel("gpt"), pieces.add)
	require.NoError(t, err)
	assert.Equal(t, "hello", text)
	assert.Equal(t, told{"hello"}, pieces)
	assert.Equal(t, modelgateway.OutcomeOK, g.lastUsage(t).Outcome)

	short, _ := provider(t, plain(http.StatusOK, partialJSON))
	s := newChatGateway(t, modelgateway.Config{}, short)
	_, err = s.server.CompleteStream(t.Context(), keyOf(t, s), askModel("gpt"), pieces.add)
	require.Error(t, err)
	assert.Equal(t, modelgateway.OutcomeTruncated, s.lastUsage(t).Outcome)
}

// Scenario (issue #3006, the review of #3007): a provider's plain answer ends before its Content-Length, though what
// came reads as a whole completion. The in-process caller is told it ended early and none of it as an answer; a client
// of the chat route gets what came, as before.
func TestCompleteStreamOfAPlainAnswerShortOfItsLength(t *testing.T) {
	t.Parallel()

	cut := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", strconv.Itoa(len(answer)+10))
		_, _ = io.WriteString(w, answer)
	}
	upstream, _ := provider(t, cut)
	g := newChatGateway(t, modelgateway.Config{}, upstream)

	var pieces told

	text, err := g.server.CompleteStream(t.Context(), keyOf(t, g), askModel("gpt"), pieces.add)

	var failed *modelgateway.CompletionError
	require.ErrorAs(t, err, &failed)
	assert.Contains(t, failed.Message, "ended early")
	assert.Empty(t, text)
	assert.Empty(t, pieces)
	assert.Equal(t, modelgateway.OutcomeTruncated, g.lastUsage(t).Outcome)
}

// Scenario (issue #3006): the model stops at its output limit, streamed or in one JSON answer: what it wrote is told,
// and the caller learns that it is not the whole answer. The provider did answer, so the call is recorded ok.
func TestCompleteStreamOfAnAnswerCutByItsOutputLimit(t *testing.T) {
	t.Parallel()

	for name, serve := range map[string]http.HandlerFunc{
		"streamed": stream(textChunk("hel"),
			`data: {"choices":[{"index":0,"delta":{},"finish_reason":"length"}]}`+"\n\n", doneChunk),
		"plain": plain(http.StatusOK, `{"choices":[{"message":{"content":"hel"},"finish_reason":"length"}]}`),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			upstream, _ := provider(t, serve)
			g := newChatGateway(t, modelgateway.Config{}, upstream)

			var pieces told

			text, err := g.server.CompleteStream(t.Context(), keyOf(t, g), askModel("gpt"), pieces.add)

			var failed *modelgateway.CompletionError
			require.ErrorAs(t, err, &failed)
			assert.Contains(t, failed.Message, "output limit")
			assert.Empty(t, text)
			assert.Equal(t, told{"hel"}, pieces)
			assert.Equal(t, modelgateway.OutcomeOK, g.lastUsage(t).Outcome)
		})
	}
}

// Scenario (issue #3006): a picture sent as an image part reaches the provider as an HTTP client's does.
func TestCompleteStreamSendsAPictureAsTheChatRouteDoes(t *testing.T) {
	t.Parallel()

	const messages = `"messages":[{"role":"user","content":[{"type":"text","text":"what is this?"},` +
		`{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgo="}}]}]`

	upstream, got := provider(t, stream(textChunk("a cat"), finishChunk, doneChunk))
	g := newChatGateway(t, modelgateway.Config{}, upstream)

	status, _, _ := g.call(t, g.key, `{"model":"gpt","stream":true,`+messages+`}`)
	require.Equal(t, http.StatusOK, status)
	_, fromClient := got.last(t)

	_, err := g.server.CompleteStream(t.Context(), keyOf(t, g), []byte(`{"model":"gpt",`+messages+`}`),
		func(string) {})
	require.NoError(t, err)
	_, inProcess := got.last(t)

	assert.JSONEq(t, fromClient, inProcess)
}

// Scenario (issue #3006): the providers of a request with a picture fail, each quoting what it was sent: one refuses it,
// one is overloaded, one breaks its stream off. The caller gets the status and none of their words, and nothing of the
// picture is in a log line or in any table of the database.
func TestCompleteStreamKeepsNothingOfAPicture(t *testing.T) {
	t.Parallel()

	const (
		marker = "UElDVFVSRS1NQVJLRVI"
		quoted = `{"error":{"code":"invalid_image","message":"cannot read data:image/png;base64,` + marker + `"}}`
	)

	body := []byte(`{"model":"gpt","messages":[{"role":"user","content":[{"type":"text","text":"what is this?"},` +
		`{"type":"image_url","image_url":{"url":"data:image/png;base64,` + marker + `"}}]}]}`)

	for _, c := range []struct {
		name   string
		answer http.HandlerFunc
		status int
	}{
		{"refused", plain(http.StatusBadRequest, quoted), http.StatusBadRequest},
		{"overloaded", plain(http.StatusServiceUnavailable, quoted), http.StatusServiceUnavailable},
		{"broken off", stream(textChunk("a"), "data: "+quoted+"\n\n"), 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			overloaded, _ := provider(t, plain(http.StatusServiceUnavailable, quoted))
			last, got := provider(t, c.answer)
			g := newChatGateway(t, modelgateway.Config{}, overloaded, last)

			var logs bytes.Buffer

			server := modelgateway.NewServer(g.svc, platform.NewLogger(&logs, platform.LogConfig{}, "test"),
				modelgateway.Config{})

			_, err := server.CompleteStream(t.Context(), keyOf(t, g), body, func(string) {})

			failed, ok := errors.AsType[*modelgateway.CompletionError](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, c.status, failed.Status)
			assert.NotContains(t, err.Error(), marker)
			assert.NotContains(t, err.Error(), "cannot read")

			_, sent := got.last(t)
			require.Contains(t, sent, marker, "the model was sent it")

			assert.NotContains(t, logs.String(), marker)
			assert.Equal(t, 2, g.lastUsage(t).Attempts)
			assertNowhere(t, g.db, marker)
		})
	}
}

// assertNowhere fails when a column of any table holds text.
func assertNowhere(t *testing.T, db *sql.DB, text string) {
	t.Helper()

	names := func(query string, args ...any) []string {
		rows, err := db.QueryContext(t.Context(), query, args...)
		require.NoError(t, err)

		defer func() { _ = rows.Close() }()

		var out []string

		for rows.Next() {
			var name string
			require.NoError(t, rows.Scan(&name))
			out = append(out, name)
		}

		require.NoError(t, rows.Err())

		return out
	}

	tables := names(`SELECT name FROM sqlite_master WHERE type = 'table' AND sql NOT LIKE 'CREATE VIRTUAL%'`)
	require.Contains(t, tables, "gateway_usage")

	for _, table := range tables {
		for _, column := range names(`SELECT name FROM pragma_table_info(?)`, table) {
			var n int
			require.NoError(t, db.QueryRowContext(t.Context(),
				`SELECT count(*) FROM "`+table+`" WHERE instr(CAST("`+column+`" AS TEXT), ?) > 0`, text).Scan(&n))
			assert.Zero(t, n, table+"."+column)
		}
	}
}

// Scenario (issue #3006): the caller stops half way, by its cancel or its own deadline. The call ends at once with the
// context's error, nothing more is told or tried, the provider's answer is closed, the call is recorded as
// client_gone and no account rests. The synctest bubble fails the test if a goroutine is left behind.
func TestCompleteStreamEndsWithItsCallersContext(t *testing.T) {
	t.Parallel()

	paths := []completePath{completePaths[0], completePaths[1], {
		name: "OpenAI-compatible", model: "gpt", contentType: sse, start: textChunk("hel"),
		gateway: completePaths[len(completePaths)-1].gateway,
	}}

	for _, path := range paths {
		for _, end := range callerEnds {
			t.Run(path.name+"/"+end.name, func(t *testing.T) {
				t.Parallel()

				synctest.Test(t, func(t *testing.T) {
					ctx, leave := end.start(t)
					backend := &pipeBackend{}
					upstream, network := pipeProvider(t, backend.serve(openThenWait(path.contentType, path.start, leave)))
					g, subs := path.gateway(t, upstream)
					g.server.DialProviders(t, network.dial)

					var pieces told

					started := time.Now()
					text, err := g.server.CompleteStream(ctx, keyOf(t, g), askModel(path.model), pieces.add)
					require.ErrorIs(t, err, end.want)
					assert.Empty(t, text)
					assert.LessOrEqual(t, time.Since(started), callerDeadline)

					assertCallerLeft(t, g.lastUsage(t), 1)
					assertNotRested(t, subs, "acc_1")

					synctest.Wait()

					called, ended := backend.counts()
					assert.Equal(t, 1, called, "nothing more is tried")
					assert.Equal(t, 1, ended, "the provider's answer is closed")
				})
			})
		}
	}
}

// Scenario (issue #3006): a cancel made while a piece is told stops the telling, even with more of the answer already
// received.
func TestCompleteStreamTellsNothingAfterACancel(t *testing.T) {
	t.Parallel()

	upstream, _ := provider(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, strings.Join([]string{textChunk("hel"), textChunk("lo"), finishChunk, doneChunk}, ""))
	})
	g := newChatGateway(t, modelgateway.Config{}, upstream)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var pieces told

	_, err := g.server.CompleteStream(ctx, keyOf(t, g), askModel("gpt"), func(text string) {
		pieces.add(text)
		cancel()
	})
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, told{"hel"}, pieces)
	assert.Equal(t, modelgateway.OutcomeClientGone, g.lastUsage(t).Outcome)
}

// Scenario (issue #3006; review of PR #3007): a stream that ends before its first event has given the caller nothing,
// so the next target is asked, however it ended.
func TestCompleteStreamTriesTheNextTargetWhenAStreamEndsBeforeItsFirstEvent(t *testing.T) {
	t.Parallel()

	for name, cut := range map[string]http.HandlerFunc{
		"closed":                 stream(),
		"closed after a comment": stream(": keep-alive\n\n"),
		"dropped": func(w http.ResponseWriter, r *http.Request) {
			stream(": keep-alive\n\n")(w, r)
			panic(http.ErrAbortHandler)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			empty, first := provider(t, cut)
			spare, second := provider(t, stream(textChunk("other"), finishChunk, doneChunk))
			g := newChatGateway(t, modelgateway.Config{}, empty, spare)

			var pieces told

			text, err := g.server.CompleteStream(t.Context(), keyOf(t, g), askModel("gpt"), pieces.add)
			require.NoError(t, err)
			assert.Equal(t, "other", text)
			assert.Equal(t, told{"other"}, pieces)
			assert.Equal(t, 1, first.calls())
			assert.Equal(t, 1, second.calls())

			u := g.lastUsage(t)
			assert.Equal(t, modelgateway.OutcomeOK, u.Outcome)
			assert.Equal(t, 2, u.Attempts)
			assert.Contains(t, u.MovedOnReason, "closed before its first event")
		})
	}
}
