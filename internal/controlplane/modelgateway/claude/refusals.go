package claude

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
)

// What newer Claude models answer with a 400 although older ones took it, and what the gateway sends instead (issue
// #2903). Both patterns have the shape of CLIProxyAPI's claudeNoForcedToolUseModel
// (helps/claude_tool_choice.go:11, 49290bd): plain, dated or with a [1m] window.
var (
	// Claude 5.5 and 5.6 (CLIProxyAPI), and Fable and Mythos (omp compat/resolve.ts:944, supportsForcedToolChoice).
	noForcedToolModel = claudeModels(`(opus|sonnet)-5-(5|6)|(fable|mythos)-5(-[12])?`)
	// The models CLIProxyAPI's registry marks "zero_allowed": false (registry/models/models.json).
	alwaysThinkingModel = claudeModels(`opus-5-(5|6)|sonnet-5-6|fable-5(-[12])?`)
)

func claudeModels(names string) *regexp.Regexp {
	return regexp.MustCompile(`^claude-(?:` + names + `)(?:-(?:high|reasoning))?(?:-[0-9]{8})?(?:\[[^\[\]]+\])?$`)
}

func alwaysThinks(model string) bool { return alwaysThinkingModel.MatchString(canonicalModel(model)) }

func forcesTool(body item) bool {
	kind := stringAt(body, "tool_choice", "type")

	return kind == "any" || kind == "tool"
}

// downgradeForcedChoice turns a forced tool_choice into auto on a model that refuses it, keeping the parallel-calls
// setting (CLIProxyAPI NormalizeClaudeToolChoiceDoc).
func downgradeForcedChoice(body item, model string) {
	if !forcesTool(body) || !noForcedToolModel.MatchString(canonicalModel(model)) {
		return
	}

	choice := objectAt(body, "tool_choice")
	choice["type"] = "auto"
	delete(choice, "name")
}

// dropEffort takes the effort out beside a forced tool_choice, as CLIProxyAPI does with the thinking
// (claude_executor_request.go:1279-1311, disableThinkingIfToolChoiceForced).
func dropEffort(body item) {
	config := objectAt(body, "output_config")
	if config == nil {
		return
	}

	delete(config, "effort")

	if len(config) == 0 {
		delete(body, "output_config")
	}
}

// stopNoThinking turns a Messages caller's disabled thinking into adaptive thinking at the lowest effort on a model
// that cannot stop thinking, as CLIProxyAPI does (thinking/validate.go, ModeNone without ZeroAllowed;
// thinking/claude_issue_6698_test.go).
func stopNoThinking(body item, model string) {
	if stringAt(body, "thinking", "type") != "disabled" || !alwaysThinks(model) {
		return
	}

	body["thinking"] = item{"type": "adaptive", "display": "omitted"}

	config := objectAt(body, "output_config")
	if config == nil {
		config = item{}
	}

	config["effort"] = "low"
	body["output_config"] = config
}

// strictRefusals are Claude's words for a request whose strict tools it will not take (pi
// api/strict-tool-rejections.ts:22-38, fae3cd3).
var strictRefusals = []string{
	"The compiled grammar is too large",
	"Too many strict tools (",
	"Schemas contains too many parameters with union types (",
	"is not supported, because it is not a JSON Schema keyword",
}

// RefusesStrictTools says a refusal is about the request's strict tools.
func RefusesStrictTools(status int, body []byte) bool {
	failure := ParseFailure(status, body)
	if status != 400 || failure.Type != "invalid_request_error" {
		return false
	}

	for _, words := range strictRefusals {
		if strings.Contains(failure.Message, words) {
			return true
		}
	}

	return false
}

// WithoutStrictTools is a request, chat or Messages, with no tool in Messages' shape marked strict. Everything else
// keeps its bytes' order, the tools' schemas included. ok is false when no tool was strict.
func WithoutStrictTools(raw []byte) ([]byte, bool) {
	var body map[string]json.RawMessage
	if json.Unmarshal(raw, &body) != nil {
		return nil, false
	}

	var tools []map[string]json.RawMessage
	if json.Unmarshal(body["tools"], &tools) != nil {
		return nil, false
	}

	found := false

	for _, tool := range tools {
		if bytes.Equal(tool["strict"], []byte("true")) {
			delete(tool, "strict")

			found = true
		}
	}

	if !found {
		return nil, false
	}

	var ok bool
	if body["tools"], ok = marshalRaw(tools); !ok {
		return nil, false
	}

	return marshalRaw(body)
}
