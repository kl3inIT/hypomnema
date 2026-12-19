package agyquota

import (
	"regexp"
	"strings"
)

// Group is an Antigravity shared quota bucket (From: Orca f696224dc28,
// src/main/antigravity/agy-quota-group.ts:13-28): Gemini/Gemma/tab models share
// one bucket, third-party (Claude/GPT/o1/o3/o4) models share another, and an
// unknown model cools or checks all groups.
type Group string

const (
	Gemini     Group = "gemini"
	ThirdParty Group = "3p"
	All        Group = "all"
)

var (
	geminiModelPattern = regexp.MustCompile(`(?i)^(?:google/)?(?:gemini|gemma)-|^tab_`)
	thirdPartyPattern  = regexp.MustCompile(`(?i)^(?:anthropic/|openai/)?(?:claude-|gpt-|o[134](?:-|$))`)
)

// ForModel maps an Antigravity model id to its shared quota group; unknown or
// empty models map to All (From: Orca agy-quota-group.ts:16-28).
func ForModel(model string) Group {
	id := strings.TrimSpace(model)
	if id == "" {
		return All
	}

	if geminiModelPattern.MatchString(id) {
		return Gemini
	}

	if thirdPartyPattern.MatchString(id) {
		return ThirdParty
	}

	return All
}
