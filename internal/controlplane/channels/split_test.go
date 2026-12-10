package channels

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// A finished reply is cut at a paragraph's end, else a line's, else a sentence's, else a space, else at the limit
// (MemoryOS MEM-263's shared splitter; issue #2267), and no part is longer than the limit.
func TestSplitCutsAtAParagraphThenALineThenASentence(t *testing.T) {
	t.Parallel()

	a, b, c := strings.Repeat("a", 12), strings.Repeat("b", 4), strings.Repeat("c", 6)

	tests := []struct {
		name string
		text string
		want []string
	}{
		{name: "short", text: "hello", want: []string{"hello"}},
		{name: "paragraph before a later line", text: a + "\n\n" + b + "\n" + c, want: []string{a, b + "\n" + c}},
		{name: "line", text: a + "\n" + b + " " + c, want: []string{a, b + " " + c}},
		{name: "sentence", text: a + ". " + b + " " + c + "dd", want: []string{a + ".", b + " " + c + "dd"}},
		{name: "space", text: a + " " + b + c, want: []string{a, b + c}},
		{name: "hard", text: strings.Repeat("x", 25), want: []string{strings.Repeat("x", 20), "xxxxx"}},
		{
			name: "a break in the first half is not taken", text: "aa\n" + strings.Repeat("y", 30),
			want: []string{"aa\n" + strings.Repeat("y", 17), strings.Repeat("y", 13)},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := split(tt.text, 20)
			assert.Equal(t, tt.want, got)

			for _, part := range got {
				assert.LessOrEqual(t, len([]rune(part)), 20)
			}
		})
	}
}
