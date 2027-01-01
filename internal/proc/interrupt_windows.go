//go:build windows

package proc

import (
	"os"
	"os/signal"
)

// IgnoreInterrupt leaves Ctrl+C and Ctrl+Break to the child on this console until restore
// is called. signal.Ignore does not do that on Windows: Go's console handler then reports
// the event as not handled, and Windows ends the process, and with it the job that holds
// the child. A signal that is asked for counts as handled, so this asks for it and never
// reads it.
func IgnoreInterrupt() (restore func()) {
	unread := make(chan os.Signal, 1)
	signal.Notify(unread, os.Interrupt)
	return func() { signal.Stop(unread) }
}
