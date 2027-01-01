//go:build windows

package main

import (
	"encoding/binary"
	"os"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/term"
)

// The Windows console delivers input as records, not bytes: a key going down, a key coming
// up, focus, mouse and size changes. A read of the handle as a file waits past the records
// that carry no character, so a reader blocked there cannot be stopped. readKeys therefore
// waits on the handle for a short while at a time and takes the records themselves.
//
// With ENABLE_VIRTUAL_TERMINAL_INPUT set, which term.MakeRaw does, the console sends an
// arrow or a function key as the characters of its escape sequence, one record each, so
// what comes out is what a Unix terminal would have sent.

var procReadConsoleInput = windows.NewLazySystemDLL("kernel32.dll").NewProc("ReadConsoleInputW")

const (
	consoleKeyEvent = 0x0001
	vkMenu          = 0x12 // Alt: a character composed on the number pad arrives as it comes up
)

// inputRecord is INPUT_RECORD: the kind of event, then a union that a key event fills.
type inputRecord struct {
	eventType uint16
	_         uint16
	event     [16]byte
}

// keyChars appends the UTF-16 units the records typed. half carries a first surrogate
// whose second half is in a later record.
func keyChars(units []uint16, records []inputRecord) []uint16 {
	for _, r := range records {
		if r.eventType != consoleKeyEvent {
			continue
		}
		down := binary.LittleEndian.Uint32(r.event[0:4]) != 0
		repeat := int(binary.LittleEndian.Uint16(r.event[4:6]))
		vk := binary.LittleEndian.Uint16(r.event[6:8])
		char := binary.LittleEndian.Uint16(r.event[10:12])
		if char == 0 || (!down && vk != vkMenu) {
			continue
		}
		for range max(repeat, 1) {
			units = append(units, char)
		}
	}
	return units
}

// encodeUnits turns UTF-16 units into UTF-8 and returns a trailing first surrogate, which
// waits for its second half.
func encodeUnits(units []uint16) (out []byte, rest []uint16) {
	if n := len(units); n > 0 && utf16.IsSurrogate(rune(units[n-1])) && units[n-1] < 0xdc00 {
		units, rest = units[:n-1], units[n-1:]
	}
	for _, r := range utf16.Decode(units) {
		out = utf8.AppendRune(out, r)
	}
	return out, rest
}

// escapeUnfinished says buf ends inside an escape sequence, so the rest of it is still on
// its way: a lone ESC, or a CSI or SS3 sequence with no final byte yet.
func escapeUnfinished(buf []byte) bool {
	i := len(buf) - 1
	for i >= 0 && buf[i] != 0x1b {
		i--
	}
	if i < 0 {
		return false
	}
	tail := buf[i:]
	switch {
	case len(tail) == 1:
		return true
	case tail[1] == '[':
		for _, c := range tail[2:] {
			if c >= 0x40 && c <= 0x7e {
				return false
			}
		}
		return true
	case tail[1] == 'O':
		return len(tail) < 3
	}
	return false
}

// readRecords takes the records waiting on console h, or none.
func readRecords(h windows.Handle) ([]inputRecord, error) {
	var waiting uint32
	if err := windows.GetNumberOfConsoleInputEvents(h, &waiting); err != nil {
		return nil, err
	}
	if waiting == 0 {
		return nil, nil
	}
	records := make([]inputRecord, min(waiting, 256))
	var read uint32
	ok, _, err := procReadConsoleInput.Call(uintptr(h), uintptr(unsafe.Pointer(&records[0])), uintptr(len(records)), uintptr(unsafe.Pointer(&read)))
	if ok == 0 {
		return nil, err
	}
	return records[:read], nil
}

// readKeys delivers what is typed on console fd until stop is called. stop returns once
// the reader has quit, so nothing in this process is left reading the console.
func readKeys(fd int) (keys <-chan []byte, stop func()) { return readKeysHanding(fd, 0, nil) }

// readKeysHanding is readKeys, but a read in hand when stop comes is still handed on, for up
// to hand, before the keys end. A read nobody takes in that time is dropped, and lost is set.
func readKeysHanding(fd int, hand time.Duration, lost *atomic.Bool) (keys <-chan []byte, stop func()) {
	h := windows.Handle(fd)
	out := make(chan []byte)
	quit := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer close(out)
		var units []uint16
		for {
			select {
			case <-quit:
				return
			default:
			}
			event, err := windows.WaitForSingleObject(h, 50)
			if event == uint32(windows.WAIT_TIMEOUT) {
				continue
			}
			if err != nil || event != windows.WAIT_OBJECT_0 {
				return
			}
			records, err := readRecords(h)
			if err != nil {
				return
			}
			units = keyChars(units, records)
			var read []byte
			read, units = encodeUnits(units)
			// An escape sequence is several records, which may not all be here yet. A
			// lone ESC is the Escape key, so the wait for the rest is short.
			for tries := 0; tries < 2 && escapeUnfinished(read); tries++ {
				if event, _ := windows.WaitForSingleObject(h, 15); event != windows.WAIT_OBJECT_0 {
					break
				}
				more, err := readRecords(h)
				if err != nil {
					return
				}
				units = keyChars(units, more)
				var next []byte
				next, units = encodeUnits(units)
				read = append(read, next...)
			}
			if len(read) == 0 {
				continue
			}
			select {
			case out <- read:
			case <-quit:
				if hand > 0 {
					select {
					case out <- read:
					case <-time.After(hand):
						if lost != nil {
							lost.Store(true)
						}
					}
				}
				return
			}
		}
	}()
	var once sync.Once
	return out, func() {
		once.Do(func() { close(quit) })
		<-done
	}
}

// consoleResized is the value watchResize sends: Windows has no SIGWINCH.
type consoleResized struct{}

func (consoleResized) Signal()        {}
func (consoleResized) String() string { return "console resized" }

// watchResize delivers a value each time the console window changes size, until stop is
// called. The size is asked for a few times a second: a size record would need the window
// input mode, and would be taken from the key reader's own records.
func watchResize() (resized <-chan os.Signal, stop func()) {
	out := make(chan os.Signal, 1)
	quit := make(chan struct{})
	done := make(chan struct{})
	fd := int(os.Stdout.Fd())
	go func() {
		defer close(done)
		w, h, _ := term.GetSize(fd)
		tick := time.NewTicker(200 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-quit:
				return
			case <-tick.C:
			}
			nw, nh, err := term.GetSize(fd)
			if err != nil || (nw == w && nh == h) {
				continue
			}
			w, h = nw, nh
			select {
			case out <- consoleResized{}:
			default:
			}
		}
	}()
	var once sync.Once
	return out, func() {
		once.Do(func() { close(quit) })
		<-done
	}
}

// screenOutput lets the console read escape sequences written to out, which a console
// opened by an older host does not do by itself. restore puts its mode back.
func screenOutput(out *os.File) (restore func()) {
	h := windows.Handle(out.Fd())
	var mode uint32
	if windows.GetConsoleMode(h, &mode) != nil {
		return func() {}
	}
	if mode&windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING != 0 {
		return func() {}
	}
	if windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING) != nil {
		return func() {}
	}
	return func() { windows.SetConsoleMode(h, mode) }
}
