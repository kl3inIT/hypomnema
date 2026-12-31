package mcpclient

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Entrypoints of MCP Apps (issue #3081): a tool may say that its page is also opened from the host's own UI, without a
// model's call. This is in the DRAFT of the extension and not in its 2026-01-26 version: specification/draft/apps.mdx,
// "Entrypoints", of modelcontextprotocol/ext-apps at 7f129815. The same list under _meta["openai/ui"] is OpenAI's,
// which the draft builds on and OpenClaw reads (src/agents/mcp-app-extension-metadata.ts:29-46 at 7e0abb30).

const (
	// maxEntrypoints bounds the entries read of one list (OpenClaw's slice(0, 16), mcp-app-extension-metadata.ts:36).
	maxEntrypoints = 16
	// maxEntryTitle bounds a menu entry's title, in characters; no reference names one.
	maxEntryTitle = 60
)

// EntryTitle is the title of the menu entry a tool declares with a "global" entrypoint, under either key; empty for a
// tool that declares none, or has no page. An entry of another type or shape is passed over, and declaring it twice is
// declaring it once (draft, "Entrypoints"). The title is the tool's title, then its annotations', then its name
// (draft, "Host behavior"), with what it repeats of a credential hidden by hide. It is the server's text in the owner's
// menu, so it is one short line of visible characters: none that hides, breaks the line or turns its direction.
func EntryTitle(t *mcp.Tool, hide func(string) string) string {
	if t == nil || t.Meta == nil {
		return ""
	}

	if uri, _ := ToolApp(t); uri == "" || !global(t.Meta["ui"]) && !global(t.Meta["openai/ui"]) {
		return ""
	}

	titles := []string{t.Title}
	if t.Annotations != nil {
		titles = append(titles, t.Annotations.Title)
	}

	for _, title := range append(titles, t.Name) {
		if line := plainLine(hide(title)); line != "" {
			return line
		}
	}

	return "Untitled"
}

func global(meta any) bool {
	ui, _ := meta.(map[string]any)
	list, _ := ui["entrypoints"].([]any)

	for _, entry := range list[:min(len(list), maxEntrypoints)] {
		if e, _ := entry.(map[string]any); e["type"] == "global" {
			return true
		}
	}

	return false
}

func plainLine(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case !unicode.IsGraphic(r) || r == utf8.RuneError:
			return -1
		}

		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")

	if runes := []rune(s); len(runes) > maxEntryTitle {
		s = strings.TrimSpace(string(runes[:maxEntryTitle-1])) + "…"
	}

	return s
}
