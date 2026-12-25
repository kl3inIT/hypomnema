package coordinator

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Scenario (issue #2675): what a reply delivers of the marker, whole and as it is written.
func TestStripQuiet(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ reply, want string }{
		{"NO_REPLY", ""},
		{"  **NO_REPLY**\n", ""},
		{"NO_REPLYgm\nNO_REPLY", ""},
		{"NO_REPLY NO_REPLY", ""},
		{"NO_REPLY NOTHING broke.", "NOTHING broke."},
		{"NO_REPLY\n\nThe Run ended.", "The Run ended."},
		{"NO_REPLY The Run ended.", "The Run ended."},
		{"The Run ended.\n\nNO_REPLY", "The Run ended."},
		{"The Run ended. NO_REPLY", "The Run ended."},
		{"The Run ended.NO_REPLY", "The Run ended."},
		{"I answer NO_REPLY when nothing changed.", "I answer NO_REPLY when nothing changed."},
		{"The marker is NO_REPLY", "The marker is NO_REPLY"},
		{"See config.NO_REPLY_TOKEN", "See config.NO_REPLY_TOKEN"},
		{"Set `x. NO_REPLY", "Set `x. NO_REPLY"},
		{"Open /tmp/a.NO_REPLY", "Open /tmp/a.NO_REPLY"},
		{"No problem.", "No problem."},
		{"NO_REPLY tells the Bot to stay quiet.", "NO_REPLY tells the Bot to stay quiet."},
		{"NO_REPLY là dấu để Bot im lặng.", "NO_REPLY là dấu để Bot im lặng."},
		{"**NO_REPLY** means stay quiet.", "**NO_REPLY** means stay quiet."},
		{"NO_REPLY **is** the marker.", "NO_REPLY **is** the marker."},
		{"**NO_REPLY** All merged.", "All merged."},
		{"`NO_REPLY` All merged.", "All merged."},
		{"**NO_REPLY All merged.**", "**NO_REPLY All merged.**"},
	} {
		assert.Equal(t, tc.want, StripQuiet(tc.reply), "%q", tc.reply)

		// Written a character at a time, nothing is shown that the finished reply takes back.
		var (
			s     quietStream
			shown strings.Builder
		)

		for _, r := range tc.reply {
			shown.WriteString(s.Write(string(r)))
			assert.True(t, strings.HasPrefix(tc.want, shown.String()), "%q showed %q", tc.reply, shown.String())
		}

		shown.WriteString(s.Flush())
		assert.Equal(t, tc.want, shown.String(), "%q as written", tc.reply)
	}
}
