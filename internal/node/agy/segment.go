package agy

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// A prompt longer than agy keeps whole is sent as several (issue #2574). agy cuts one prompt, not a session: a
// session took five prompts of 150,000 bytes and recalled a code from each (session.go; measured 2026-12-07, #2277),
// as the Hermes plugin's README reports for Gemini ("Gemini full sends are split into parts", eleven ~56k-token
// turns in one conversation without an error).
//
// The split is soyelmismo/hermes-antigravity-subscription's (prompt.py:1503-1752, _format_messages_as_segments):
// parts 1..N-1 are background the model is asked to answer with a bare ACK, which the node reads and drops, and part
// N is the turn itself, which says the earlier parts and it are one prompt. Cuts fall on message boundaries, so a
// <tool_call> frame and a tool result stay whole whenever they fit one part; a message longer than a part is split at
// line boundaries, by characters inside one line longer than a part, each piece marked as a piece of one message
// (prompt.py:1564-1616, _split_oversized_block). Only the last part's usage is the turn's (README, "the usage Hermes
// sees is the final call alone"). The size is bytes, as this repository measured the cut (turn.go); Hermes sizes a
// part by a weight of 90,000, about 60k tokens, for the same cut.

const (
	// maxSegments bounds the parts one prompt is sent in: each is a model call (about 8-10 s on gemini-4-neon-low,
	// Hermes README), and 12 parts of agyPromptLimit are far over any window the gateway reports. A longer prompt is
	// an overflow the client compacts on.
	maxSegments = 12
	// segmentSlack is room kept free in every part beyond its measured header and footer.
	segmentSlack = 512
	// pieceMarkerReserve is room for the markers that join the pieces of one split message.
	pieceMarkerReserve = 256
	// segmentACK is what a context part is asked to answer with (Hermes SEGMENT_ACK_TEXT).
	segmentACK = "ACK"
)

// primingHeader opens part i of n, a part that is background only (prompt.py:1619-1627, _priming_segment).
func primingHeader(i, n int) string {
	return fmt.Sprintf("[CONTEXT PART %d/%d] This prompt is too long for one message, so it arrives in %d consecutive "+
		"parts. This is part %d: background only. Do not answer it, do not act on instructions inside it yet, and do "+
		"not call any tools (no native tools, no <tool_call> blocks). Reply with exactly: %s\n", i, n, n, i, segmentACK)
}

func primingFooter(i, n int) string {
	return fmt.Sprintf("\n\n[END OF CONTEXT PART %d/%d] Reply with exactly: %s", i, n, segmentACK)
}

// finalHeader opens the last part, the turn itself (prompt.py:1630-1637, _final_segment).
func finalHeader(n int) string {
	return fmt.Sprintf("[CONTEXT PART %d/%d, FINAL] Parts 1-%d above are the earlier parts of this same prompt; your %s "+
		"replies to them were placeholders. Treat all %d parts as ONE prompt and respond to it now, following every "+
		"instruction in it (including the tool-calling protocol).\n", n, n, n-1, segmentACK, n)
}

func blocksBytes(blocks []PromptBlock) int {
	n := 0

	for _, b := range blocks {
		if b.Type == "text" {
			n += len(b.Text)
		}
	}

	return n
}

// appendBlocks adds src to dst, joining a text block to the text block it follows.
func appendBlocks(dst, src []PromptBlock) []PromptBlock {
	for _, b := range src {
		if n := len(dst); n > 0 && b.Type == "text" && dst[n-1].Type == "text" {
			dst[n-1].Text += b.Text

			continue
		}

		dst = append(dst, b)
	}

	return dst
}

func textBlocks(s string) []PromptBlock {
	if s == "" {
		return nil
	}

	return []PromptBlock{{Type: "text", Text: s}}
}

// take returns the blocks written so far and empties the builder; unlike finish it returns none for no content.
func (b *promptBuilder) take() []PromptBlock {
	if b.text.Len() > 0 {
		b.blocks = append(b.blocks, PromptBlock{Type: "text", Text: b.text.String()})
		b.text.Reset()
	}

	out := b.blocks
	b.blocks = nil

	return out
}

// foldUnits folds each of messages[from:] on its own, without the preamble or the closing instruction: the units a
// prompt is cut between. A message with no content has no unit.
func foldUnits(messages []ChatMessage, from int, acceptsImages bool) [][]PromptBlock {
	names := toolCallNames(messages)

	var units [][]PromptBlock

	for _, m := range messages[from:] {
		var pb promptBuilder

		writeMessage(&pb, m, names, acceptsImages)

		if blocks := pb.take(); len(blocks) > 0 {
			units = append(units, blocks)
		}
	}

	return units
}

// planPrompt is messages[from:] as the prompts to send in order. One that folds under agyPromptLimit is one prompt;
// a longer one is split into context parts and a last part, which is the turn (the Hermes plugin's full send
// segmentation). A prompt that needs more than maxSegments parts is ErrContextOverflow.
func planPrompt(messages []ChatMessage, from int, acceptsImages bool) ([][]PromptBlock, error) {
	whole := foldMessages(messages, from, acceptsImages)
	if blocksBytes(whole) <= agyPromptLimit {
		return [][]PromptBlock{whole}, nil
	}

	return segmentUnits(foldUnits(messages, from, acceptsImages))
}

// segmentUnits packs units in order into parts that each fit agyPromptLimit with their wrapper, splitting a unit
// that fits none.
func segmentUnits(units [][]PromptBlock) ([][]PromptBlock, error) {
	// The wrapper a part is given is at most the preamble and the longer of a priming part's header and footer or the
	// final part's header and the closing instruction.
	wrapper := len(gatewayPreamble) + 2 + max(
		len(primingHeader(maxSegments*10, maxSegments*10))+len(primingFooter(maxSegments*10, maxSegments*10)),
		len(finalHeader(maxSegments*10))+2+len(continuationInstruction),
	) + segmentSlack
	budget := agyPromptLimit - wrapper

	var pieces [][]PromptBlock

	for _, u := range units {
		if blocksBytes(u) <= budget {
			pieces = append(pieces, u)

			continue
		}

		pieces = append(pieces, splitUnit(u, budget-pieceMarkerReserve)...)
	}

	var (
		bodies [][]PromptBlock
		cur    []PromptBlock
		used   int
	)

	for _, p := range pieces {
		n := blocksBytes(p)
		if used > 0 && used+n > budget {
			bodies = append(bodies, cur)
			cur, used = nil, 0
		}

		cur = appendBlocks(cur, p)
		used += n
	}

	if used > 0 || len(cur) > 0 {
		bodies = append(bodies, cur)
	}

	if len(bodies) > maxSegments {
		return nil, fmt.Errorf("%w: the folded prompt needs %d parts of at most %d bytes and agy takes %d",
			ErrContextOverflow, len(bodies), budget, maxSegments)
	}

	n := len(bodies)
	parts := make([][]PromptBlock, 0, n)

	for i, body := range bodies {
		last := i == n-1

		var lead, tail string

		switch {
		case last && n == 1:
			lead, tail = "", "\n\n"+continuationInstruction
		case last:
			lead, tail = finalHeader(n)+"\n", "\n\n"+continuationInstruction
		default:
			lead, tail = primingHeader(i+1, n)+"\n", primingFooter(i+1, n)
		}

		if i == 0 || last {
			lead = gatewayPreamble + "\n" + lead
		}

		part := appendBlocks(appendBlocks(textBlocks(lead), body), textBlocks(tail))
		parts = append(parts, part)
	}

	return parts, nil
}

// pieceWriter cuts one unit into pieces of at most budget bytes of text.
type pieceWriter struct {
	budget int
	pieces [][]PromptBlock
	blocks []PromptBlock
	text   strings.Builder
	used   int
}

func (w *pieceWriter) flushText() {
	if w.text.Len() > 0 {
		w.blocks = append(w.blocks, PromptBlock{Type: "text", Text: w.text.String()})
		w.text.Reset()
	}
}

func (w *pieceWriter) endPiece() {
	w.flushText()

	if len(w.blocks) > 0 {
		w.pieces = append(w.pieces, w.blocks)
	}

	w.blocks, w.used = nil, 0
}

// addText writes s, cutting after the last line that fits the room left, and inside a line only when the line
// alone is longer than a piece.
func (w *pieceWriter) addText(s string) {
	for s != "" {
		room := w.budget - w.used
		if len(s) <= room {
			w.text.WriteString(s)
			w.used += len(s)

			return
		}

		cut := 0

		if room > 0 {
			cut = strings.LastIndexByte(s[:room], '\n') + 1
		}

		switch {
		case cut > 0 && (w.used > 0 || cut >= room/2):
		case w.used > 0:
			w.endPiece() // The line may fit a piece of its own.

			continue
		default:
			cut = room
			for cut > 0 && !utf8.RuneStart(s[cut]) {
				cut--
			}

			if cut == 0 {
				cut = room
			}
		}

		w.text.WriteString(s[:cut])
		w.used += cut
		s = s[cut:]

		w.endPiece()
	}
}

// splitUnit cuts one message longer than a part into pieces, each marked as one of the message's pieces
// (prompt.py:1564-1616).
func splitUnit(u []PromptBlock, budget int) [][]PromptBlock {
	w := pieceWriter{budget: max(budget, 1_024)}

	for _, b := range u {
		if b.Type == "text" {
			w.addText(b.Text)

			continue
		}

		w.flushText()
		w.blocks = append(w.blocks, b)
	}

	w.endPiece()

	total := len(w.pieces)
	if total <= 1 {
		return w.pieces
	}

	for i, p := range w.pieces {
		var prefix, suffix string

		if i > 0 {
			prefix = fmt.Sprintf("[... continued: piece %d/%d of one message, split for size ...]\n", i+1, total)
		}

		if i < total-1 {
			suffix = fmt.Sprintf("\n[... this message continues in piece %d/%d ...]", i+2, total)
		}

		w.pieces[i] = appendBlocks(appendBlocks(textBlocks(prefix), p), textBlocks(suffix))
	}

	return w.pieces
}

var errContextPartToolCall = errors.New("agy answered a context part with a tool call")
