package main

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/orlenko/aiq/internal/transcript"
)

// messageQuery is a search of conversation messages: every term must be in one message,
// in any order. A term is a word, or a "quoted phrase". Case and the kind and amount of
// white space do not count, so a phrase matches across a line break.
type messageQuery struct {
	terms []string
	words []string // the words of all terms, to pass over most messages cheaply
	loose []string // the words that may also match with a typo
	// phrases are the whole query as one phrase, with its quote marks and without.
	phrases []string
}

func newMessageQuery(raw string) messageQuery {
	raw = strings.ToLower(transcript.Clean(raw))
	var q messageQuery
	// A text field may turn quote marks into curly ones. A mark without a partner is text.
	rest, plain := strings.NewReplacer("“", `"`, "”", `"`).Replace(raw), ""
	var quoted, unquoted []string
	for {
		before, after, open := strings.Cut(rest, `"`)
		phrase, next, closed := strings.Cut(after, `"`)
		if !open || !closed {
			plain += rest
			break
		}
		unquoted = append(unquoted, strings.Fields(plain+before)...)
		q.terms = append(q.terms, strings.Fields(plain+before)...)
		if phrase = transcript.Clean(phrase); phrase != "" {
			quoted = append(quoted, strings.Fields(phrase)...)
			q.terms = append(q.terms, phrase)
		}
		rest, plain = next, ""
	}
	unquoted = append(unquoted, strings.Fields(plain)...)
	q.terms = append(q.terms, strings.Fields(plain)...)
	if len(q.terms) == 0 {
		q.terms = []string{raw} // nothing but quote marks
	}
	for _, term := range q.terms {
		q.words = append(q.words, strings.Fields(term)...)
	}
	// A quoted word is meant as typed, and so is a number or an id. A short word with a
	// letter changed is too often another word.
	for _, term := range unquoted {
		if utf8.RuneCountInString(term) >= 5 && !slices.Contains(quoted, term) && !strings.ContainsFunc(term, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.Is(unicode.M, r) }) {
			q.loose = append(q.loose, term)
		}
	}
	q.phrases = []string{raw, strings.Join(q.terms, " ")}
	return q
}

// match looks for the query in one message. exact says the whole query is there as one
// phrase; the excerpt shows the text around what matched.
func (q messageQuery) match(text string) (excerpt string, exact, ok bool) {
	lower := strings.ToLower(text)
	for _, w := range q.words {
		if !strings.Contains(lower, w) {
			return "", false, false
		}
	}
	text = transcript.Clean(text)
	lower = strings.ToLower(text)
	for _, p := range q.phrases {
		if strings.Contains(lower, p) {
			return convoSearchSnippet(text, p), true, true
		}
	}
	excerpt, ok = messageExcerpt(text, lower, q.terms)
	return excerpt, false, ok
}

// matchTypos is match for a message that lacks some of the words: a long enough word may
// be there with one letter wrong, missing, extra or swapped.
func (q messageQuery) matchTypos(text string) (excerpt string, ok bool) {
	lower := strings.ToLower(text)
	var missing []string
	for _, w := range q.words {
		if strings.Contains(lower, w) {
			continue
		}
		if !slices.Contains(q.loose, w) {
			return "", false
		}
		missing = append(missing, w)
	}
	terms := slices.Clone(q.terms)
	for _, w := range missing {
		meant := misspelled(lower, w)
		if meant == "" {
			return "", false
		}
		for i, term := range terms {
			if term == w {
				terms[i] = meant
			}
		}
	}
	text = transcript.Clean(text)
	return messageExcerpt(text, strings.ToLower(text), terms)
}

// misspelled is the first word of the text that is one typo away from word, or "". From
// seven letters on, the typo may be in how a longer word starts (migratoin in migrations).
// Only as much of a word is kept as tells: text without spaces is one very long word.
func misspelled(lower, word string) string {
	p := []rune(word)
	var w []rune
	start, end, found := 0, 0, ""
	check := func() bool {
		if len(w) >= len(p)-1 && oneTypo(p, w) && (len(p) >= 7 || oneTypo(w, p)) {
			found = lower[start:end]
		}
		w = w[:0]
		return found != ""
	}
	for i, r := range lower {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.Is(unicode.M, r) {
			if len(w) == 0 {
				start = i
			}
			if len(w) < len(p)+2 {
				w = append(w, r)
				end = i + utf8.RuneLen(r)
			}
		} else if len(w) > 0 && check() {
			return found
		}
	}
	check()
	return found
}

// messageExcerpt is the text around each term, or not ok when one is absent. Terms far
// apart each show their own surroundings, up to a few.
func messageExcerpt(text, lower string, terms []string) (excerpt string, ok bool) {
	for _, term := range terms {
		if !strings.Contains(lower, term) {
			return "", false
		}
	}
	pieces := 0
	for _, term := range terms {
		if strings.Contains(strings.ToLower(excerpt), term) {
			continue
		}
		if pieces++; pieces > 4 {
			break
		}
		if excerpt != "" {
			excerpt += " "
		}
		excerpt += convoSearchSnippet(text, term)
	}
	return excerpt, true
}
