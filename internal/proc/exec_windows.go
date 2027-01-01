//go:build windows

package proc

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Exec stands in for exec(2), which Windows does not have. It runs path as a child
// with this process's console and standard handles, waits for it, and exits with its
// exit code, so to the caller's shell aiq and the CLI are one command, as they are on
// Unix. It returns only when the child could not be started.
//
// The child runs in a job object that ends every process left in it when aiq's handle
// closes, which happens when aiq exits for any reason: a CLI does not outlive the aiq
// that holds its lease. The job allows breakaway, so a program that asks to outlive
// its parent (CREATE_BREAKAWAY_FROM_JOB) still can.
//
// Ctrl+C and Ctrl+Break reach every process on the console. aiq ignores Ctrl+C while
// the child runs and leaves it to the child, as the parent of a foreground Unix process
// does. Closing the console still ends aiq, and with it the job.
//
// Between the child's start and its assignment to the job there is a short window in
// which a process it starts is not in the job. A CLI starts nothing that early.
//
// A CLI installed as a batch file (codex.cmd) runs under cmd.exe; see command.
func Exec(path string, argv, env []string) error {
	cmd, err := command(path, argv, env)
	if err != nil {
		return err
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	job, err := newKillOnCloseJob()
	if err != nil {
		return fmt.Errorf("starting %s: %w", path, err)
	}
	signal.Ignore(os.Interrupt)
	if err := cmd.Start(); err != nil {
		signal.Reset(os.Interrupt)
		windows.CloseHandle(job)
		return err
	}
	if err := assignToJob(job, cmd.Process.Pid); err != nil {
		// Without the job the CLI could outlive aiq; stop it rather than run it loose.
		cmd.Process.Kill()
		cmd.Wait()
		signal.Reset(os.Interrupt)
		windows.CloseHandle(job)
		return fmt.Errorf("starting %s: %w", path, err)
	}
	err = cmd.Wait()
	code := 0
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		code = exitErr.ExitCode()
	default:
		fmt.Fprintf(os.Stderr, "aiq: waiting for %s: %v\n", path, err)
		code = 1
	}
	// Exiting closes the job handle, which ends whatever the CLI left in the job.
	os.Exit(code)
	return nil
}

// newKillOnCloseJob creates an unnamed job object whose processes end when its last
// handle closes.
func newKillOnCloseJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, fmt.Errorf("create job object: %w", err)
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		windows.CloseHandle(job)
		return 0, fmt.Errorf("configure job object: %w", err)
	}
	return job, nil
}

// assignToJob puts the process pid into job. It opens pid by number, which is safe
// while aiq's exec.Cmd holds the child's handle and has not waited for it: the number
// cannot be reused before then.
func assignToJob(job windows.Handle, pid int) error {
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return fmt.Errorf("open child process: %w", err)
	}
	defer windows.CloseHandle(h)
	if err := windows.AssignProcessToJobObject(job, h); err != nil {
		return fmt.Errorf("assign child to job object: %w", err)
	}
	return nil
}
