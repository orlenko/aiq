//go:build darwin || linux

package cliupdate

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeNPMScript is an npm that takes the package away, as the real one does,
// and puts the asked version in place once the hold file is gone. Like npm
// 10.9 and 11.4, it fails when a killed install left its copy there.
const fakeNPMScript = `#!/bin/sh
[ "$1" = view ] && { echo 1.1.0; exit 0; }
for spec; do :; done
version=${spec##*@}
[ -e "$NPM_STATE/offline" ] && { echo "npm error ENOTFOUND"; exit 1; }
echo "$version" >> "$NPM_STATE/installs"
scope="$4/lib/node_modules/@openai"
if [ -d "$scope/codex" ]; then
  [ -e "$scope/.codex-AbCd1234" ] && { echo "npm error ENOTEMPTY"; exit 190; }
  mv "$scope/codex" "$scope/.codex-AbCd1234" || exit 1
fi
echo $$ > "$NPM_STATE/pid.tmp"; mv "$NPM_STATE/pid.tmp" "$NPM_STATE/pid"
while [ -e "$NPM_STATE/hold" ]; do sleep 0.05; done
mkdir -p "$scope/codex/bin"
code=0; [ -e "$NPM_STATE/broken-$version" ] && code=1
printf '#!/bin/sh\nexit %s\n' "$code" > "$scope/codex/bin/codex.js"
chmod +x "$scope/codex/bin/codex.js"
printf '{"version":"%s"}' "$version" > "$scope/codex/package.json"
rm -rf "$scope/.codex-AbCd1234"
echo "added 1 package"
`

type interrupted struct {
	bin, state string
	events     []string
}

func (i *interrupted) updater() *Updater {
	return newUpdater(i.bin, nil, &i.events)
}

func (i *interrupted) version() string {
	in, _ := Detect("codex", i.bin)
	return in.Version
}

func (i *interrupted) installs(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(i.state, "installs"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(strings.Fields(string(b)), " ")
}

// interrupt starts an update in another process, as the daemon runs one, and
// ends that process and its group while npm has the package set aside, as
// launchd does when the daemon restarts. It returns npm's pid.
func interrupt(t *testing.T) (*interrupted, int) {
	t.Helper()
	t.Setenv("AIQ_DATA_DIR", t.TempDir())
	t.Setenv("TMPDIR", t.TempDir()) // the killed updater leaves its output file
	prefix, bin := npmTree(t, "codex", "1.0.0")
	i := &interrupted{bin: bin, state: t.TempDir()}
	t.Setenv("NPM_STATE", i.state)
	for path, text := range map[string]string{
		filepath.Join(prefix, "bin", "npm"): fakeNPMScript,
		bin:                                 "#!/bin/sh\nexit 0\n",
		filepath.Join(i.state, "hold"):      "",
	} {
		if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	os.Chmod(filepath.Join(prefix, "bin", "npm"), 0o755)
	cmd := exec.Command(os.Args[0], "-test.run=^TestInterruptedUpdateHelper$")
	cmd.Env = append(os.Environ(), "AIQ_TEST_UPDATE_BIN="+bin)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := 0
	for until := time.Now().Add(10 * time.Second); pid == 0; time.Sleep(10 * time.Millisecond) {
		if b, err := os.ReadFile(filepath.Join(i.state, "pid")); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
		if time.Now().After(until) {
			t.Fatal("the update did not start")
		}
	}
	t.Cleanup(func() { syscall.Kill(pid, syscall.SIGKILL) })
	syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	cmd.Wait()
	if i.version() != "" {
		t.Fatal("the package was not away when the update was interrupted")
	}
	return i, pid
}

func TestInterruptedUpdateHelper(t *testing.T) {
	bin := os.Getenv("AIQ_TEST_UPDATE_BIN")
	if bin == "" {
		return
	}
	var events []string
	newUpdater(bin, nil, &events).Check("codex")
}

// A daemon restarted during an update leaves npm to finish it. The next
// daemon waits for that npm, starts no second one, and records the outcome.
func TestRestartLetsTheUpdateFinish(t *testing.T) {
	i, _ := interrupt(t)
	go func() {
		time.Sleep(300 * time.Millisecond)
		os.Remove(filepath.Join(i.state, "hold"))
	}()
	i.updater().Tick(time.Now())
	if i.version() != "1.1.0" {
		t.Fatalf("codex is at %q after the restart", i.version())
	}
	if got := i.installs(t); got != "1.1.0" {
		t.Fatalf("installs: %s", got)
	}
	if len(i.events) != 1 || !strings.Contains(i.events[0], "codex 1.0.0 -> 1.1.0") {
		t.Fatalf("events: %q", i.events)
	}
	if Updating("codex", time.Now()) {
		t.Fatal("launches still wait for the update")
	}
}

// When npm was ended too, as systemd or a power cut does, the next daemon
// installs the version again; the CLI is not left missing.
func TestInterruptedUpdateIsRepaired(t *testing.T) {
	i, pid := interrupt(t)
	syscall.Kill(pid, syscall.SIGKILL)
	os.Remove(filepath.Join(i.state, "hold"))
	i.updater().Tick(time.Now())
	if i.version() != "1.1.0" {
		t.Fatalf("codex is at %q after the repair", i.version())
	}
	if len(i.events) != 1 || !strings.Contains(i.events[0], "interrupted") {
		t.Fatalf("events: %q", i.events)
	}
	if Updating("codex", time.Now()) {
		t.Fatal("launches still wait for the update")
	}
	i.updater().Tick(time.Now())
	if len(i.events) != 1 {
		t.Fatalf("repaired twice: %q", i.events)
	}
}

// npm can be ended after it has put part of the new package in place. The old
// one is then still set aside, which makes npm's next install fail.
func TestHalfInstalledPackageIsRepaired(t *testing.T) {
	i, pid := interrupt(t)
	syscall.Kill(pid, syscall.SIGKILL)
	os.Remove(filepath.Join(i.state, "hold"))
	scope := filepath.Join(filepath.Dir(filepath.Dir(i.bin)), "lib", "node_modules", "@openai")
	other := filepath.Join(scope, ".codex-sdk-AbCd1234")
	for _, dir := range []string{filepath.Join(scope, "codex"), other} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(scope, "codex", "package.json"), []byte(`{"version":"1.1.0"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	i.updater().Tick(time.Now())
	if got := i.installs(t); i.version() != "1.1.0" || got != "1.1.0 1.1.0" {
		t.Fatalf("codex is at %q; installs %s; events %q", i.version(), got, i.events)
	}
	if out, err := exec.Command(i.bin, "--version").CombinedOutput(); err != nil {
		t.Fatalf("codex does not start: %v: %s", err, out)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("another package's directory went too: %v", err)
	}
}

// After a power cut the daemon can be up before the network is. The repair
// fails then, is reported once, and is made when npm can be reached.
func TestRepairWaitsForTheNetwork(t *testing.T) {
	i, pid := interrupt(t)
	syscall.Kill(pid, syscall.SIGKILL)
	os.Remove(filepath.Join(i.state, "hold"))
	offline := filepath.Join(i.state, "offline")
	if err := os.WriteFile(offline, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	u := i.updater()
	for range 2 {
		u.Tick(time.Now())
		if len(i.events) != 1 || !strings.Contains(i.events[0], "ENOTFOUND") {
			t.Fatalf("events: %q", i.events)
		}
		if Updating("codex", time.Now()) {
			t.Fatal("launches wait although nothing is being installed")
		}
	}
	os.Remove(offline)
	u.Tick(time.Now())
	if i.version() != "1.1.0" || len(i.events) != 2 {
		t.Fatalf("codex is at %q once npm can be reached; events %q", i.version(), i.events)
	}
	if _, err := os.Stat(MarkerPath("codex")); !os.IsNotExist(err) {
		t.Fatalf("the marker stays: %v", err)
	}
}

// A version that installs and does not start is not fetched again and again.
func TestRepairStopsWhenNothingStarts(t *testing.T) {
	i, pid := interrupt(t)
	syscall.Kill(pid, syscall.SIGKILL)
	os.Remove(filepath.Join(i.state, "hold"))
	for _, v := range []string{"1.0.0", "1.1.0"} {
		if err := os.WriteFile(filepath.Join(i.state, "broken-"+v), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	u := i.updater()
	u.Interval = time.Hour
	for range 3 {
		u.Tick(time.Now())
	}
	if got := i.installs(t); got != "1.1.0 1.1.0 1.0.0" {
		t.Fatalf("installs: %s", got)
	}
}

// failOffline makes the first repair fail for want of a network.
func failOffline(t *testing.T) (*interrupted, *Updater) {
	t.Helper()
	i, pid := interrupt(t)
	syscall.Kill(pid, syscall.SIGKILL)
	os.Remove(filepath.Join(i.state, "hold"))
	offline := filepath.Join(i.state, "offline")
	if err := os.WriteFile(offline, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	u := i.updater()
	u.Interval = time.Hour
	u.Tick(time.Now())
	os.Remove(offline)
	return i, u
}

// The version put back by a retry is recorded, after the failure was.
func TestRetryRecordsTheVersionPutBack(t *testing.T) {
	i, u := failOffline(t)
	if err := os.WriteFile(filepath.Join(i.state, "broken-1.1.0"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	u.Tick(time.Now())
	if i.version() != "1.0.0" || len(i.events) != 2 || strings.Contains(i.events[1], "tries again") {
		t.Fatalf("codex is at %q; events %q", i.version(), i.events)
	}
}

// A node that was removed with its CLI leaves nothing to repair.
func TestRepairForgetsARemovedPrefix(t *testing.T) {
	i, u := failOffline(t)
	os.RemoveAll(filepath.Dir(filepath.Dir(i.bin)))
	u.Tick(time.Now())
	if _, err := os.Stat(MarkerPath("codex")); !os.IsNotExist(err) {
		t.Fatalf("the marker stays: %v", err)
	}
}

// A CLI the user installed again by hand is left as it is.
func TestInterruptedUpdateKeepsAManualInstall(t *testing.T) {
	i, pid := interrupt(t)
	syscall.Kill(pid, syscall.SIGKILL)
	prefix := filepath.Dir(filepath.Dir(i.bin))
	os.Remove(filepath.Join(i.state, "hold"))
	if out, err := exec.Command(filepath.Join(prefix, "bin", "npm"), "install", "-g", "--prefix", prefix, "@openai/codex@1.2.0").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	i.updater().Tick(time.Now())
	if got := i.installs(t); i.version() != "1.2.0" || got != "1.1.0 1.2.0" {
		t.Fatalf("codex is at %q; installs %s", i.version(), got)
	}
	if Updating("codex", time.Now()) {
		t.Fatal("launches still wait for the update")
	}
}
