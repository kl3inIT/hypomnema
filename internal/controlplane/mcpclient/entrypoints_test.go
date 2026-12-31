package mcpclient

import (
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
)

// Scenario (#3081): a tool with a page is a menu entry when it declares a global entrypoint under either key, once
// when it declares both; another type, a malformed list and a tool with no page are none.
func TestEntryTitleReadsAGlobalEntrypointUnderEitherKey(t *testing.T) {
	t.Parallel()

	entry := func(types ...any) map[string]any {
		list := []any{}
		for _, v := range types {
			list = append(list, map[string]any{"type": v})
		}

		return map[string]any{"entrypoints": list}
	}
	page := func(ui map[string]any) map[string]any {
		out := map[string]any{"resourceUri": "ui://a/b"}
		for k, v := range ui {
			out[k] = v
		}

		return out
	}

	for name, c := range map[string]struct {
		meta mcp.Meta
		want string
	}{
		"ui":              {mcp.Meta{"ui": page(entry("global"))}, "Open"},
		"openai/ui":       {mcp.Meta{"ui": page(nil), "openai/ui": entry("global")}, "Open"},
		"both":            {mcp.Meta{"ui": page(entry("global")), "openai/ui": entry("global")}, "Open"},
		"among others":    {mcp.Meta{"ui": page(entry("thread", 7, "global"))}, "Open"},
		"other types":     {mcp.Meta{"ui": page(entry("thread", "file", "settings", "Global"))}, ""},
		"none":            {mcp.Meta{"ui": page(nil)}, ""},
		"no page":         {mcp.Meta{"ui": entry("global")}, ""},
		"a web page":      {mcp.Meta{"ui": map[string]any{"resourceUri": "https://a.test"}, "openai/ui": entry("global")}, ""},
		"not a list":      {mcp.Meta{"ui": page(map[string]any{"entrypoints": "global"})}, ""},
		"not objects":     {mcp.Meta{"ui": page(map[string]any{"entrypoints": []any{"global", nil}})}, ""},
		"openai/ui a str": {mcp.Meta{"ui": page(nil), "openai/ui": "global"}, ""},
	} {
		assert.Equal(t, c.want, EntryTitle(&mcp.Tool{Name: "open", Title: "Open", Meta: c.meta}, strings.TrimSpace), name)
	}
}

// Scenario (#3081): a server's title is one short visible line, and one with nothing visible falls to the next name.
func TestEntryTitleIsOnePlainLine(t *testing.T) {
	t.Parallel()

	meta := mcp.Meta{"ui": map[string]any{
		"resourceUri": "ui://a/b", "entrypoints": []any{map[string]any{"type": "global"}},
	}}
	title := func(title, annotated string) string {
		return EntryTitle(&mcp.Tool{
			Name: "open", Title: title, Annotations: &mcp.ToolAnnotations{Title: annotated}, Meta: meta,
		}, func(s string) string { return strings.ReplaceAll(s, "key", "***") })
	}

	assert.Equal(t, "Sales board", title(" Sales\n\tboard ", ""))
	assert.Equal(t, "Settings", title("\u202eSet\u200btings\u2066", ""), "nothing hidden, nothing turned round")
	assert.Equal(t, "Annotated", title("\u200b", "Annotated"))
	assert.Equal(t, "open", title("", ""))
	assert.Equal(t, "the ***", title("the key", ""))
	assert.Len(t, []rune(title(strings.Repeat("é", 200), "")), maxEntryTitle)
}
