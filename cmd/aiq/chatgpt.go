package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/orlenko/aiq/internal/paths"
	"github.com/orlenko/aiq/internal/pool"
	"github.com/orlenko/aiq/internal/proc"
	"github.com/orlenko/aiq/internal/state"
)

const chatgptUsage = `usage: aiq chatgpt [--account <name>] [--next]

Opens the ChatGPT desktop app on a routed Codex account (macOS). Each account
has its own window and app profile, so several can be open at once. Running it
again for an account that is already open goes to that window.`

// chatgptBundle is the desktop app that reads CODEX_HOME. An older ChatGPT.app
// has another identifier, and would open on its own login whatever aiq chose.
const chatgptBundle = "com.openai.codex"

// chatgptWorkspace keys the app's account affinity, and names its lease where
// other leases show a directory. The app belongs to no project, so the
// directory aiq chatgpt was typed in must not decide its account.
const chatgptWorkspace = "ChatGPT app"

// chatgptProfileDir holds the app's own profile inside the account home, so it
// moves with a rename and goes with remove --purge. Overlay sync skips the
// .aiq- prefix.
const chatgptProfileDir = ".aiq-chatgpt"

const chatgptUserData = " --user-data-dir="

// chatgptDesktop is what aiq chatgpt asks of macOS. Tests replace it.
type chatgptDesktop struct {
	find func() (string, error)
	open func(app, home, profile string) error
	ps   func() (string, error)
	wait time.Duration // how long the app may take to appear in ps
}

var macChatGPT = chatgptDesktop{find: findChatGPT, open: openChatGPT, ps: listProcesses, wait: 10 * time.Second}

func cmdChatGPT(args []string) error {
	f, help, err := parseChatGPTArgs(args)
	if err != nil {
		return configErr("bad-flags", "%v\n\n%s", err, chatgptUsage)
	}
	if help {
		fmt.Println(chatgptUsage)
		return nil
	}
	if goos != "darwin" {
		return errors.New("aiq chatgpt needs the macOS ChatGPT app")
	}
	a, err := openApp()
	if err != nil {
		return err
	}
	defer a.close()
	return a.runChatGPT(f, macChatGPT)
}

func parseChatGPTArgs(args []string) (f runFlags, help bool, err error) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		value, equals := strings.CutPrefix(arg, "--account=")
		switch {
		case arg == "-h" || arg == "--help":
			return f, true, nil
		case arg == "--next":
			f.next = true
		case arg == "--account" || equals:
			if !equals && i+1 < len(args) {
				i++
				value = args[i]
			}
			if value == "" || strings.HasPrefix(value, "-") {
				return f, false, errors.New("--account needs an account name")
			}
			f.account = value
		default:
			return f, false, fmt.Errorf("unknown argument %q", arg)
		}
	}
	if f.next && f.account != "" {
		return f, false, errors.New("--next and --account cannot be combined")
	}
	return f, false, nil
}

func (a *app) runChatGPT(f runFlags, d chatgptDesktop) error {
	app, err := d.find()
	if err != nil {
		return configErr("no-binary", "%v", err)
	}
	acc, notes, reason, err := a.selectAccount("codex", state.ModeInteractive, f, chatgptWorkspace, nil)
	for _, n := range notes {
		fmt.Fprintln(os.Stderr, "aiq:", n)
	}
	if err != nil {
		return err
	}
	home := acc.Home
	if acc.Native {
		home = paths.RealCodexHome()
	}
	profile := filepath.Join(home, chatgptProfileDir)
	procs, err := d.ps()
	if err != nil {
		return fmt.Errorf("list processes: %w", err)
	}
	pid, plain := chatgptPIDs(procs, app, profile)
	if acc.Native && pid == 0 && plain != 0 {
		// Two copies on one home would overwrite each other's state files.
		return fmt.Errorf("ChatGPT is already open on %s, your own ~/.codex login (pid %d); use that window, or choose another account with --account", acc.ID, plain)
	}
	if err := a.prepareHome(acc); err != nil {
		return err
	}
	if err := os.MkdirAll(profile, 0o700); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, a.launchBanner(acc, reason, f.launchScope(a.pool.ModelScope("codex")), time.Now(), term.IsTerminal(int(os.Stderr.Fd())), stderrStyled()))
	if pid == 0 && skydiveRunning(procs) {
		fmt.Fprintln(os.Stderr, "aiq: Skydive is already running, and may not open from this window. If it does not, quit Skydive and open it again there.")
	}
	// With the profile already open, the app passes this start on to that
	// window and quits.
	if err := d.open(app, home, profile); err != nil {
		return fmt.Errorf("open %s: %w", app, err)
	}
	for deadline := time.Now().Add(d.wait); pid == 0 && time.Now().Before(deadline); {
		if procs, err := d.ps(); err == nil {
			pid, _ = chatgptPIDs(procs, app, profile)
		}
		if pid == 0 {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if pid == 0 {
		return fmt.Errorf("ChatGPT did not start on %s within %s", acc.ID, d.wait)
	}
	return a.leaseChatGPT(acc, pid)
}

// leaseChatGPT records the app as an interactive session of the account, once
// for each process. It has no directory, so nothing that looks sessions up by
// directory takes it for an agent working there.
func (a *app) leaseChatGPT(acc state.Account, pid int) error {
	live, err := a.st.PruneLeases(pool.Hostname(), proc.Alive)
	if err != nil {
		return fmt.Errorf("ChatGPT is open, but aiq could not record it: %w", err)
	}
	for _, l := range live {
		if l.PID == pid && l.Hostname == hostname() && l.AccountID == acc.ID && l.Workspace == chatgptWorkspace {
			return nil
		}
	}
	now := time.Now()
	if _, err := a.st.AddLease(state.Lease{
		AccountID: acc.ID, PID: pid, Hostname: hostname(), Mode: state.ModeInteractive,
		Provider: "codex", Workspace: chatgptWorkspace, StartedAt: now.Unix(),
	}); err != nil {
		return fmt.Errorf("ChatGPT is open, but aiq could not record it: %w", err)
	}
	a.st.LogEvent("codex", acc.ID, "launch", "interactive "+chatgptWorkspace, now)
	return nil
}

// chatgptPIDs reads `ps -o pid=,args=` for the app's main processes: the one
// on this profile, and one started without a profile, as the Dock does. The
// app's helpers carry the same flag but run from Contents/Frameworks.
func chatgptPIDs(ps, app, profile string) (onProfile, plain int) {
	for _, line := range strings.Split(ps, "\n") {
		id, args, _ := strings.Cut(strings.TrimSpace(line), " ")
		args = strings.TrimSpace(args)
		pid, err := strconv.Atoi(id)
		if err != nil || !strings.HasPrefix(args, app+"/Contents/MacOS/") {
			continue
		}
		_, dir, ok := strings.Cut(args, chatgptUserData)
		switch {
		case !ok:
			plain = pid
		case onProfile == 0 && (dir == profile || strings.HasPrefix(dir, profile+" ")):
			// A second start is listed too until it hands over and quits. ps
			// sorts by pid, so the first is normally the one that stays.
			onProfile = pid
		}
	}
	return onProfile, plain
}

// skydiveRunning looks for the app's Skydive companion in the same listing.
// One copy serves the whole Mac and outlives the ChatGPT that opened it; a
// ChatGPT on another account asks that copy to connect, and can time out. Its
// background helper is another program and does not get in the way.
func skydiveRunning(ps string) bool {
	for _, line := range strings.Split(ps, "\n") {
		_, args, _ := strings.Cut(strings.TrimSpace(line), " ")
		dir, rest, ok := strings.Cut(strings.TrimSpace(args), "/Skydive.app/Contents/MacOS/Skydive")
		if ok && strings.HasPrefix(dir, "/") && !strings.Contains(dir, " /") && (rest == "" || rest[0] == ' ') {
			return true
		}
	}
	return false
}

func findChatGPT() (string, error) {
	dirs := []string{"/Applications"}
	if h, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(h, "Applications"))
	}
	other := ""
	for _, dir := range dirs {
		app := filepath.Join(dir, "ChatGPT.app")
		info := filepath.Join(app, "Contents", "Info.plist")
		if _, err := os.Stat(info); err != nil {
			continue
		}
		out, err := exec.Command("/usr/bin/plutil", "-extract", "CFBundleIdentifier", "raw", "-o", "-", info).Output()
		if err != nil || strings.TrimSpace(string(out)) != chatgptBundle {
			other = app
			continue
		}
		// ps shows the resolved path.
		return filepath.EvalSymlinks(app)
	}
	if other != "" {
		return "", fmt.Errorf("%s is not the ChatGPT app that includes Codex (%s), so it cannot run on a pool account; update it", other, chatgptBundle)
	}
	return "", fmt.Errorf("no ChatGPT.app in %s", strings.Join(dirs, " or "))
}

func openChatGPT(app, home, profile string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/open", chatgptOpenArgs(app, home, profile)...)
	cmd.Env = chatgptOpenEnv()
	if out, err := cmd.CombinedOutput(); err != nil {
		if msg := strings.TrimSpace(string(out)); msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
		return err
	}
	return nil
}

// chatgptOpenArgs starts a separate copy of the app. With its profile variable
// set, the app keeps this CODEX_HOME when it loads the login shell's
// environment, and allows one copy for each profile.
func chatgptOpenArgs(app, home, profile string) []string {
	return []string{"-n",
		"--env", "CODEX_HOME=" + home,
		"--env", "CODEX_ELECTRON_USER_DATA_PATH=" + profile,
		app, "--args", strings.TrimSpace(chatgptUserData) + profile}
}

// chatgptOpenEnv is all the app gets from this terminal. open hands its whole
// environment to the app, which would carry over API keys and the lease and
// pane of the session aiq chatgpt was typed in. launchd supplies the rest, as
// for a start from the Dock.
func chatgptOpenEnv() []string {
	return []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
}

func listProcesses() (string, error) {
	out, err := exec.Command("/bin/ps", "-axww", "-o", "pid=,args=").Output()
	return string(out), err
}
