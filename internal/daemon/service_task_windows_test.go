package daemon

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/orlenko/aiq/internal/proc"
)

// winQuote's output reads back, through Windows' own parser, as the arguments it quoted.
func TestWinQuoteRoundTrips(t *testing.T) {
	args := []string{`C:\Program Files\aiq\aiq.exe`, `plain`, ``, `a "quoted" word`, `trailing\`, `C:\dir with space\`,
		`back\\"slash`, "tab\there", `\\server\share`}
	var line []string
	for _, a := range args {
		line = append(line, winQuote(a))
	}
	got, err := windows.DecomposeCommandLine("prog " + strings.Join(line, " "))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(args)+1 {
		t.Fatalf("got %d arguments %q, want %d", len(got), got, len(args)+1)
	}
	for i, a := range args {
		if got[i+1] != a {
			t.Errorf("argument %d: got %q, want %q", i, got[i+1], a)
		}
	}
}

// The task starts aiq __service hidden, with the service's files and arguments, for the
// installing user; Runs recognises its own binary and only that.
func TestTaskDefinition(t *testing.T) {
	t.Setenv("AIQ_DATA_DIR", t.TempDir())
	s := Service{Label: "dev.aiq.test", Description: "test & co", Args: []string{"daemon", "run"}, LogName: "test.log"}
	def, err := s.taskXML(`C:\Program Files\aiq\aiq.exe`)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"<Command>conhost.exe</Command>",
		`--headless &quot;C:\Program Files\aiq\aiq.exe&quot; __service dev.aiq.test`,
		" -- daemon run</Arguments>",
		"<Description>test &amp; co</Description>",
		"<LogonType>InteractiveToken</LogonType>",
		"<RunLevel>LeastPrivilege</RunLevel>",
		"<MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>",
		"<ExecutionTimeLimit>PT0S</ExecutionTimeLimit>",
	} {
		if !strings.Contains(def, want) {
			t.Errorf("definition lacks %q:\n%s", want, def)
		}
	}
	if runs, err := s.Runs(`C:\x\aiq.exe`); runs || err != nil {
		t.Fatalf("with nothing installed: %v, %v", runs, err)
	}
	if err := os.MkdirAll(servicesDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	mine, _ := s.taskXML(`C:\x a\aiq.exe`)
	if err := os.WriteFile(s.taskXMLPath(), utf16File(mine), 0o600); err != nil {
		t.Fatal(err)
	}
	if runs, err := s.Runs(`C:\x a\aiq.exe`); !runs || err != nil {
		t.Errorf("own binary: %v, %v", runs, err)
	}
	for _, other := range []string{`C:\x a\ai.exe`, `C:\y\aiq.exe`} {
		if runs, _ := s.Runs(other); runs {
			t.Errorf("sees %s", other)
		}
	}
}

// TestServiceStandIn is a process that stands in for a running service or for an
// unrelated aiq: it waits to be ended. It is a no-op unless a test started it.
func TestServiceStandIn(t *testing.T) {
	if os.Getenv("AIQ_TEST_STAND_IN") == "" {
		t.Skip("helper for the service pid tests")
	}
	time.Sleep(2 * time.Minute)
}

// standIn starts a copy of this test binary named aiq.exe and returns its pid.
func standIn(t *testing.T) int {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "aiq.exe")
	b, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, b, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestServiceStandIn$", "-test.count=1")
	cmd.Env = append(os.Environ(), "AIQ_TEST_STAND_IN=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	return cmd.Process.Pid
}

func pidTestService(t *testing.T) Service {
	t.Helper()
	t.Setenv("AIQ_DATA_DIR", t.TempDir())
	if err := os.MkdirAll(servicesDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	old := manage
	manage = func(string, ...string) ([]byte, error) { return nil, nil }
	t.Cleanup(func() { manage = old })
	return Service{Label: "dev.aiq.test"}
}

// A pid file names the service only with the creation time it recorded: no file, a
// garbled one, a dead pid, or a live pid that another process now has all read as not
// running.
func TestTaskPIDNeedsTheRecordedProcess(t *testing.T) {
	s := pidTestService(t)
	if s.taskPID() != 0 {
		t.Fatal("no pid file read as running")
	}
	pid := standIn(t)
	born, err := proc.Born(pid)
	if err != nil {
		t.Fatal(err)
	}
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(s.PIDPath(), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(fmt.Sprintf("%d %d\n", pid, born.UnixNano()))
	if got := s.taskPID(); got != pid {
		t.Errorf("the recorded process: taskPID = %d, want %d", got, pid)
	}
	if active, err := s.Active(); !active || err != nil {
		t.Errorf("Active: %v, %v", active, err)
	}
	write(fmt.Sprintf("%d %d\n", pid, born.UnixNano()-int64(time.Hour)))
	if s.taskPID() != 0 {
		t.Error("a pid that another process now has read as the service")
	}
	for _, text := range []string{"not a pid", "", "0\n", fmt.Sprintf("%d x\n", pid), fmt.Sprintf("%d 1 2\n", pid)} {
		write(text)
		if s.taskPID() != 0 {
			t.Errorf("pid file %q read as running", text)
		}
	}
	if active, err := s.Active(); active || err != nil {
		t.Errorf("Active: %v, %v", active, err)
	}
}

// Stopping the service ends the process the pid file recorded and no other. A file left
// by a service that has gone, whose number an unrelated aiq.exe now has (a long
// session's runner, say), must not end that process.
func TestStopTaskEndsOnlyTheRecordedProcess(t *testing.T) {
	s := pidTestService(t)
	pid := standIn(t)
	born, err := proc.Born(pid)
	if err != nil {
		t.Fatal(err)
	}
	// The stale file: this pid, but the creation time of the service that had it before.
	stale := fmt.Sprintf("%d %d\n", pid, born.UnixNano()-int64(time.Hour))
	if err := os.WriteFile(s.PIDPath(), []byte(stale), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.stopTask(); err != nil {
		t.Fatal(err)
	}
	if !proc.Alive(pid) {
		t.Fatal("stopping the service ended an unrelated aiq.exe that had its old pid")
	}
	if _, err := os.Stat(s.PIDPath()); err == nil {
		t.Error("the stale pid file stayed")
	}

	if err := os.WriteFile(s.PIDPath(), []byte(fmt.Sprintf("%d %d\n", pid, born.UnixNano())), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.stopTask(); err != nil {
		t.Fatal(err)
	}
	if proc.Alive(pid) {
		t.Error("the service is still running after being stopped")
	}
	if _, err := os.Stat(s.PIDPath()); err == nil {
		t.Error("the pid file stayed")
	}
}

// A pid file from before the creation time was recorded holds the pid alone. It names
// the service only while that pid's process is an aiq.exe older than the file.
func TestStopTaskReadsAPIDFileWithoutACreationTime(t *testing.T) {
	s := pidTestService(t)
	pid := standIn(t)
	if err := os.WriteFile(s.PIDPath(), []byte(fmt.Sprintf("%d\n", pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	// Written before this process started: the number has changed hands since.
	before := time.Now().Add(-time.Hour)
	if err := os.Chtimes(s.PIDPath(), before, before); err != nil {
		t.Fatal(err)
	}
	if s.taskPID() != 0 {
		t.Error("a process younger than the pid file read as the service")
	}
	if err := s.stopTask(); err != nil {
		t.Fatal(err)
	}
	if !proc.Alive(pid) {
		t.Fatal("stopping the service ended a process younger than its pid file")
	}

	// Not an aiq.exe: this test binary, older than the file it writes.
	if err := os.WriteFile(s.PIDPath(), []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	if s.taskPID() != 0 {
		t.Error("a pid whose process is not aiq read as the service")
	}

	// The service itself: an aiq.exe that wrote the file after it started.
	if err := os.WriteFile(s.PIDPath(), []byte(fmt.Sprintf("%d\n", pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := s.taskPID(); got != pid {
		t.Errorf("taskPID = %d, want %d", got, pid)
	}
	if err := s.stopTask(); err != nil {
		t.Fatal(err)
	}
	if proc.Alive(pid) {
		t.Error("the service is still running after being stopped")
	}
}

// Install refuses a carried variable it cannot save as one line, before registering
// anything.
func TestTaskInstallRefusesAMultiLineValue(t *testing.T) {
	t.Setenv("AIQ_DATA_DIR", t.TempDir())
	t.Setenv("AIQ_TEST_CARRIED", "C:\a\nb")
	var calls []string
	old := manage
	manage = func(name string, args ...string) ([]byte, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		return nil, nil
	}
	t.Cleanup(func() { manage = old })
	s := Service{Label: "dev.aiq.test", Args: []string{"daemon", "run"}, Env: []string{"AIQ_TEST_CARRIED"}}
	if _, err := s.Install(`C:\x\aiq.exe`); err == nil || !strings.Contains(err.Error(), "line break") {
		t.Fatalf("install: %v", err)
	}
	if len(calls) != 0 {
		t.Errorf("registered despite the refusal: %q", calls)
	}
	if _, err := os.Stat(filepath.Join(servicesDir(), "dev.aiq.test.xml")); err == nil {
		t.Error("wrote the definition despite the refusal")
	}
}
