package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/orlenko/aiq/internal/transcript"
)

func TestResumeTextMatch(t *testing.T) {
	s := transcript.Session{Title: "Deploy the Koza host", Turns: []transcript.Turn{
		{Source: transcript.Aiq, Prompt: "invisible nudge"},
		{Source: transcript.Human, Prompt: "please resume the app-history\n\twork on v0.9.8 for Ünal"},
		{Source: transcript.Human, Prompt: "later zebra"},
	}}
	text := newResumeText(&s)
	for _, c := range []struct {
		query     string
		exact, ok bool
	}{
		{"deploy koza", true, true},
		{"koza deploy", true, true}, // any order
		{"KOZA HISTORY", true, true},
		{"history work", true, true}, // across the line break
		{"ünal", true, true},
		{"v0.9.8", true, true},
		{"dply", false, true},        // letters left out
		{"reusme", false, true},      // swapped
		{"resjme", false, true},      // wrong
		{"ressume", false, true},     // extra
		{"rsume koza", false, true},  // missing, with one as typed
		{"reusm", false, true},       // a typo in a word not finished yet
		{"app-histroy", false, true}, // a typo in one part
		{"kzoa", false, false},       // too short to allow a typo
		{"dh", false, false},         // too short to abbreviate
		{"dpt", false, false},        // not in order
		{"deploy kubernetes", false, false},
		{"zebra", false, false}, // only the first prompt
		{"nudge", false, false}, // aiq typed it
		{"a-b", false, false},
		{"??", false, false},
	} {
		exact, ok := text.match(strings.Fields(foldCase(c.query)))
		if exact != c.exact || ok != c.ok {
			t.Errorf("%q: exact %v ok %v, want %v %v", c.query, exact, ok, c.exact, c.ok)
		}
	}
}

func TestOneTypoNeverPanics(t *testing.T) {
	letters := []string{""}
	for range 5 {
		for _, s := range letters {
			letters = append(letters, s+"a", s+"b")
		}
		if len(letters) > 400 {
			break
		}
	}
	for _, p := range letters {
		for _, w := range letters {
			oneTypo([]rune(p), []rune(w))
		}
	}
	if oneTypo([]rune("abcde"), []rune("abxxe")) || oneTypo([]rune("abcdef"), []rune("abcd")) {
		t.Fatal("two typos matched")
	}
}

func filterFixture() *browser {
	now := time.Date(2026, 9, 16, 12, 0, 0, 0, time.Local)
	session := func(id, title, prompt string, worker bool) transcript.Session {
		return transcript.Session{Provider: "claude", ID: id, Title: title, Updated: now, Worker: worker,
			Turns: []transcript.Turn{{Source: transcript.Human, Prompt: prompt, Started: now, Ended: now}}}
	}
	b := newBrowser("/w", []transcript.Session{
		session("newest", "", "deplyo the invented site", false), // misspelt in the session itself
		session("jkhlgq", "", "jkhlgG qrab keys", false),
		session("worker", "", "deploy from a worker", true),
		session("exact1", "", "deploy the invented site", false),
		session("titled", "Garden", strings.Repeat("filler ", 40)+"watering schedule for the deploy", false),
	}, nil, false)
	b.now, b.w, b.h = now, 100, 20
	return b
}

// feed types bytes as the terminal sends them, an Escape on its own included.
func (b *browser) feed(text string) (pick *transcript.Session, done bool) {
	tokens := asksTokenizer{literal: true}
	for _, e := range append(tokens.feed([]byte(text)), tokens.flush()...) {
		if pick, done = b.input(e); done {
			return pick, done
		}
	}
	return nil, false
}

func shownIDs(b *browser) string {
	var ids []string
	for _, s := range b.list {
		ids = append(ids, s.ID)
	}
	return strings.Join(ids, " ")
}

func screen(b *browser) string {
	var out strings.Builder
	for _, l := range b.render() {
		out.WriteString(l.text + "\n")
	}
	return out.String()
}

func TestResumeFilterOrderAndKeys(t *testing.T) {
	b := filterFixture()
	b.feed("/deploy")
	if got := shownIDs(b); got != "exact1 titled newest" || b.hiddenWorkers() != 1 {
		t.Fatalf("matches %q, %d workers hidden", got, b.hiddenWorkers())
	}
	b.feed("\x1b[B")
	if b.current().ID != "titled" || !b.editing {
		t.Fatalf("arrows move while typing: %s", b.current().ID)
	}
	if _, done := b.feed("\r"); done || b.editing || b.view != viewSessions || b.current().ID != "titled" {
		t.Fatal("enter keeps the filter and the selection, and opens nothing")
	}
	b.feed("a")
	if got := shownIDs(b); got != "worker exact1 titled newest" || b.current().ID != "titled" {
		t.Fatalf("workers with a filter: %q, on %s", got, b.current().ID)
	}
	b.feed("a")
	if pick, done := b.feed("r"); !done || pick.ID != "titled" {
		t.Fatalf("r resumes the selected match: %v %v", pick, done)
	}
	if _, done := b.feed("\x1b"); done || b.query != "" || shownIDs(b) != "newest jkhlgq exact1 titled" || b.current().ID != "titled" {
		t.Fatalf("esc clears the filter and keeps the selection: %q %q", b.query, shownIDs(b))
	}
	if _, done := b.feed("\x1b"); !done {
		t.Fatal("esc with no filter quits")
	}
}

func TestResumeFilterTypesCommandLetters(t *testing.T) {
	b := filterFixture()
	if pick, done := b.feed("/jkhlgG qrab"); done || pick != nil || b.query != "jkhlgG qrab" || shownIDs(b) != "jkhlgq" || b.workers {
		t.Fatalf("query %q shows %q", b.query, shownIDs(b))
	}
	b.feed("\x7f\x7f")
	if b.query != "jkhlgG qr" || !b.editing {
		t.Fatalf("backspace edits: %q", b.query)
	}
	// Esc while typing clears and does not close the browser.
	if _, done := b.feed("\x1b"); done || b.editing || b.query != "" || len(b.list) != 4 {
		t.Fatal("esc while typing")
	}
	b.feed("/\x7f")
	if !b.editing {
		t.Fatal("backspace on an empty filter does nothing")
	}
	if _, done := b.feed("\x03"); !done {
		t.Fatal("ctrl-c quits while typing")
	}
}

func TestResumeFilterDropsPaste(t *testing.T) {
	for _, typed := range []string{"", "/"} {
		b := filterFixture()
		b.feed(typed)
		if pick, done := b.feed("\x1b[200~deploy\rr\x1b[201~"); done || pick != nil || b.query != "" {
			t.Fatalf("after %q a paste acted: %v %q", typed, done, b.query)
		}
		if !strings.Contains(screen(b), "Pasted text does nothing here") {
			t.Fatalf("no word about the paste:\n%s", screen(b))
		}
	}
}

func TestResumeFilterScreen(t *testing.T) {
	b := filterFixture()
	b.feed("/watering")
	got := screen(b)
	for _, want := range []string{"1 session · filter: watering", "Garden · …", "watering schedule", " /watering▏", "enter keep"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	b.feed("zzz")
	if got = screen(b); !strings.Contains(got, "no session name or first prompt matches") {
		t.Errorf("no matches:\n%s", got)
	}
	// Nothing is selected, so nothing resumes or opens.
	b.feed("\r")
	if pick, done := b.feed("r\r"); done || pick != nil || b.view != viewSessions {
		t.Fatal("a command acted on an empty list")
	}
	for w := 1; w < 100; w += 7 {
		for h := 0; h < 12; h++ {
			b.w, b.h = w, h
			b.render()
		}
	}
	b.w, b.h = 100, 20
	b.feed("/" + strings.Repeat("x", resumeFilterLimit+5))
	if n := len(b.query); n != resumeFilterLimit || !strings.Contains(screen(b), "limited to") {
		t.Fatalf("%d characters:\n%s", n, screen(b))
	}
}

func TestResumeBrowserHomeKey(t *testing.T) {
	b := filterFixture()
	b.feed("G")
	if b.sel != 3 {
		t.Fatalf("G selects %d", b.sel)
	}
	if b.feed("g"); b.sel != 0 {
		t.Fatalf("g selects %d", b.sel)
	}
}

func BenchmarkResumeFilterKeystroke(b *testing.B) {
	var all []transcript.Session
	for i := range 1000 {
		var p strings.Builder
		for j := range 1000 {
			fmt.Fprintf(&p, "word%d ", (i*31+j*17)%5000)
		}
		all = append(all, transcript.Session{ID: fmt.Sprint(i), Turns: []transcript.Turn{{Source: transcript.Human, Prompt: p.String()}}})
	}
	br := newBrowser("/w", all, nil, false)
	br.setQuery("x")
	b.ResetTimer()
	for b.Loop() {
		br.setQuery("wrod49 missing")
	}
}
