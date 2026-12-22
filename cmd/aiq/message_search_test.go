package main

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestMessageQuery(t *testing.T) {
	const text = "Invented plan:\n  deploy to the\tKoza host, then \"check it\" for Café and say \"done."
	for _, c := range []struct {
		query     string
		exact, ok bool
	}{
		{"deploy", true, true},
		{"koza deploy", false, true},
		{"the koza", true, true}, // across the tab
		{"plan: deploy", true, true},
		{"CAFÉ inven", false, true}, // case, and part of a word
		{`"koza host"`, true, true},
		{`"host koza"`, false, false},
		{`“koza host” plan`, false, true},
		{`plan "to  the koza"`, false, true},
		{`"check it"`, true, true},
		{`then "check it" for`, true, true}, // the marks are in the message
		{`"done`, true, true},               // no partner: text
		{`"plan" "nowhere"`, false, false},
		{"koza nowhere", false, false},
		{"kozza", false, false}, // no typos
		{`""`, false, false},
	} {
		excerpt, exact, ok := newMessageQuery(c.query).match(text)
		if exact != c.exact || ok != c.ok || ok == (excerpt == "") {
			t.Errorf("%s: %q exact %v ok %v, want %v %v", c.query, excerpt, exact, ok, c.exact, c.ok)
		}
	}
	if _, _, ok := newMessageQuery(`"`).match(text); !ok {
		t.Error("a lone quote mark is text")
	}
}

func TestMessageQueryExcerpt(t *testing.T) {
	far := strings.Repeat("filler ", 40)
	excerpt, _, ok := newMessageQuery("zebra apple tree").match("an apple tree " + far + "one zebra")
	// The text around both far-apart words, and tree once, since it shows beside apple.
	if !ok || !strings.Contains(excerpt, "one zebra") || strings.Count(excerpt, "an apple tree") != 1 || strings.Count(excerpt, "tree") != 1 {
		t.Errorf("excerpt %q", excerpt)
	}
	// The mod refuses an excerpt over 2048 bytes.
	var many, text []string
	for r := 'a'; r <= 'z'; r++ {
		many = append(many, strings.Repeat(string(r), 8))
		text = append(text, strings.Repeat(string(r), 8), strings.Repeat("東", 100))
	}
	excerpt, _, ok = newMessageQuery(strings.Join(many, " ")).match(strings.Join(text, " "))
	if !ok || len(excerpt) > 2048 || !utf8.ValidString(excerpt) {
		t.Errorf("%d bytes, ok %v", len(excerpt), ok)
	}
}

func BenchmarkMessageQuery(b *testing.B) {
	text := strings.Repeat("An ordinary line about the invented harbor.\n", 100)
	for name, query := range map[string]string{"absent": "harbor zebra", "words": "harbor ordinary"} {
		b.Run(name, func(b *testing.B) {
			q := newMessageQuery(query)
			b.SetBytes(int64(len(text)))
			for b.Loop() {
				q.match(text)
			}
		})
	}
	b.Run("literal", func(b *testing.B) { // what the search did before terms
		b.SetBytes(int64(len(text)))
		for b.Loop() {
			_ = strings.Contains(strings.ToLower(text), "harbor zebra")
		}
	})
}
