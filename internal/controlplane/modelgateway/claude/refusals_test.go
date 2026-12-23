package claude_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/claude"
)

const oneTool = `"tools":[{"type":"function","function":{"name":"read","parameters":{"type":"object"}}}]`

// sentBy is the body the chat route sends for the fields beside a one-message conversation.
func sentBy(t *testing.T, model string, plain bool, fields string) map[string]any {
	t.Helper()

	built, err := claude.BuildRequest([]byte(`{"model":"m","messages":[{"role":"user","content":"go"}],`+fields+`}`),
		claude.Options{Model: model, Token: "tok", Plain: plain})
	require.NoError(t, err)

	return decode(t, built)
}

// Scenario: a chat client forces a tool, or bars tools, or bars parallel calls. Each model that takes the choice gets
// it, under the name the disguise gave the tool; Claude 5.5, 5.6, Fable and Mythos refuse a forced choice and get
// auto; a model that still takes one gets no thinking beside it (issue #2903).
func TestAChatsToolChoiceReachesClaude(t *testing.T) {
	t.Parallel()

	const named = `"tool_choice":{"type":"function","function":{"name":"read"}}`

	for _, model := range []string{
		"claude-opus-5-5", "claude-sonnet-5-5", "claude-opus-5-6", "claude-sonnet-5-6",
		"claude-sonnet-5-6-20261201", "claude-opus-5-6[1m]", "claude-fable-5-2",
	} {
		for _, choice := range []string{`"tool_choice":"required"`, named} {
			body := sentBy(t, model, false, oneTool+","+choice+`,"parallel_tool_calls":false,"reasoning_effort":"high"`)
			assert.Equal(t, map[string]any{"type": "auto", "disable_parallel_tool_use": true}, body["tool_choice"],
				"%s %s", model, choice)
			assert.Contains(t, body, "thinking", "%s keeps thinking", model)
		}
	}

	for _, model := range []string{"claude-opus-5", "claude-sonnet-5", "claude-haiku-5-5", "claude-sonnet-4-5"} {
		body := sentBy(t, model, false, oneTool+`,"tool_choice":"required","reasoning_effort":"high",`+
			`"output_config":{"effort":"high"}`)
		assert.Equal(t, map[string]any{"type": "any"}, body["tool_choice"], model)
		assert.NotContains(t, body, "thinking", "%s: a forced choice and thinking cannot both stand", model)
		assert.NotContains(t, body, "output_config", model)

		body = sentBy(t, model, false, oneTool+","+named)
		tools, _ := body["tools"].([]any)
		first, _ := tools[0].(map[string]any)
		assert.Equal(t, map[string]any{"type": "tool", "name": first["name"]}, body["tool_choice"], model)
	}

	for _, model := range []string{"claude-opus-5-6", "claude-sonnet-4-5"} {
		body := sentBy(t, model, false, oneTool+`,"tool_choice":"none","parallel_tool_calls":false`)
		assert.Equal(t, map[string]any{"type": "none"}, body["tool_choice"], model)
	}

	body := sentBy(t, "claude-sonnet-5-6", true, oneTool+`,"tool_choice":"required"`)
	assert.Equal(t, map[string]any{"type": "auto"}, body["tool_choice"], "another Messages API serving 5.6")

	assert.NotContains(t, sentBy(t, "claude-opus-5-6", false, `"tool_choice":"required"`), "tool_choice",
		"a choice with no tools is dropped")
}

// Scenario: a chat client asks for no thinking. A model that cannot stop thinking is asked for its lowest effort; one
// that can is sent no thinking, as before (issue #2903).
func TestNoThinkingIsTheLowestEffortWhereThinkingCannotStop(t *testing.T) {
	t.Parallel()

	for _, effort := range []string{"none", "off"} {
		for _, model := range []string{"claude-opus-5-5", "claude-opus-5-6", "claude-sonnet-5-6", "claude-fable-5-2"} {
			body := sentBy(t, model, false, `"reasoning_effort":"`+effort+`"`)
			thinking, _ := body["thinking"].(map[string]any)
			assert.Equal(t, "adaptive", thinking["type"], "%s %s", model, effort)
			assert.Equal(t, map[string]any{"effort": "low"}, body["output_config"], "%s %s", model, effort)
		}

		for _, model := range []string{"claude-sonnet-5-5", "claude-opus-5", "claude-sonnet-5", "claude-haiku-5-5"} {
			body := sentBy(t, model, false, `"reasoning_effort":"`+effort+`"`)
			assert.NotContains(t, body, "thinking", "%s %s", model, effort)
			assert.NotContains(t, body, "output_config", "%s %s", model, effort)
		}
	}
}

// Scenario: a Messages client, Claude Code or not, forces a tool or turns thinking off. On the models that refuse
// these the gateway sends auto and adaptive thinking at low effort, as CLIProxyAPI does; on the others the body's
// fields are the caller's (issue #2903).
func TestAMessagesRequestIsSentWhatItsModelAccepts(t *testing.T) {
	t.Parallel()

	const (
		forced   = `{"type":"tool","name":"read","disable_parallel_tool_use":true}`
		disabled = `{"type":"disabled"}`
	)

	pass := func(t *testing.T, opt claude.PassOptions, choice, thinking string) map[string]any {
		t.Helper()

		passed, err := claude.PassThrough([]byte(`{"model":"m","max_tokens":64,`+
			`"messages":[{"role":"user","content":"go"}],"tools":[{"name":"read","input_schema":{"type":"object"}}],`+
			`"tool_choice":`+choice+`,"thinking":`+thinking+`,"output_config":{"effort":"max"}}`), opt)
		require.NoError(t, err)

		var body map[string]any
		require.NoError(t, json.Unmarshal(passed.Body, &body))

		return body
	}

	for _, opt := range []claude.PassOptions{
		{Token: "tok", Disguise: true}, {Token: "tok"}, {Token: "tok", CountTokens: true},
	} {
		for _, model := range []string{"claude-opus-5-5", "claude-opus-5-6", "claude-sonnet-5-6"} {
			opt.Model = model

			body := pass(t, opt, forced, disabled)
			assert.Equal(t, map[string]any{"type": "auto", "disable_parallel_tool_use": true}, body["tool_choice"], model)

			thinking, _ := body["thinking"].(map[string]any)
			assert.Equal(t, "adaptive", thinking["type"], model)
			assert.Equal(t, "omitted", thinking["display"], model)
			assert.Equal(t, map[string]any{"effort": "low"}, body["output_config"], model)

			body = pass(t, opt, `{"type":"any"}`, `{"type":"adaptive"}`)
			assert.Equal(t, map[string]any{"type": "auto"}, body["tool_choice"], model)
			assert.Equal(t, map[string]any{"effort": "max"}, body["output_config"], model)
		}

		for _, model := range []string{"claude-opus-5", "claude-sonnet-5", "claude-haiku-5-5"} {
			opt.Model = model

			body := pass(t, opt, forced, disabled)
			assert.Equal(t, map[string]any{"type": "tool", "name": "read", "disable_parallel_tool_use": true},
				body["tool_choice"], model)
			assert.Equal(t, map[string]any{"type": "disabled"}, body["thinking"], model)
			assert.Equal(t, map[string]any{"effort": "max"}, body["output_config"], model)
		}
	}
}
