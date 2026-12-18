// Ported from 9router-go (https://github.com/luqman-v1/9router-go), MIT License. Copyright (c) 2024-2026 decolua and contributors. Copyright (c) 2026 Luqmanul Hakim.

package googleinteractions

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Test9RouterRequestModelPrefixAndMediaParts pins 9router-go's request shaping
// (internal/proxy/executor/google_ai_plan.go:259-272,437-446,549 at 9939a93f):
// stripping "models/" from the upstream model ID and mapping image/audio/video
// /document media parts (inline data and uri).
func Test9RouterRequestModelPrefixAndMediaParts(t *testing.T) {
	t.Parallel()

	chat := `{
		"messages": [
			{
				"role": "user",
				"content": [
					{"type": "text", "text": "inspect these"},
					{"type": "image_url", "image_url": {"url": "data:image/png;base64,AAA="}},
					{"type": "audio", "mime_type": "audio/ogg", "data": "BBB="},
					{"type": "video", "mime_type": "video/mp4", "data": "CCC="},
					{"type": "file", "mime_type": "application/pdf", "uri": "https://example.com/a.pdf"}
				]
			}
		]
	}`

	req, err := BuildRequest([]byte(chat), Options{Model: "models/gemini-4-hydrogen"})
	require.NoError(t, err)

	var wire map[string]any
	require.NoError(t, json.Unmarshal(req.Body, &wire))
	assert.Equal(t, "gemini-4-hydrogen", wire["model"], "models/ prefix must be stripped")

	steps := asSlice(t, wire["input"])
	require.Len(t, steps, 1)
	parts := asSlice(t, asMap(t, steps[0])["content"])
	require.Len(t, parts, 5)

	assert.Equal(t, "text", asMap(t, parts[0])["type"])
	assert.Equal(t, "image", asMap(t, parts[1])["type"])
	assert.Equal(t, "audio", asMap(t, parts[2])["type"])
	assert.Equal(t, "audio/ogg", asMap(t, parts[2])["mime_type"])
	assert.Equal(t, "BBB=", asMap(t, parts[2])["data"])
	assert.Equal(t, "video", asMap(t, parts[3])["type"])
	assert.Equal(t, "video/mp4", asMap(t, parts[3])["mime_type"])
	assert.Equal(t, "CCC=", asMap(t, parts[3])["data"])
	assert.Equal(t, "document", asMap(t, parts[4])["type"])
	assert.Equal(t, "application/pdf", asMap(t, parts[4])["mime_type"])
	assert.Equal(t, "https://example.com/a.pdf", asMap(t, parts[4])["uri"])
}

// Test9RouterPackedThoughtSignatureReplay pins 9router-go's gaip1: packed
// thought signature unpacking (internal/proxy/executor/google_ai_plan.go:222-255,
// 353-358 at 9939a93f).
func Test9RouterPackedThoughtSignatureReplay(t *testing.T) {
	t.Parallel()

	chat := `{
		"messages": [
			{"role": "user", "content": "hi"},
			{
				"role": "assistant",
				"content": "partial answer",
				"tool_calls": [
					{
						"id": "call_1",
						"thought_signature": "gaip1:c2lnbmVkLXRob3VnaHQ=:Y2FsbC1vd24tc2ln",
						"function": {"name": "lookup", "arguments": "{\"q\":\"weather\"}"}
					}
				]
			}
		]
	}`

	req, err := BuildRequest([]byte(chat), Options{Model: "gemini-4-hydrogen"})
	require.NoError(t, err)

	var wire map[string]any
	require.NoError(t, json.Unmarshal(req.Body, &wire))
	steps := asSlice(t, wire["input"])
	require.Len(t, steps, 4)

	thought := asMap(t, steps[1])
	assert.Equal(t, "thought", thought["type"])
	assert.Equal(t, "c2lnbmVkLXRob3VnaHQ=", thought["signature"])

	output := asMap(t, steps[2])
	assert.Equal(t, "model_output", output["type"])

	call := asMap(t, steps[3])
	assert.Equal(t, "function_call", call["type"])
	assert.Equal(t, "Y2FsbC1vd24tc2ln", call["signature"])
}

// Test9RouterStreamRPCStatusAndCompletedSingularError pins 9router-go's stream
// error handling (internal/proxy/executor/google_ai_plan.go:112-122,851-893,
// 979-994 at 9939a93f): string google.rpc status codes map to HTTP statuses,
// and interaction.completed reads singular interaction.error.
func Test9RouterStreamRPCStatusAndCompletedSingularError(t *testing.T) {
	t.Parallel()

	t.Run("error event with PERMISSION_DENIED maps to 403", func(t *testing.T) {
		t.Parallel()
		s := NewStream("chatcmpl-1", 1700000000, "gemini-4-hydrogen", nil)
		_ = s.Event([]byte(`{"event_type":"error","error":{"code":"PERMISSION_DENIED","message":"not eligible"}}`))
		require.NotNil(t, s.Failed())
		assert.Equal(t, http.StatusForbidden, s.Failed().Status)
		assert.Equal(t, "not eligible", s.Failed().Message)
	})

	t.Run("error event with RESOURCE_EXHAUSTED maps to 429", func(t *testing.T) {
		t.Parallel()
		s := NewStream("chatcmpl-2", 1700000000, "gemini-4-hydrogen", nil)
		_ = s.Event([]byte(`{"event_type":"error","error":{"code":"RESOURCE_EXHAUSTED","message":"out of tokens"}}`))
		require.NotNil(t, s.Failed())
		assert.Equal(t, http.StatusTooManyRequests, s.Failed().Status)
	})

	t.Run("interaction.completed reads singular interaction.error", func(t *testing.T) {
		t.Parallel()
		s := NewStream("chatcmpl-3", 1700000000, "gemini-4-hydrogen", nil)
		_ = s.Event([]byte(
			`{"event_type":"interaction.completed","interaction":{"status":"failed",` +
				`"error":{"code":"UNAVAILABLE","message":"backend down"}}}`,
		))
		require.NotNil(t, s.Failed())
		assert.Equal(t, http.StatusServiceUnavailable, s.Failed().Status)
		assert.Equal(t, "backend down", s.Failed().Message)
	})
}

// Test9RouterErrorClassificationAndRetryLadder pins 9router-go's refusal matrix
// and 4-attempt permission propagation ladder
// (internal/proxy/executor/google_ai_plan.go:61,86,98,1109-1276 at 9939a93f).
func Test9RouterErrorClassificationAndRetryLadder(t *testing.T) {
	t.Parallel()

	assert.Equal(t, []time.Duration{
		2 * time.Second,
		4 * time.Second,
		8 * time.Second,
		15 * time.Second,
	}, PermissionPropagationDelays)

	cases := []struct {
		name       string
		status     int
		body       string
		wantClass  ErrorClass
		wantStatus int
		wantSubstr string
	}{
		{
			name:       "monthly allowance breached spelling",
			status:     http.StatusTooManyRequests,
			body:       `{"error":{"message":"You breached your monthly allowance for third-party apps"}}`,
			wantClass:  ClassQuotaAllowance,
			wantStatus: http.StatusTooManyRequests,
			wantSubstr: "reached your monthly Google AI Ultra plan allowance",
		},
		{
			name:   "zero quota returns 400",
			status: http.StatusTooManyRequests,
			body: `{"error":{"message":"Quota exceeded","details":[{"@type":"type.googleapis.com/google.rpc.QuotaFailure",` +
				`"violations":[{"quotaId":"PerDay","quotaValue":"0"}]}]}}`,
			wantClass:  ClassQuotaUnavailable,
			wantStatus: http.StatusBadRequest,
			wantSubstr: "isn't available on the Google AI Ultra plan",
		},
		{
			name:       "per-minute burst message",
			status:     http.StatusTooManyRequests,
			body:       `{"error":{"message":"rate limit exceeded"}}`,
			wantClass:  ClassQuotaBurst,
			wantStatus: http.StatusTooManyRequests,
			wantSubstr: "Google is limiting requests right now",
		},
		{
			name:       "scope not granted",
			status:     http.StatusForbidden,
			body:       `{"error":{"message":"Request had insufficient authentication scopes"}}`,
			wantClass:  ClassScopeReconsent,
			wantStatus: http.StatusForbidden,
			wantSubstr: "access was not granted for this Google account",
		},
		{
			name:       "permission propagation becomes 503 after retries",
			status:     http.StatusForbidden,
			body:       `{"error":{"message":"Propagation of the new permission may take a few minutes"}}`,
			wantClass:  ClassPermissionPropagation,
			wantStatus: http.StatusServiceUnavailable,
			wantSubstr: "still enabling the Google AI Ultra plan",
		},
		{
			name:       "no eligible plan",
			status:     http.StatusForbidden,
			body:       `{"error":{"message":"permission denied"}}`,
			wantClass:  ClassPlanIneligible,
			wantStatus: http.StatusForbidden,
			wantSubstr: "doesn't have an eligible Google AI Ultra plan",
		},
		{
			name:       "model outside the plan",
			status:     http.StatusBadRequest,
			body:       `{"error":{"message":"gemini-4-neon is not supported for per-user quota"}}`,
			wantClass:  ClassModelUnsupported,
			wantStatus: http.StatusBadRequest,
			wantSubstr: "isn't available on the Google AI Ultra plan",
		},
		{
			name:       "unsupported region",
			status:     http.StatusBadRequest,
			body:       `{"error":{"message":"location is not supported"}}`,
			wantClass:  ClassUnsupportedLocation,
			wantStatus: http.StatusBadRequest,
			wantSubstr: "isn't available in your region",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := ClassifyError(tc.status, nil, []byte(tc.body), "gemini-4-hydrogen")
			assert.Equal(t, tc.wantClass, f.Class)
			assert.Equal(t, tc.wantStatus, f.Status)
			assert.Contains(t, f.Message, tc.wantSubstr)
		})
	}
}
