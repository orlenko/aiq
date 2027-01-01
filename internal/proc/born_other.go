//go:build !windows

package proc

import (
	"errors"
	"time"
)

// Born and TerminateBorn serve the Windows service (internal/daemon/service_task.go),
// which no other system runs.

func Born(pid int) (time.Time, error) {
	return time.Time{}, errors.ErrUnsupported
}

func TerminateBorn(pid int, same func(born time.Time) bool, wait time.Duration) (bool, error) {
	return false, errors.ErrUnsupported
}
