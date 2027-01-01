//go:build windows

package proc

import (
	"os/exec"
	"syscall"
)

// NewGroup starts cmd in a new process group. Windows has no signal that reaches a group.
func NewGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

// TermGroup ends cmd. Windows has no polite stop a console program without a window would
// see, so this is the same forced stop as KillGroup.
func TermGroup(cmd *exec.Cmd) error { return KillGroup(cmd) }

// KillGroup ends cmd itself, through the handle Go holds for it, so it can never reach
// another process that reused the PID; after cmd has exited it returns an error and does
// nothing. What calls this runs a provider through `aiq __launch`, which holds the CLI in
// a job object that ends with it (see Exec), so ending cmd ends the CLI's tree too.
func KillGroup(cmd *exec.Cmd) error { return cmd.Process.Kill() }

// GroupAlive is false on Windows: once cmd has exited, its job has ended what it held, so
// there is no group left to wait for.
func GroupAlive(cmd *exec.Cmd) bool { return false }
