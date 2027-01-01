//go:build !windows

package proc

import (
	"os"
	"os/signal"
	"syscall"
)

// IgnoreInterrupt leaves Ctrl+C and Ctrl+\ to the child on this terminal until restore is
// called.
func IgnoreInterrupt() (restore func()) {
	signal.Ignore(os.Interrupt, syscall.SIGQUIT)
	return func() { signal.Reset(os.Interrupt, syscall.SIGQUIT) }
}
