package main

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/orlenko/aiq/internal/transcript"
)

const resumeFilterLimit = 256 // runes

// resumeText is what the filter looks at in one session: its name and first prompt, in
// lower case, and the distinct words in them.
type resumeText struct {
	lower string
	words []string
}

// resumeShown is a session's name and first prompt on one line.
func resumeShown(s *transcript.Session) string {
	title, prompt := transcript.Clean(s.Title), transcript.Clean(s.FirstPrompt())
	if title == "" || prompt == "" {
		return title + prompt
	}
	return title + " · " + prompt
}

// foldCase lowers each rune by itself, so a rune's place is the same before and after.
func foldCase(s string) string { return strings.Map(unicode.ToLower, s) }

func newResumeText(s *transcript.Session) resumeText {
	t := resumeText{lower: foldCase(resumeShown(s))}
	seen := map[string]bool{}
	eachWord(t.lower, func(_ int, w string) bool {
		if !seen[w] {
			seen[w] = true
			t.words = append(t.words, w)
		}
		return true
	})
	return t
}

// eachWord calls f with each run of letters and digits and its byte offset, until f
// returns false.
func eachWord(s string, f func(at int, word string) bool) {
	start := -1
	for i, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.Is(unicode.M, r) {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 && !f(start, s[start:i]) {
			return
		}
		start = -1
	}
	if start >= 0 {
		f(start, s[start:])
	}
}

// match says whether every term is in the text, in any order, and whether each is there
// as typed. A term that is not there as typed can still be close to the words.
func (t resumeText) match(terms []string) (exact, ok bool) {
	exact = true
	for _, term := range terms {
		if strings.Contains(t.lower, term) {
			continue
		}
		exact = false
		parts := 0
		found := true
		eachWord(term, func(_ int, part string) bool {
			parts++
			found = slices.ContainsFunc(t.words, func(w string) bool { return closeWord(part, w) })
			return found
		})
		if parts == 0 || !found {
			return false, false
		}
	}
	return exact, true
}

// closeWord says part, as typed so far, may mean word: it is in the word, it abbreviates
// it (dply for deploy), or it is one typo away from how the word starts. Parts too short
// to tell one word from another match only a whole word.
func closeWord(part, word string) bool {
	p, w := []rune(part), []rune(word)
	if len(p) < 3 {
		return part == word
	}
	return strings.Contains(word, part) || abbreviates(p, w) || len(p) >= 5 && oneTypo(p, w)
}

// abbreviates says p is w with letters left out, from the same first letter, and holds at
// least half of w: fewer letters would fit too many words.
func abbreviates(p, w []rune) bool {
	if len(w) > 2*len(p) || len(w) == 0 || p[0] != w[0] {
		return false
	}
	n := 0
	for _, r := range w {
		if n < len(p) && p[n] == r {
			n++
		}
	}
	return n == len(p)
}

// oneTypo says one wrong, missing, extra or swapped letter turns p into the start of w.
func oneTypo(p, w []rune) bool {
	i := 0
	for i < len(p) && i < len(w) && p[i] == w[i] {
		i++
	}
	starts := func(w, p []rune) bool { return len(w) >= len(p) && slices.Equal(w[:len(p)], p) }
	switch {
	case i == len(p):
		return true
	case starts(w[i:], p[i+1:]): // an extra letter
		return true
	case i == len(w):
		return false
	case starts(w[i+1:], p[i+1:]), starts(w[i+1:], p[i:]): // a wrong one, a missing one
		return true
	}
	return i+1 < len(p) && i+1 < len(w) && p[i] == w[i+1] && p[i+1] == w[i] && starts(w[i+2:], p[i+2:])
}

func (b *browser) terms() []string { return strings.Fields(foldCase(b.query)) }

// setQuery filters on a changed query, with the best match selected.
func (b *browser) setQuery(q string) {
	b.query = q
	b.filter()
	b.sel, b.top = 0, 0
}

// clearFilter shows every session again and stays on the selected one.
func (b *browser) clearFilter() {
	b.query, b.editing = "", false
	b.filter()
}

// input applies one terminal event. While the filter is being typed no key acts as a
// command, except Ctrl-C and Ctrl-D, which quit.
func (b *browser) input(e asksInput) (pick *transcript.Session, done bool) {
	b.notice = ""
	switch {
	case e.mouse:
		return nil, false
	case e.paste:
		b.confirm, b.notice = "", "Pasted text does nothing here"
		return nil, false
	case b.editing:
		return nil, b.filterInput(e)
	case b.view == viewSessions && e.text == '/':
		b.confirm, b.editing = "", true
		return nil, false
	}
	k := e.key
	if k.r == 'g' { // the tokenizer keeps g a plain key
		k = keypress{code: keyHome}
	}
	return b.handle(k)
}

func (b *browser) filterInput(e asksInput) (quit bool) {
	switch {
	case e.key.code == keyQuit:
		return true
	case e.erase:
		_, n := utf8.DecodeLastRuneInString(b.query)
		if n > 0 {
			b.setQuery(b.query[:len(b.query)-n])
		}
	case e.key.code == keyEnter:
		b.editing = false
		if len(b.terms()) == 0 {
			b.clearFilter()
		}
	case e.text != 0 && !unicode.IsControl(e.text):
		// The letters that are navigation keys elsewhere are text here.
		switch {
		case sanitize(string(e.text)) != string(e.text):
		case utf8.RuneCountInString(b.query) >= resumeFilterLimit:
			b.notice = fmt.Sprintf("The filter is limited to %d characters", resumeFilterLimit)
		default:
			b.setQuery(b.query + string(e.text))
		}
	case e.key.code == keyBack:
		b.clearFilter()
	case e.key.code == keyUp, e.key.code == keyDown, e.key.code == keyPgUp, e.key.code == keyPgDn,
		e.key.code == keyHome, e.key.code == keyEnd:
		b.handle(e.key)
	}
	return false
}

// filterLine is the filter as typed so far, its end kept in view.
func (b *browser) filterLine() string {
	q, cut := []rune(b.query), ""
	for len(q) > 0 && cells(string(q)) > max(b.w-5, 0) {
		q, cut = q[1:], "…"
	}
	return " /" + cut + string(q) + "▏"
}

// matchLabel is a session's label in width cells. When what matched would not show in it,
// as with the first prompt of a named session, the text around the match follows.
func (b *browser) matchLabel(s *transcript.Session, label string, width int) string {
	terms := b.terms()
	seen := foldCase(truncate(label, width))
	i := slices.IndexFunc(terms, func(term string) bool { return locateTerm(seen, term) < 0 })
	if i < 0 {
		return label
	}
	full := resumeShown(s)
	lower := foldCase(full)
	at := locateTerm(lower, terms[i])
	if at < 0 {
		return label
	}
	runes := []rune(full)
	from := max(utf8.RuneCountInString(lower[:at])-12, 0)
	return truncate(label, max(width/3, 1)) + " · …" + string(runes[from:])
}

// locateTerm is where in lower the term matches, as typed or close to it, or -1.
func locateTerm(lower, term string) int {
	if at := strings.Index(lower, term); at >= 0 {
		return at
	}
	found := -1
	eachWord(term, func(_ int, part string) bool {
		found = -1
		eachWord(lower, func(at int, w string) bool {
			if closeWord(part, w) {
				found = at
			}
			return found < 0
		})
		return found >= 0
	})
	return found
}
