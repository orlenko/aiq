package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/orlenko/aiq/internal/paths"
)

// Windows will not delete a program that is running. A shim in use still goes from its
// name, so the command no longer reaches aiq.
func TestRemoveShimInUse(t *testing.T) {
	t.Setenv("AIQ_DATA_DIR", t.TempDir())
	if err := os.MkdirAll(paths.ShimsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	// Any program that runs for a while stands in for the shim.
	program, err := os.ReadFile(filepath.Join(os.Getenv("SystemRoot"), "System32", "PING.EXE"))
	if err != nil {
		t.Fatal(err)
	}
	shim := paths.ShimPath("claude")
	if err := os.WriteFile(shim, program, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(shim, "-n", "60", "127.0.0.1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	defer cmd.Process.Kill()
	if err := cmdShim([]string{"uninstall"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(shim); !os.IsNotExist(err) {
		t.Errorf("the shim is still at %s: %v", shim, err)
	}
}
