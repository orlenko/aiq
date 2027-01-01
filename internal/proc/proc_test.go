package proc

import (
	"os"
	"os/exec"
	"runtime"
	"slices"
	"testing"
	"time"
)

func TestClaudeAccountSwitchEnvironment(t *testing.T) {
	for _, value := range []string{"", "0", "1"} {
		explicit := []string{claudeDialog + "=" + value}
		if got := WithClaudeAccountSwitch(explicit); !slices.Equal(got, explicit) {
			t.Fatalf("overrode caller's %q", value)
		}
		t.Setenv(claudeDialog, value)
		t.Setenv(claudeDialogMarker, "")
		if !slices.Contains(ProviderEnv(false), explicit[0]) {
			t.Fatalf("dropped caller's %q", value)
		}
	}
	t.Setenv(claudeDialog, "1")
	t.Setenv(claudeDialogMarker, "1")
	for _, inherit := range []bool{false, true} {
		env := ProviderEnv(inherit)
		if slices.Contains(env, claudeDialog+"=1") || slices.Contains(env, claudeDialogMarker+"=1") {
			t.Fatal("nested provider inherited takeover consent")
		}
	}
	t.Setenv(claudeDialog, "0")
	if !slices.Contains(ProviderEnv(false), claudeDialog+"=0") {
		t.Fatal("dropped the caller's override inside a takeover")
	}
}

// TestHelperSleep is the process TestEnvironReadsAnotherProcess inspects:
// the test binary itself, since macOS hides the environment of system
// binaries such as /bin/sleep.
func TestHelperSleep(t *testing.T) {
	if os.Getenv("AIQ_PROC_HELPER") != "1" {
		t.Skip("helper process")
	}
	time.Sleep(5 * time.Second)
}

func TestEnvironReadsAnotherProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Environ refuses on Windows; only long sessions, which Windows does not run yet, use it")
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperSleep$")
	cmd.Env = append(os.Environ(), "AIQ_PROC_HELPER=1", "AIQ_LONG=1", "AIQ_LEASE=42")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	time.Sleep(200 * time.Millisecond)
	env, err := Environ(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if env["AIQ_LONG"] != "1" || env["AIQ_LEASE"] != "42" {
		t.Fatalf("AIQ_LONG=%q AIQ_LEASE=%q", env["AIQ_LONG"], env["AIQ_LEASE"])
	}
}

// On Windows a variable's name ignores case, so a credential under another spelling is
// the same credential to the CLI that reads it: dropping one drops every spelling.
func TestSanitizeEnvFoldsNamesOnWindows(t *testing.T) {
	env := []string{"Anthropic_Api_Key=k", "claude_code_oauth_token=t", "Path=C:\\bin", "KEEP=1", "=C:=C:\\x"}
	defer func(old bool) { envFold = old }(envFold)

	envFold = true
	got := SanitizeEnv(env, "ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN")
	if want := []string{"Path=C:\\bin", "KEEP=1", "=C:=C:\\x"}; !slices.Equal(got, want) {
		t.Errorf("Windows: got %q, want %q", got, want)
	}
	if !EnvNamed("Path=C:\\bin", "PATH") || EnvNamed("PathExt=.EXE", "PATH") || EnvNamed("PATH", "PATH") {
		t.Error("Windows: EnvNamed does not match a name in any case, and only the whole name")
	}
	if got := WithClaudeAccountSwitch([]string{"Claude_Code_Disable_Account_Dialog=0"}); len(got) != 1 {
		t.Errorf("Windows: an explicit setting in another case was overridden: %q", got)
	}

	// Elsewhere they are different variables, and the caller's stays.
	envFold = false
	if got := SanitizeEnv(env, "ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN"); !slices.Equal(got, env) {
		t.Errorf("Unix: got %q, want everything kept", got)
	}
	if EnvNamed("Path=C:\\bin", "PATH") || !EnvNamed("PATH=/bin", "PATH") {
		t.Error("Unix: EnvNamed ignored case")
	}
}
