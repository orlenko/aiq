//go:build !windows

package proc

import "errors"

// Parent is used only on Windows, where a launch is a child of aiq; see Exec.
func Parent(pid int) (ppid int, exe string, err error) {
	return 0, "", errors.New("proc.Parent is implemented on Windows only")
}
