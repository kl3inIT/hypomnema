// Package wordsearch is how the owner's words find a text (issue #805): the FTS5 queries made of them, which words are
// left out, and when a text shares enough of them. The recall of a Bot's chats and the passages of a live meeting's
// answers (issue #3006) search by it. Its words and rules are adapted from OpenMausBot under the Apache License 2.0
// (third_party/openmausbot/NOTICE).
package wordsearch

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// MaxTerms bounds the words of a query (OpenMausBot's recallTerms keeps 16).
const MaxTerms = 16

// twoFrom is OpenMausBot's (recall.ts:33): a query of 5 words or more needs a text to share 2.
const twoFrom = 5

// The marks an excerpt's matched words are put between, characters no message is written with.
const (
	HitOpen  = "\x02"
	HitClose = "\x03"
)

// stopWords are the words a search leaves out (OpenMausBot's STOP_WORDS, server/message-db.ts:718), and
// filler those a recall leaves out besides (its RECALL_FILLER, :748), with the common Vietnamese syllables
// (issue #1218): the pronouns, particles and function words of stopwords-iso's Vietnamese list (stopwords-vi, MIT)
// that a question is made of, and the counterparts of RECALL_FILLER's ("biết" know, "giúp" help, "nhớ" remember).
// A Vietnamese word is its syllables, split at spaces, so the list is of syllables. The index folds the marks
// (unicode61 remove_diacritics 2), so a syllable typed without them finds every marked one: one that is a filler's
// unmarked form ("biet", "khong") is filler too (unmarkedFiller), while a marked syllable is filler only as written
// ("bán", sell, is a word though "ban" is filler).
var (
	stopWords = strings.Fields("a an and are as at be by did do for from had has have how i in is it its of on " +
		"or that the this to was we were what when where which who why with you your")
	filler = slices.Concat(strings.Fields("about again also any anything can could does don't know me my please "+
		"remember remind should tell there they us would hi hello hey thanks thank ok okay yes yeah no i'm im i've "+
		"i'll i'd you're quick just"),
		strings.Fields("anh chị em bạn mình tôi tớ ta chúng họ nó ông bà cô chú cậu "+
			"à ạ ơi nhé nhỉ nha ừ vâng dạ "+
			"là và với của cho có không được thì mà nhưng hay hoặc nếu khi đã đang sẽ vẫn cũng đều rồi chưa ở tại "+
			"trong trên về vào ra lên từ đến tới này đó đây ấy kia nào gì sao vậy thế bị bởi vì để các những một "+
			"mỗi cái thể "+
			"biết giúp hỏi nói xem muốn cần làm ơn cảm xin chào nhớ lại nữa thôi"))
	unmarkedFiller = unmarkedAll(filler)
)

// unmarked is a word without its marks, as FTS5's unicode61 tokenizer with remove_diacritics 2 folds it: each
// letter decomposed and its combining marks dropped, so "ế" and "ư" fold to "e" and "u" and "đ", a letter of its
// own, stays.
func unmarked(w string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}

		return r
	}, norm.NFD.String(w))
}

// unmarkedAll are the words without their marks, each once.
func unmarkedAll(words []string) []string {
	var out []string

	for _, w := range words {
		if u := unmarked(w); !slices.Contains(out, u) {
			out = append(out, u)
		}
	}

	return out
}

// isFiller says whether a recall leaves a word out: a stop word, a filler as written, or a word typed without marks
// that is a filler's unmarked form.
func isFiller(w string) bool {
	return slices.Contains(stopWords, w) || slices.Contains(filler, w) ||
		(unmarked(w) == w && slices.Contains(unmarkedFiller, w))
}

// wordsOf are the words of a text as FTS5's unicode61 tokenizer splits them, lowercased, each once: whatever else
// the text holds (quotes, *, -, parentheses) is no word, so that what is typed is never FTS5 syntax.
func wordsOf(text string) []string {
	var out []string

	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !wordRune(r) }) {
		if !slices.Contains(out, w) {
			out = append(out, w)
		}
	}

	return out
}

// quoted is a word as an FTS5 string, which FTS5 reads as the word itself.
func quoted(w string) string { return `"` + strings.ReplaceAll(w, `"`, `""`) + `"` }

// All is a search's FTS5 query: every word but the stop words must be in a message, each word quoted (the
// Zalo mirror's ftsPhrase, OpenMausBot's ftsQuery "all"). A query of stop words alone searches them.
func All(query string) string {
	words := wordsOf(query)
	content := slices.DeleteFunc(slices.Clone(words), func(w string) bool { return slices.Contains(stopWords, w) })

	if len(content) > 0 {
		words = content
	}

	if len(words) > MaxTerms {
		words = words[:MaxTerms]
	}

	for i, w := range words {
		words[i] = quoted(w)
	}

	return strings.Join(words, " ")
}

// Any is the FTS5 query that finds a text with any of the content words of text, and those words, at most most, or
// all for 0: a word of four letters or more as a prefix without a plural's s (OpenMausBot's recallQuery, recallTerms
// and recallMatchTerm). Empty when there is no content word. A word that holds other than letters and digits, such as
// "we're", counts among the words but is not searched, as OpenMausBot's recallMatchTerm skips it: FTS5 would split it
// into words of its own.
func Any(text string, most int) (string, []string) {
	terms := termsOf(text, most)
	match := make([]string, 0, len(terms))

	for _, t := range terms {
		switch {
		case strings.ContainsFunc(t, func(r rune) bool { return !wordRune(r) }):
			continue
		case utf8.RuneCountInString(t) < 4 || strings.ContainsFunc(t, unicode.IsDigit):
			match = append(match, quoted(t))

			continue
		}

		stem := t
		if utf8.RuneCountInString(t) > 4 && strings.HasSuffix(t, "s") && !strings.HasSuffix(t, "ss") {
			stem = strings.TrimSuffix(t, "s")
		}

		match = append(match, quoted(stem)+"*")
	}

	if len(match) == 0 {
		return "", nil
	}

	return strings.Join(match, " OR "), terms
}

// termsOf are the content words of a text as a recall reads them, each once, at most most when it is not 0 (OpenMausBot's
// recallTerms, server/message-db.ts:758): split at spaces, and at a run of / , ; : . or a dash between two letters,
// each trimmed of the quotes and punctuation around it and lowercased, so that a contraction is one word. A word of
// one letter, of no letter or digit, a stop word and a filler are left out.
func termsOf(text string, most int) []string {
	var out []string

	for _, field := range strings.Fields(text) {
		for _, raw := range splitBetweenLetters(field) {
			w := norm.NFC.String(strings.ToLower(strings.TrimFunc(strings.ReplaceAll(raw, `"`, ""), func(r rune) bool {
				return unicode.IsSpace(r) || strings.ContainsRune(".,;:!?()[]{}'`“”‘’", r)
			})))

			short := utf8.RuneCountInString(w) < 2 && !strings.ContainsFunc(w, unicode.IsDigit)
			if short || !strings.ContainsFunc(w, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) ||
				isFiller(w) || slices.Contains(out, w) {
				continue
			}

			out = append(out, w)
			if len(out) == most {
				return out
			}
		}
	}

	return out
}

// splitBetweenLetters splits a word at each run of / , ; : . or a dash that has a letter on both sides, as
// OpenMausBot's recallTerms does ("dashboard/report" is two words, "-10" and "3.5" stay one).
func splitBetweenLetters(field string) []string {
	runes := []rune(field)

	var (
		out   []string
		start int
	)

	for i := 0; i < len(runes); {
		if !strings.ContainsRune("/,;:.—–-", runes[i]) {
			i++

			continue
		}

		end := i
		for end < len(runes) && strings.ContainsRune("/,;:.—–-", runes[end]) {
			end++
		}

		if i > 0 && end < len(runes) && unicode.IsLetter(runes[i-1]) && unicode.IsLetter(runes[end]) {
			out = append(out, string(runes[start:i]))
			start = end
		}

		i = end
	}

	return append(out, string(runes[start:]))
}

// wordRune says whether a character is of a word as FTS5's unicode61 tokenizer reads it: a letter, a digit or a
// mark that combines with a letter.
func wordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.Is(unicode.Mn, r)
}

// Enough says whether an excerpt shares enough of a recall's words: two when the message has five or more
// (OpenMausBot's enoughMatches), any one otherwise.
func Enough(terms []string, excerpt string) bool {
	if len(terms) < twoFrom {
		return true
	}

	var found []string

	for rest := excerpt; ; {
		_, after, ok := strings.Cut(rest, HitOpen)
		if !ok {
			break
		}

		word, next, _ := strings.Cut(after, HitClose)
		if w := strings.ToLower(word); !slices.Contains(found, w) {
			found = append(found, w)
		}

		rest = next
	}

	return len(found) >= 2
}

// Plain is an excerpt without the marks around its matched words.
func Plain(excerpt string) string {
	return strings.NewReplacer(HitOpen, "", HitClose, "").Replace(excerpt)
}
