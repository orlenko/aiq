package proc

import (
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// TestInterruptHelper is aiq, or the CLI aiq runs, in a copy of the test binary. The CLI
// exits 42 when Ctrl+Break reaches it.
func TestInterruptHelper(t *testing.T) {
	role := os.Getenv("AIQ_TEST_INTERRUPT")
	if role == "" {
		t.Skip("helper for TestInterruptIsLeftToTheChild")
	}
	if role == "cli" {
		got := make(chan os.Signal, 1)
		signal.Notify(got, os.Interrupt)
		if err := os.WriteFile(os.Getenv("AIQ_TEST_READY"), nil, 0o600); err != nil {
			os.Exit(98)
		}
		select {
		case <-got:
			time.Sleep(500 * time.Millisecond) // time for an aiq that does not wait to go first
			os.Exit(42)
		case <-time.After(20 * time.Second):
			os.Exit(43)
		}
	}
	argv := []string{os.Args[0], "-test.run=^TestInterruptHelper$", "-test.count=1"}
	env := append(SanitizeEnv(os.Environ(), "AIQ_TEST_INTERRUPT"), "AIQ_TEST_INTERRUPT=cli")
	if role == "exec" {
		Exec(argv[0], argv, env)
		os.Exit(99)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = env
	code, err := Wait(cmd)
	if err != nil {
		os.Exit(99)
	}
	os.Exit(code)
}

// Ctrl+C belongs to the CLI: aiq outlives it, waits for the CLI and passes on its exit
// code. The test sends Ctrl+Break, the one of the two that can be sent to a process group;
// Go handles both the same way.
func TestInterruptIsLeftToTheChild(t *testing.T) {
	for _, role := range []string{"exec", "wait"} {
		t.Run(role, func(t *testing.T) {
			ready := filepath.Join(t.TempDir(), "ready")
			cmd := exec.Command(os.Args[0], "-test.run=^TestInterruptHelper$", "-test.count=1")
			cmd.Env = append(os.Environ(), "AIQ_TEST_INTERRUPT="+role, "AIQ_TEST_READY="+ready)
			cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				if _, err := os.Stat(ready); err == nil {
					break
				}
				if time.Now().After(deadline) {
					cmd.Process.Kill()
					cmd.Wait()
					t.Fatal("the CLI did not start")
				}
			}
			if err := windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, uint32(cmd.Process.Pid)); err != nil {
				cmd.Process.Kill()
				cmd.Wait()
				t.Fatal(err)
			}
			err := cmd.Wait()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != 42 {
				t.Fatalf("aiq ended with %v, want the CLI's exit code 42", err)
			}
		})
	}
}
