package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/orlenko/aiq/internal/config"
	"github.com/orlenko/aiq/internal/paths"
	"github.com/orlenko/aiq/internal/pool"
	"github.com/orlenko/aiq/internal/state"
)

const testChatGPT = "/Applications/ChatGPT.app"

func chatgptLine(pid int, profile string) string {
	line := fmt.Sprintf("%5d %s/Contents/MacOS/ChatGPT", pid, testChatGPT)
	if profile != "" {
		line += " --user-data-dir=" + profile
	}
	return line + "\n"
}

// fakeChatGPT starts nothing: an opened profile shows up in ps as this test's
// own process, which is alive.
type fakeChatGPT struct {
	ps     string
	opened []string // homes
	dead   bool     // open works, but the app never appears
}

func (f *fakeChatGPT) desktop() chatgptDesktop {
	return chatgptDesktop{
		find: func() (string, error) { return testChatGPT, nil },
		open: func(app, home, profile string) error {
			f.opened = append(f.opened, home)
			if !f.dead && !strings.Contains(f.ps, profile+"\n") {
				f.ps += chatgptLine(os.Getpid(), profile)
			}
			return nil
		},
		ps:   func() (string, error) { return f.ps, nil },
		wait: 50 * time.Millisecond,
	}
}

func chatgptApp(t *testing.T, names ...string) (*app, []state.Account) {
	t.Helper()
	a := renameApp(t)
	a.pool = &pool.Pool{Cfg: a.cfg, St: a.st}
	t.Setenv("CODEX_HOME", t.TempDir())
	var accs []state.Account
	for _, name := range names {
		acc := addTestAccount(t, a, "codex", name)
		if err := os.WriteFile(filepath.Join(acc.Home, "auth.json"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		accs = append(accs, acc)
	}
	return a, accs
}

func TestParseChatGPTArgs(t *testing.T) {
	for _, args := range [][]string{{"--account", "codex2"}, {"--account=codex2"}} {
		if f, help, err := parseChatGPTArgs(args); err != nil || help || f.account != "codex2" {
			t.Errorf("%v: %+v %v %v", args, f, help, err)
		}
	}
	if f, _, err := parseChatGPTArgs([]string{"--next"}); err != nil || !f.next {
		t.Errorf("--next: %+v %v", f, err)
	}
	for _, args := range [][]string{{"--account"}, {"--account="}, {"--account", "--next"}, {"codex2"}, {"--next", "--account", "codex2"}} {
		if _, _, err := parseChatGPTArgs(args); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
}

func TestChatGPTPIDs(t *testing.T) {
	ps := chatgptLine(10, "/homes/codex1/.aiq-chatgpt") +
		"   11 " + testChatGPT + "/Contents/Frameworks/Helper.app/Contents/MacOS/Helper --type=gpu --user-data-dir=/homes/codex1/.aiq-chatgpt\n" +
		chatgptLine(12, "/homes/codex1/.aiq-chatgpt2") +
		chatgptLine(13, "") +
		chatgptLine(15, "/homes/codex1/.aiq-chatgpt") + // a second start, handing over
		"   14 vim " + testChatGPT + "/Contents/MacOS/ChatGPT\n"
	if on, plain := chatgptPIDs(ps, testChatGPT, "/homes/codex1/.aiq-chatgpt"); on != 10 || plain != 13 {
		t.Errorf("got %d, %d", on, plain)
	}
	if on, _ := chatgptPIDs(ps, testChatGPT, "/homes/codex3/.aiq-chatgpt"); on != 0 {
		t.Errorf("found %d for a profile that is not open", on)
	}
}

func TestSkydiveRunning(t *testing.T) {
	const skydive = "/Users/x/.codex/skydive/Skydive.app/Contents/MacOS/Skydive"
	for line, want := range map[string]bool{
		"   20 " + skydive + "\n":              true,
		"   20 " + skydive + " --flag\n":       true,
		"   21 vim " + skydive + "\n":          false,
		"   21 /usr/bin/vim " + skydive + "\n": false,
		"   22 Contents/SharedSupport/SkydiveHelper.app/Contents/MacOS/SkydiveHelper\n": false,
		chatgptLine(23, ""): false,
	} {
		if got := skydiveRunning(chatgptLine(10, "/homes/codex1/.aiq-chatgpt") + line); got != want {
			t.Errorf("%q: got %v", line, got)
		}
	}
}

// open passes its environment on to the app, so a secret or a session marker
// of the terminal must not be in it.
func TestChatGPTGetsACleanEnvironment(t *testing.T) {
	for _, k := range []string{"OPENAI_API_KEY", "AIQ_LEASE", "AIQ_ACCOUNT", "TMUX_PANE", "SOME_TOKEN"} {
		t.Setenv(k, "planted")
	}
	for _, kv := range chatgptOpenEnv() {
		if k, _, _ := strings.Cut(kv, "="); k != "HOME" && k != "PATH" {
			t.Errorf("the app gets %s", k)
		}
	}
	want := []string{"-n", "--env", "CODEX_HOME=/h", "--env", "CODEX_ELECTRON_USER_DATA_PATH=/h/p", testChatGPT, "--args", "--user-data-dir=/h/p"}
	if got := chatgptOpenArgs(testChatGPT, "/h", "/h/p"); !slices.Equal(got, want) {
		t.Errorf("open %v", got)
	}
}

func TestChatGPTLeasesTheAppOnce(t *testing.T) {
	a, accs := chatgptApp(t, "codex1")
	fake := &fakeChatGPT{}
	for range 2 {
		if err := a.runChatGPT(runFlags{}, fake.desktop()); err != nil {
			t.Fatal(err)
		}
	}
	if len(fake.opened) != 2 || fake.opened[0] != accs[0].Home {
		t.Errorf("opened %v", fake.opened)
	}
	leases, err := a.st.ListLeases()
	if err != nil || len(leases) != 1 {
		t.Fatalf("leases %+v, %v", leases, err)
	}
	if l := leases[0]; l.PID != os.Getpid() || l.AccountID != accs[0].ID || l.Mode != state.ModeInteractive || l.Cwd != "" {
		t.Errorf("lease %+v", l)
	}
	if fi, err := os.Stat(filepath.Join(accs[0].Home, chatgptProfileDir)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("profile: %v, %v", fi, err)
	}
	// The app holds the home open, so a rename has to wait for it.
	if err := a.accountRename(accs[0].ID, "other", false); err == nil || !strings.Contains(err.Error(), chatgptWorkspace) {
		t.Errorf("rename while the app runs on the account: %v", err)
	}
}

func TestChatGPTKeepsItsOwnAccountAndRotates(t *testing.T) {
	a, accs := chatgptApp(t, "codex1", "codex2")
	here := workspaceID()
	a.st.SetAffinity("codex", here, accs[0].ID, time.Now())
	fake := &fakeChatGPT{}
	for _, f := range []runFlags{{account: "codex2"}, {}, {next: true}, {}} {
		if err := a.runChatGPT(f, fake.desktop()); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{accs[1].Home, accs[1].Home, accs[0].Home, accs[0].Home}
	if !slices.Equal(fake.opened, want) {
		t.Errorf("opened %v, want %v", fake.opened, want)
	}
	if id, _ := a.st.GetAffinity("codex", here); id != accs[0].ID {
		t.Errorf("this directory's account became %s", id)
	}
}

func TestChatGPTThatNeverStartsIsNotLeased(t *testing.T) {
	a, _ := chatgptApp(t, "codex1")
	fake := &fakeChatGPT{dead: true}
	if err := a.runChatGPT(runFlags{}, fake.desktop()); err == nil {
		t.Error("no error")
	}
	if leases, _ := a.st.ListLeases(); len(leases) != 0 {
		t.Errorf("leases %+v", leases)
	}
}

func TestChatGPTOnTheRealHomeIsOpenedOnce(t *testing.T) {
	a, _ := chatgptApp(t)
	native := state.Account{ID: "codex/own", Provider: "codex", Name: "own", Enabled: true, Native: true, Home: paths.RealCodexHome(), CreatedAt: 1}
	if err := a.st.AddAccount(native); err != nil {
		t.Fatal(err)
	}
	fake := &fakeChatGPT{ps: chatgptLine(77, "")}
	if err := a.runChatGPT(runFlags{}, fake.desktop()); err == nil || len(fake.opened) != 0 {
		t.Errorf("opened %v beside the Dock's copy, %v", fake.opened, err)
	}
	fake = &fakeChatGPT{}
	if err := a.runChatGPT(runFlags{}, fake.desktop()); err != nil || !slices.Equal(fake.opened, []string{paths.RealCodexHome()}) {
		t.Errorf("opened %v, %v", fake.opened, err)
	}
}

func TestChatGPTIsNotALauncherName(t *testing.T) {
	if config.ValidLauncherName("chatgpt") == nil {
		t.Error("a launcher may be called chatgpt")
	}
}
