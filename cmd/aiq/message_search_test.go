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
		{"kozza", false, false}, // a typo is for matchTypos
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

func TestMessageQueryTypos(t *testing.T) {
	const text = "Invented plan:\n  the migrations deploy to the\tKoza host at 1f3ac, for Café Вокзал and a modern \"check list\"."
	for _, c := range []struct {
		query, shows string // shows is "" for no match
	}{
		{"kozza", "Koza"},                    // extra
		{"deplo", "deploy"},                  // part of a word, as typed
		{"dploy", "deploy"},                  // missing
		{"deplou", "deploy"},                 // wrong
		{"deplyo koza", "Koza"},              // swapped, beside a word as typed
		{"migratoin", "migrations"},          // in the start of a longer word
		{"invnted plan: deplyo", "Invented"}, // two words, one typo each
		{"вокзла", "Вокзал"},
		{"model", ""},           // modern is not one typo away
		{"dpeloy hots", ""},     // a short word must be there as typed
		{"dpelyo", ""},          // two typos
		{"1f3ad", ""},           // an id
		{"deplyo nowhere", ""},  // every word counts
		{`"deplyo"`, ""},        // quoted
		{`deplyo "deplyo"`, ""}, // quoted as well
		{`"chekc list"`, ""},    // in a phrase
		{`deplyo "list check"`, ""},
		{`deplyo "check list"`, "check list"},
	} {
		excerpt, ok := newMessageQuery(c.query).matchTypos(text)
		if ok != (c.shows != "") || !strings.Contains(excerpt, c.shows) {
			t.Errorf("%s: %q, ok %v, want %q", c.query, excerpt, ok, c.shows)
		}
	}
}

// Text without spaces is one long word, and the mod refuses an excerpt over 2048 bytes.
func TestMessageQueryTypoInALongWord(t *testing.T) {
	long := strings.Repeat("東", 3000)
	excerpt, ok := newMessageQuery("migratoin").matchTypos("the migration" + long + " ran")
	if !ok || !strings.Contains(excerpt, "the migration") || len(excerpt) > 2048 || !utf8.ValidString(excerpt) {
		t.Errorf("%d bytes, ok %v", len(excerpt), ok)
	}
	if _, ok := newMessageQuery("deplyo").matchTypos("deploy" + long); ok {
		t.Error("a short word matched the start of a long one")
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
	b.Run("typos", func(b *testing.B) {
		q := newMessageQuery("habror zebra")
		b.SetBytes(int64(len(text)))
		for b.Loop() {
			q.match(text)
			q.matchTypos(text)
		}
	})
	b.Run("literal", func(b *testing.B) { // what the search did before terms
		b.SetBytes(int64(len(text)))
		for b.Loop() {
			_ = strings.Contains(strings.ToLower(text), "harbor zebra")
		}
	})
}
