//go:build windows

package proc

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Parent reports the parent pid and executable name (such as "cmd.exe") of pid, from a
// snapshot of the process table. Windows keeps a parent's pid after the parent exits,
// so the parent may since have exited and its number been reused; callers use the
// answer only to recognise a shape, never to signal the process.
func Parent(pid int) (ppid int, exe string, err error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return 0, "", fmt.Errorf("process snapshot: %w", err)
	}
	defer windows.CloseHandle(snap)
	var e windows.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		if int(e.ProcessID) == pid {
			return int(e.ParentProcessID), windows.UTF16ToString(e.ExeFile[:]), nil
		}
	}
	return 0, "", fmt.Errorf("process %d not found", pid)
}
