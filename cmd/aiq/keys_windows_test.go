//go:build windows

package main

import (
	"encoding/binary"
	"testing"
)

// keyRecord is a console key event: a key going down or coming up, with the character it
// typed, if any.
func keyRecord(down bool, vk, char uint16, repeat uint16) inputRecord {
	r := inputRecord{eventType: consoleKeyEvent}
	if down {
		binary.LittleEndian.PutUint32(r.event[0:4], 1)
	}
	binary.LittleEndian.PutUint16(r.event[4:6], repeat)
	binary.LittleEndian.PutUint16(r.event[6:8], vk)
	binary.LittleEndian.PutUint16(r.event[10:12], char)
	return r
}

// typed is what the screens would read from records.
func typed(records ...inputRecord) string {
	out, _ := encodeUnits(keyChars(nil, records))
	return string(out)
}

// A key gives its character as it goes down, and nothing as it comes up, so a letter is
// read once. Keys with no character, and records that are not keys, give nothing.
func TestKeyCharsReadsEachKeyOnce(t *testing.T) {
	got := typed(
		keyRecord(true, 'Q', 'q', 1), keyRecord(false, 'Q', 'q', 1),
		keyRecord(true, 0x10, 0, 1),    // Shift alone
		inputRecord{eventType: 0x0010}, // focus
		keyRecord(true, 'A', 'a', 3),
	)
	if got != "qaaa" {
		t.Errorf("read %q, want %q", got, "qaaa")
	}
}

// With virtual terminal input on, an arrow key is the characters of its escape sequence,
// one record each.
func TestKeyCharsReadsAnEscapeSequence(t *testing.T) {
	got := typed(keyRecord(true, 0, 0x1b, 1), keyRecord(true, 0, '[', 1), keyRecord(true, 0, 'A', 1))
	if got != "\x1b[A" {
		t.Errorf("read %q", got)
	}
	if keys := parseKeys([]byte(got)); len(keys) != 1 || keys[0].code != keyUp {
		t.Errorf("parsed %+v, want the up key", keys)
	}
}

// A character composed with Alt and the number pad arrives as Alt comes up.
func TestKeyCharsReadsAltNumpadCharacter(t *testing.T) {
	if got := typed(keyRecord(false, vkMenu, 'é', 1)); got != "é" {
		t.Errorf("read %q", got)
	}
}

// A character outside the basic plane is two records. Its first half waits for the second.
func TestEncodeUnitsKeepsHalfASurrogatePair(t *testing.T) {
	units := keyChars(nil, []inputRecord{keyRecord(true, 0, 0xd83d, 1)})
	out, rest := encodeUnits(units)
	if len(out) != 0 || len(rest) != 1 {
		t.Fatalf("half a pair gave %q and %v", out, rest)
	}
	out, rest = encodeUnits(keyChars(rest, []inputRecord{keyRecord(true, 0, 0xde00, 1)}))
	if string(out) != "\U0001F600" || len(rest) != 0 {
		t.Errorf("the pair gave %q and %v", out, rest)
	}
}

func TestEscapeUnfinished(t *testing.T) {
	for in, want := range map[string]bool{
		"":           false,
		"q":          false,
		"\x1b":       true,
		"\x1b[":      true,
		"\x1b[1;5":   true,
		"\x1b[A":     false,
		"\x1b[5~":    false,
		"\x1bO":      true,
		"\x1bOP":     false,
		"\x1bq":      false,
		"a\x1b[Ab":   false,
		"\x1b[A\x1b": true,
	} {
		if got := escapeUnfinished([]byte(in)); got != want {
			t.Errorf("%q: %v, want %v", in, got, want)
		}
	}
}
