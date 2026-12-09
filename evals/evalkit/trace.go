package evalkit

import (
	"regexp"
	"slices"
)

// CallsOf is the transcript's calls of the tools named.
func (t Transcript) CallsOf(names ...string) []Call {
	var out []Call

	for _, c := range t.Calls {
		if slices.Contains(names, c.Name) {
			out = append(out, c)
		}
	}

	return out
}

// Called reports whether the transcript calls any of the tools named.
func (t Transcript) Called(names ...string) bool { return len(t.CallsOf(names...)) > 0 }

// Commands are the shell commands the transcript ran, through the tools named (bash when none is).
func (t Transcript) Commands(tools ...string) []string {
	if len(tools) == 0 {
		tools = []string{"bash"}
	}

	var out []string
	for _, c := range t.CallsOf(tools...) {
		out = append(out, Subject(c.Args))
	}

	return out
}

// FirstMatch is the index in the transcript's calls of the first call of a tool named whose subject matches re, or
// -1.
func (t Transcript) FirstMatch(re *regexp.Regexp, tools ...string) int {
	for i, c := range t.Calls {
		if (len(tools) == 0 || slices.Contains(tools, c.Name)) && re.MatchString(Subject(c.Args)) {
			return i
		}
	}

	return -1
}

// Str is args[key] when it is a string.
func Str(args map[string]any, key string) string {
	s, _ := args[key].(string)

	return s
}
