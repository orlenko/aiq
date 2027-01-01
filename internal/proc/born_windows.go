//go:build windows

package proc

import (
	"errors"
	"fmt"
	"time"

	"golang.org/x/sys/windows"
)

// Born is when the process pid was created. Windows hands a pid to a new process as
// soon as the old one is gone, but a pid together with its creation time names one
// process for good.
func Born(pid int) (time.Time, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return time.Time{}, err
	}
	defer windows.CloseHandle(h)
	return born(h)
}

func born(h windows.Handle) (time.Time, error) {
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &created, &exited, &kernel, &user); err != nil {
		return time.Time{}, err
	}
	return time.Unix(0, created.Nanoseconds()), nil
}

// TerminateBorn ends the process pid at once and waits up to wait for it to be gone,
// but only if same accepts its creation time. The check, the end and the wait all use
// one handle, so the number cannot pass to another process between them. ended is false
// when pid names no process or one same does not accept: nothing was touched.
func TerminateBorn(pid int, same func(born time.Time) bool, wait time.Duration) (ended bool, err error) {
	const rights = windows.PROCESS_QUERY_LIMITED_INFORMATION | windows.PROCESS_TERMINATE | windows.SYNCHRONIZE
	h, err := windows.OpenProcess(rights, false, uint32(pid))
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		// Not this user's to end. Say so only if it is the process meant.
		if at, bornErr := Born(pid); bornErr != nil || !same(at) {
			return false, nil
		}
		return false, err
	}
	if err != nil {
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			return false, nil // no such process
		}
		return false, err
	}
	defer windows.CloseHandle(h)
	at, err := born(h)
	if err != nil {
		return false, err
	}
	if !same(at) {
		return false, nil
	}
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err == nil && code != stillActive {
		return false, nil // already exited; the handle only kept its record
	}
	if err := windows.TerminateProcess(h, 1); err != nil {
		return false, err
	}
	event, err := windows.WaitForSingleObject(h, uint32(wait.Milliseconds()))
	if err != nil {
		return false, err
	}
	if event != windows.WAIT_OBJECT_0 {
		return false, fmt.Errorf("still running %s after being ended", wait)
	}
	return true, nil
}
