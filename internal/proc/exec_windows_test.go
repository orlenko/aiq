package proc

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// TestExecHelper runs Exec in a copy of the test binary, as aiq would run a CLI: its exit
// code is the helper's exit code. It is a no-op outside that copy.
func TestExecHelper(t *testing.T) {
	cmdline := os.Getenv("AIQ_TEST_EXEC")
	if cmdline == "" {
		t.Skip("helper for the Exec tests")
	}
	comspec := filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
	err := Exec(comspec, []string{comspec, "/d", "/c", cmdline}, os.Environ())
	fmt.Fprintln(os.Stderr, "Exec returned:", err)
	os.Exit(99)
}

func runExecHelper(t *testing.T, cmdline string) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestExecHelper$", "-test.count=1")
	cmd.Env = append(os.Environ(), "AIQ_TEST_EXEC="+cmdline)
	out, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exitErr):
		if exitErr.ExitCode() == 99 {
			t.Fatalf("Exec returned instead of exiting: %s", out)
		}
		return exitErr.ExitCode()
	}
	t.Fatalf("helper: %v: %s", err, out)
	return -1
}

// aiq exits with the CLI's exit code, as one process would under exec(2).
func TestExecExitsWithTheChildsCode(t *testing.T) {
	for _, code := range []int{0, 1, 7, 255} {
		if got := runExecHelper(t, fmt.Sprintf("exit %d", code)); got != code {
			t.Errorf("child exited %d, aiq exited %d", code, got)
		}
	}
}

// A process the CLI leaves running ends when aiq exits: it is in aiq's job.
func TestExecEndsWhatTheChildLeftBehind(t *testing.T) {
	// A copy of ping under a name of its own, so the test can find exactly its process.
	name := fmt.Sprintf("aiq-test-left-%d.exe", time.Now().UnixNano())
	sleeper := filepath.Join(t.TempDir(), name)
	copyFile(t, filepath.Join(os.Getenv("SystemRoot"), "System32", "PING.EXE"), sleeper)
	t.Cleanup(func() { killByName(name) })

	if strings.ContainsAny(sleeper, " \"") {
		t.Skipf("temporary path %q needs quoting, which cmd /c reads differently from Go", sleeper)
	}
	// The CLI starts the sleeper, waits two seconds and exits 3; the test sees the
	// sleeper run before aiq exits, so its absence afterwards is the job's doing.
	cmd := exec.Command(os.Args[0], "-test.run=^TestExecHelper$", "-test.count=1")
	cmd.Env = append(os.Environ(), "AIQ_TEST_EXEC="+fmt.Sprintf(`start /b %s -n 60 127.0.0.1 >NUL & ping -n 3 127.0.0.1 >NUL & exit 3`, sleeper))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	seen := false
	for i := 0; i < 40 && !seen; i++ {
		seen = len(pidsByName(name)) > 0
		time.Sleep(50 * time.Millisecond)
	}
	err := cmd.Wait()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 3 {
		t.Fatalf("aiq ended with %v, want exit 3", err)
	}
	if !seen {
		t.Fatal("the sleeper never ran, so this test shows nothing")
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(pidsByName(name)) > 0 {
		if time.Now().After(deadline) {
			t.Fatalf("%s still runs after aiq exited", name)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// Parent names this process's parent: the go test runner when run by go test.
func TestParentNamesTheParent(t *testing.T) {
	ppid, exe, err := Parent(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if ppid != os.Getppid() {
		t.Errorf("parent %d, want %d", ppid, os.Getppid())
	}
	if _, me, err := Parent(os.Getpid()); err != nil || !strings.EqualFold(me, filepath.Base(os.Args[0])) {
		t.Errorf("own name %q (%v), want %q", me, err, filepath.Base(os.Args[0]))
	}
	_ = exe
	if _, _, err := Parent(1 << 30); err == nil {
		t.Error("a pid that does not exist has a parent")
	}
}

func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	in, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

func pidsByName(name string) []uint32 {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snap)
	var e windows.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	var pids []uint32
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		if strings.EqualFold(windows.UTF16ToString(e.ExeFile[:]), name) {
			pids = append(pids, e.ProcessID)
		}
	}
	return pids
}

func killByName(name string) {
	for _, pid := range pidsByName(name) {
		TerminateBorn(int(pid), func(time.Time) bool { return true }, time.Second)
	}
}

// TestBatchArgsHelper is the program a test batch file starts: it writes the command
// line it received to the file AIQ_TEST_BATCH_OUT names. It is a no-op otherwise.
func TestBatchArgsHelper(t *testing.T) {
	out := os.Getenv("AIQ_TEST_BATCH_OUT")
	if out == "" {
		t.Skip("helper for the batch file tests")
	}
	line := windows.UTF16PtrToString(windows.GetCommandLine())
	if err := os.WriteFile(out, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	os.Exit(7)
}

// crtArgs splits a command line as the C runtime of node, Python and Rust programs
// does: backslashes count only before a quote, and inside quotes two quotes are one.
func crtArgs(line string) []string {
	var args []string
	var cur strings.Builder
	inArg, quoted := false, false
	r := []rune(line)
	for i := 0; i < len(r); i++ {
		switch c := r[i]; {
		case c == '\\':
			n := 0
			for i < len(r) && r[i] == '\\' {
				n++
				i++
			}
			if i < len(r) && r[i] == '"' {
				cur.WriteString(strings.Repeat(`\`, n/2))
				if n%2 == 1 {
					cur.WriteByte('"')
					i++
				}
			} else {
				cur.WriteString(strings.Repeat(`\`, n))
			}
			i--
			inArg = true
		case c == '"':
			if quoted && i+1 < len(r) && r[i+1] == '"' {
				cur.WriteByte('"')
				i++
			} else {
				quoted = !quoted
			}
			inArg = true
		case (c == ' ' || c == '\t') && !quoted:
			if inArg {
				args = append(args, cur.String())
				cur.Reset()
				inArg = false
			}
		default:
			cur.WriteRune(c)
			inArg = true
		}
	}
	if inArg {
		args = append(args, cur.String())
	}
	return args
}

// batchCases are arguments Go's own quoting gets wrong for a batch file: cmd.exe would
// run part of `a&b` as a command, expand `%NAME%`, drop `^` and split JSON.
func batchCases(marker string) [][]string {
	return [][]string{
		{"--version"},
		{"plain", "two words", ""},
		{"a&echo x>" + marker, "b|more", "c<d", "(e)"},
		{"%USERNAME%", "100%", "%PATH%x%", "!USERNAME!", "caret^x"},
		{`{"hooks":{"Stop":[{"command":"C:/x/aiq.exe claude-hook stop & a | b"}]}}`},
		{`say "hi" & whoami`, `"`, `""`, `a"b`},
		{`trail\`, `dir with space\`, `back\"slash`, `C:\Users\x\y.json`, `\\`},
		{"-c", `model="o3"`, "ünïcödé ✓", "tab\there", "semi;colon,comma=eq"},
	}
}

// runBatch runs script with args through command and returns the exit code and what the
// program the script starts wrote to its output file.
func runBatch(t *testing.T, script, out, marker string, args []string) (int, []byte) {
	t.Helper()
	os.Remove(out)
	cmd, err := command(script, append([]string{script}, args...), append(os.Environ(), "AIQ_TEST_BATCH_OUT="+out))
	if err != nil {
		t.Fatalf("%q: %v", args, err)
	}
	output, err := cmd.CombinedOutput()
	code := 0
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code = exitErr.ExitCode()
	} else if err != nil {
		t.Fatalf("%q: %v: %s", args, err, output)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatalf("%q: an argument ran as a command", args)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("%q: the program did not run: %v: %s", args, err, output)
	}
	return code, b
}

// A CLI installed as a batch file gets each argument as it was given: nothing in one is
// run as a command, expanded as a variable or dropped, and the exit code comes back.
func TestBatchFileGetsItsArgumentsWhole(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "fake cli 100%.cmd")
	body := "@echo off\r\n\"" + os.Args[0] + "\" -test.run=^TestBatchArgsHelper$ -test.count=1 batch-args: %*\r\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	out, marker := filepath.Join(dir, "args.txt"), filepath.Join(dir, "injected")
	for _, args := range batchCases(marker) {
		code, line := runBatch(t, script, out, marker, args)
		if code != 7 {
			t.Errorf("%q: exit %d, want the program's 7", args, code)
		}
		_, rest, found := strings.Cut(string(line), " batch-args:")
		if got := crtArgs(rest); !found || !slices.Equal(got, args) {
			t.Errorf("arguments changed on the way through the batch file:\n gave %q\n got  %q\n line %s", args, got, line)
		}
	}
}

// The same through the batch file npm writes for a CLI, which starts node: node reads
// its command line with the real C runtime.
func TestBatchFileGetsItsArgumentsWholeInNode(t *testing.T) {
	node, err := exec.LookPath("node.exe")
	if err != nil {
		t.Skip("node is not installed")
	}
	dir := t.TempDir()
	js := filepath.Join(dir, "dump.js")
	if err := os.WriteFile(js, []byte(`require("fs").writeFileSync(process.env.AIQ_TEST_BATCH_OUT, JSON.stringify(process.argv.slice(2))); process.exit(7)`), 0o600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "fake.cmd")
	body := "@ECHO off\r\nSETLOCAL\r\nSET \"_prog=" + node + "\"\r\nendLocal & goto #_undefined_# 2>NUL || title %COMSPEC% & \"%_prog%\"  \"%~dp0\\dump.js\" %*\r\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	out, marker := filepath.Join(dir, "args.json"), filepath.Join(dir, "injected")
	for _, args := range batchCases(marker) {
		code, b := runBatch(t, script, out, marker, args)
		if code != 7 {
			t.Errorf("%q: exit %d, want node's 7", args, code)
		}
		var got []string
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatalf("%q: %v: %s", args, err, b)
		}
		if len(got) == 0 {
			got = nil
		}
		if !slices.Equal(got, args) {
			t.Errorf("arguments changed on the way to node:\n gave %q\n got  %q", args, got)
		}
	}
}

// cmd.exe cannot carry a line break in an argument; the launch says so and starts nothing.
func TestBatchFileRefusesALineBreak(t *testing.T) {
	for _, arg := range []string{"two\nlines", "two\r\nlines", "nul\x00"} {
		if _, err := command(`C:\x\codex.cmd`, []string{"codex", "exec", arg}, nil); err == nil || !strings.Contains(err.Error(), "line break") {
			t.Errorf("%q: %v", arg, err)
		}
	}
	if _, err := command(`C:\x\co"dex.cmd`, []string{"codex"}, nil); err == nil {
		t.Error("a quote in the batch file's path was accepted")
	}
	// A program that is not a batch file takes any argument.
	cmd, err := command(`C:\x\claude.exe`, []string{"claude", "-p", "two\nlines"}, nil)
	if err != nil || cmd.SysProcAttr != nil || cmd.Path != `C:\x\claude.exe` {
		t.Errorf("an .exe was not started directly: %+v, %v", cmd, err)
	}
}

// TerminateBorn ends a process only when its creation time is the one meant: a pid that
// has passed to another process is left alone.
func TestTerminateBornChecksTheCreationTime(t *testing.T) {
	comspec := filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
	cmd := exec.Command(comspec, "/d", "/c", "pause")
	stdin, err := cmd.StdinPipe() // pause waits on it
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	pid := cmd.Process.Pid
	at, err := Born(pid)
	if err != nil || at.IsZero() || time.Since(at) > time.Minute || time.Since(at) < 0 {
		t.Fatalf("Born = %v, %v", at, err)
	}
	other := func(born time.Time) bool { return born.Equal(at.Add(time.Second)) }
	if ended, err := TerminateBorn(pid, other, time.Second); ended || err != nil {
		t.Fatalf("another creation time: ended=%v err=%v", ended, err)
	}
	if !Alive(pid) {
		t.Fatal("a process with another creation time was ended")
	}
	if ended, err := TerminateBorn(pid, func(born time.Time) bool { return born.Equal(at) }, 5*time.Second); !ended || err != nil {
		t.Fatalf("the process meant: ended=%v err=%v", ended, err)
	}
	if Alive(pid) {
		t.Fatal("the process is still running")
	}
	// Gone, though this test still holds its handle: nothing to end.
	if ended, err := TerminateBorn(pid, func(time.Time) bool { return true }, time.Second); ended || err != nil {
		t.Errorf("an exited process: ended=%v err=%v", ended, err)
	}
}
