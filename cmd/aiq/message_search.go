package main

import (
	"strings"

	"github.com/orlenko/aiq/internal/transcript"
)

// messageQuery is a search of conversation messages: every term must be in one message,
// in any order. A term is a word, or a "quoted phrase". Case and the kind and amount of
// white space do not count, so a phrase matches across a line break.
type messageQuery struct {
	terms []string
	words []string // the words of all terms, to pass over most messages cheaply
	// phrases are the whole query as one phrase, with its quote marks and without.
	phrases []string
}

func newMessageQuery(raw string) messageQuery {
	raw = strings.ToLower(transcript.Clean(raw))
	var q messageQuery
	// A text field may turn quote marks into curly ones. A mark without a partner is text.
	rest, plain := strings.NewReplacer("“", `"`, "”", `"`).Replace(raw), ""
	for {
		before, after, open := strings.Cut(rest, `"`)
		phrase, next, closed := strings.Cut(after, `"`)
		if !open || !closed {
			plain += rest
			break
		}
		q.terms = append(q.terms, strings.Fields(plain+before)...)
		if phrase = transcript.Clean(phrase); phrase != "" {
			q.terms = append(q.terms, phrase)
		}
		rest, plain = next, ""
	}
	q.terms = append(q.terms, strings.Fields(plain)...)
	if len(q.terms) == 0 {
		q.terms = []string{raw} // nothing but quote marks
	}
	for _, term := range q.terms {
		q.words = append(q.words, strings.Fields(term)...)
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
	for _, term := range q.terms {
		if !strings.Contains(lower, term) {
			return "", false, false
		}
	}
	// Words far apart each show their own surroundings, up to a few.
	pieces := 0
	for _, term := range q.terms {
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
	return excerpt, false, true
}
