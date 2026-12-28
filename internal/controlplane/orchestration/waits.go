package orchestration

import (
	"context"
	"fmt"
	"strings"
)

// The lines around what a Bot waits for, before the owner's words in its turn.
const (
	OpenWaitsOpen  = "<open-waits>"
	OpenWaitsClose = "</open-waits>"
)

// OpenWaits is what the owner's turn in a chat opens with while its Bot waits for his word there (issue #3023), so
// that closing the wait does not rest on the Bot remembering it; empty when it waits for nothing. The titles and notes
// are the Bot's own words.
func (s *Service) OpenWaits(ctx context.Context, chatID string) (string, error) {
	rows, err := s.read().OpenWaitsOfChat(ctx, chatID)
	if err != nil {
		return "", fmt.Errorf("reading what the Bot waits for: %w", err)
	}

	if len(rows) == 0 {
		return "", nil
	}

	var b strings.Builder

	b.WriteString(OpenWaitsOpen + "\nYou told the owner you wait for his word on:\n")

	for _, r := range rows {
		fmt.Fprintf(&b, "- %s: %s", r.ID, cutBytes(r.Title, pushTitleBytes))

		if notes := strings.TrimSpace(r.Notes); notes != "" {
			b.WriteString(" (" + cutBytes(strings.Join(strings.Fields(notes), " "), pushTitleBytes) + ")")
		}

		b.WriteString("\n")
	}

	b.WriteString("His message is below. If it answers one, or you no longer need it, close it with inbox_drop and " +
		"the reason before you end your turn. If you still wait, say so.\n" + OpenWaitsClose)

	return b.String(), nil
}
