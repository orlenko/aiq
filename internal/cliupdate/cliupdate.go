// Package cliupdate keeps npm-installed provider CLIs current in the
// background, so a session gets the new version the next time it starts
// (by hand, or when the daemon moves it to another account) without anyone
// stopping work to upgrade.
//
// Only npm installs are touched. Claude Code's native installer updates
// itself, and anything else (a Homebrew cask, a hand-built binary) is left to
// whoever installed it. The update pins the version it found, through the
// npm of the installation the launches use, so a release that will not
// start can be put back exactly.
//
// An npm reinstall removes the package for a while. A marker file stands
// while one runs, and every launch waits for it (see Wait), so neither a
// takeover nor a worker starts a half-installed CLI. The marker also says
// what is being installed where: one that outlives its updater (a daemon
// restart, a power cut) is how the next daemon knows to finish the job.
package cliupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/orlenko/aiq/internal/filelock"
	"github.com/orlenko/aiq/internal/paths"
	"github.com/orlenko/aiq/internal/proc"
)

// Packages maps a provider to the npm package its CLI ships in.
var Packages = map[string]string{
	"claude": "@anthropic-ai/claude-code",
	"codex":  "@openai/codex",
}

// Install is a CLI that runs out of an npm global package.
type Install struct {
	Provider string
	Package  string
	Bin      string // the executable launches resolve
	Prefix   string // npm's global prefix: Prefix/lib/node_modules/Package
	Version  string
}

func (in Install) pkgDir() string {
	return filepath.Join(in.Prefix, "lib", "node_modules", filepath.FromSlash(in.Package))
}

// Detect reports whether bin runs out of provider's npm package, and where.
func Detect(provider, bin string) (Install, bool) {
	pkg, ok := Packages[provider]
	if !ok || bin == "" {
		return Install{}, false
	}
	real, err := filepath.EvalSymlinks(bin)
	if err != nil {
		return Install{}, false
	}
	marker := string(filepath.Separator) + filepath.Join("lib", "node_modules", filepath.FromSlash(pkg)) + string(filepath.Separator)
	i := strings.Index(real, marker)
	if i < 0 {
		return Install{}, false
	}
	in := Install{Provider: provider, Package: pkg, Bin: bin, Prefix: real[:i]}
	in.Version = installedVersion(in.pkgDir())
	return in, in.Version != ""
}

func installedVersion(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return ""
	}
	var doc struct {
		Version string `json:"version"`
	}
	json.Unmarshal(b, &doc)
	return doc.Version
}

// Newer reports whether version a is newer than b, comparing the numeric
// parts of major.minor.patch. A prerelease suffix is ignored.
func Newer(a, b string) bool {
	pa, pb := parts(a), parts(b)
	for i := 0; i < 3; i++ {
		if pa[i] != pb[i] {
			return pa[i] > pb[i]
		}
	}
	return false
}

func parts(v string) [3]int {
	var out [3]int
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	for i, p := range strings.SplitN(v, ".", 3) {
		out[i], _ = strconv.Atoi(p)
	}
	return out
}

// --- the marker launches wait on ---

// markerStale bounds how long a marker is believed: an updater that died
// mid-install must not hold every launch forever.
const markerStale = 15 * time.Minute

// MarkerPath is the file that stands while provider's CLI is reinstalled.
func MarkerPath(provider string) string {
	return filepath.Join(paths.DataDir(), "updating", provider)
}

// Updating reports whether provider's CLI is being reinstalled right now.
func Updating(provider string, now time.Time) bool {
	fi, err := os.Stat(MarkerPath(provider))
	return err == nil && now.Sub(fi.ModTime()) < markerStale
}

// Wait blocks while provider's CLI is being reinstalled, for at most max.
// notify runs once if it has to wait at all.
func Wait(provider string, max time.Duration, notify func()) {
	deadline := time.Now().Add(max)
	for told := false; Updating(provider, time.Now()) && time.Now().Before(deadline); time.Sleep(time.Second) {
		if !told && notify != nil {
			notify()
			told = true
		}
	}
}

// --- the updater ---

// Runner runs a command and returns its combined output.
type Runner func(ctx context.Context, env []string, name string, args ...string) (string, error)

// execRunner runs the command in a process group of its own, so a daemon
// restart that ends the daemon's group leaves an npm install to finish. Its
// output goes to a file, as a pipe would break under it. It holds lock, when
// given, open until it exits.
func execRunner(ctx context.Context, lock *os.File, env []string, name string, args ...string) (string, error) {
	out, err := os.CreateTemp("", "aiq-update-")
	if err != nil {
		return "", err
	}
	defer os.Remove(out.Name())
	defer out.Close()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env, cmd.Stdout, cmd.Stderr = env, out, out
	proc.NewGroup(cmd)
	cmd.Cancel = func() error { return proc.KillGroup(cmd) }
	if lock != nil && runtime.GOOS != "windows" {
		cmd.ExtraFiles = []*os.File{lock}
	}
	err = cmd.Run()
	text, _ := os.ReadFile(out.Name())
	return strings.TrimSpace(string(text)), err
}

// Updater checks each provider's CLI at most once per Interval.
type Updater struct {
	// Resolve finds the CLI binary a launch would exec.
	Resolve  func(provider string) (string, error)
	Interval time.Duration
	Logf     func(format string, v ...any)
	// Event records an outcome worth keeping (an update, a rollback).
	Event func(provider, detail string)
	Run   Runner // nil runs commands for real

	last map[string]time.Time
	lock *os.File // the marker of the update being made, locked
}

// Tick checks every provider whose interval has passed.
func (u *Updater) Tick(now time.Time) {
	if u.last == nil {
		u.last = map[string]time.Time{}
	}
	for _, provider := range []string{"claude", "codex"} {
		if !u.finishInterrupted(provider, now) {
			continue
		}
		if t, ok := u.last[provider]; ok && now.Sub(t) < u.Interval {
			continue
		}
		u.last[provider] = now
		u.Check(provider)
	}
}

// Check updates provider's CLI if it is an npm install with a newer
// release, and returns what happened ("" when nothing was due).
func (u *Updater) Check(provider string) string {
	bin, err := u.Resolve(provider)
	if err != nil {
		return ""
	}
	in, ok := Detect(provider, bin)
	if !ok {
		return "" // native or unmanaged: it updates itself, or its owner does
	}
	env := in.env()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	latest, err := u.run(ctx, env, in.npm(), "view", in.Package, "version")
	cancel()
	if err != nil {
		u.Logf("update %s: npm view %s: %v: %s", provider, in.Package, err, lastLine(latest))
		return ""
	}
	latest = lastLine(latest)
	if !Newer(latest, in.Version) {
		return ""
	}
	return u.update(pending{Install: in, To: latest}, "")
}

// pending is what a marker holds: the update of Install to To. Failed is set
// once neither version could be installed, which is recorded one time.
type pending struct {
	Install
	To     string
	Failed bool
}

func (p pending) write(f *os.File) error {
	if err := f.Truncate(0); err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return json.NewEncoder(f).Encode(p)
}

// recoverWait is how long one check waits for the npm of an updater that is
// gone. A longer install is looked at again on the next one.
const recoverWait = time.Minute

// finishInterrupted finishes an update whose updater went away, and says
// whether provider is free for a check. The npm it left may still be at work
// and holds the marker's lock while it is; a second one would break both.
func (u *Updater) finishInterrupted(provider string, now time.Time) bool {
	marker := MarkerPath(provider)
	f, err := os.OpenFile(marker, os.O_RDWR, 0)
	if err != nil {
		return true
	}
	defer f.Close()
	done := func() bool {
		f.Close() // Windows removes no open file
		os.Remove(marker)
		return true
	}
	for until := time.Now().Add(recoverWait); ; time.Sleep(250 * time.Millisecond) {
		if err := filelock.TryExclusive(f); err == nil {
			break
		} else if !filelock.Busy(err) || time.Now().After(until) {
			u.Logf("update %s: an interrupted update has not ended yet: %v", provider, err)
			return false
		}
	}
	var p pending
	if err := json.NewDecoder(f).Decode(&p); err != nil || p.Provider != provider || p.Package != Packages[provider] || !filepath.IsAbs(p.Prefix) || !filepath.IsAbs(p.Bin) {
		u.Logf("update %s: an interrupted update left no usable record; if %s does not start, install it again with npm", provider, provider)
		return done()
	}
	if _, err := os.Stat(p.Prefix); os.IsNotExist(err) {
		u.Logf("update %s: %s, where an update was interrupted, is gone", provider, p.Prefix)
		return done()
	}
	if v := installedVersion(p.pkgDir()); v != "" && u.starts(p.Install) == nil {
		detail := fmt.Sprintf("%s %s -> %s was interrupted; %s is installed and starts", provider, p.Version, p.To, v)
		u.Logf("update %s", detail)
		u.Event(provider, detail)
		return done()
	}
	u.Logf("update %s: %s -> %s was interrupted and left it unusable; installing it again", provider, p.Version, p.To)
	f.Close()              // update takes the marker again
	u.last[provider] = now // the repair stands in for this interval's check
	u.update(p, " after an interrupted update")
	return false
}

// update installs p.To and puts p.Version back when it does not start. why is
// added to what is recorded. The marker stays when npm fails and leaves no CLI
// that starts, as without a network, and the next Tick tries again.
func (u *Updater) update(p pending, why string) string {
	in, latest := p.Install, p.To
	marker := MarkerPath(in.Provider)
	os.MkdirAll(filepath.Dir(marker), 0o700)
	f, err := os.OpenFile(marker, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		u.Logf("update %s: %v", in.Provider, err)
		return ""
	}
	defer f.Close()
	if err = filelock.TryExclusive(f); err == nil {
		err = p.write(f)
	}
	if err != nil {
		u.Logf("update %s: %v", in.Provider, err)
		return ""
	}
	u.lock = f
	broken := false
	defer func() {
		u.lock = nil
		if broken {
			p.Failed = true
			p.write(f)
			old := time.Now().Add(-markerStale)
			os.Chtimes(marker, old, old) // no launch waits for it meanwhile
			return
		}
		f.Close() // Windows removes no open file
		os.Remove(marker)
	}()

	if err := u.install(in, latest); err != nil {
		detail := fmt.Sprintf("%s %s -> %s failed%s (%v); putting %s back", in.Provider, in.Version, latest, why, err, in.Version)
		if rerr := u.install(in, in.Version); rerr != nil {
			detail += fmt.Sprintf(", and that failed too (%v)", rerr)
			if u.starts(in) != nil {
				broken = errors.Is(rerr, errNPM)
				if broken {
					detail += "; aiq tries again after its next poll"
				} else {
					detail += ": fix it by hand"
				}
			}
		}
		u.Logf("update %s", detail)
		if !p.Failed || !broken {
			u.Event(in.Provider, detail)
		}
		return detail
	}
	detail := fmt.Sprintf("%s %s -> %s%s", in.Provider, in.Version, latest, why)
	u.Logf("update %s", detail)
	u.Event(in.Provider, detail)
	return detail
}

// clearSetAside removes the copy of the package that a killed npm left. npm
// renames the old package to .<name>-<hash> beside it before it installs, and
// npm 10.9 and 11.4, for two, fail when that directory exists.
func (in Install) clearSetAside() {
	scope, name := filepath.Split(in.pkgDir())
	left := regexp.MustCompile(`^\.` + regexp.QuoteMeta(name) + `-[A-Za-z0-9]{1,8}$`)
	entries, _ := os.ReadDir(scope)
	for _, e := range entries {
		if e.IsDir() && left.MatchString(e.Name()) {
			os.RemoveAll(filepath.Join(scope, e.Name()))
		}
	}
}

// errNPM is an install that npm itself failed, so another try may work.
var errNPM = errors.New("npm install")

// install puts version in place and checks that it starts.
func (u *Updater) install(in Install, version string) error {
	in.clearSetAside()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	// --prefix pins the target: npm's own idea of its global prefix can be
	// another node's (a symlinked npm, an npmrc), and the update must land
	// in the package the launches run.
	if out, err := u.run(ctx, in.env(), in.npm(), "install", "-g", "--prefix", in.Prefix, in.Package+"@"+version); err != nil {
		return fmt.Errorf("%w: %v: %s", errNPM, err, lastLine(out))
	}
	if got := installedVersion(in.pkgDir()); got != version {
		return fmt.Errorf("npm left %q installed", got)
	}
	return u.starts(in)
}

func (u *Updater) starts(in Install) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if out, err := u.run(ctx, in.env(), in.Bin, "--version"); err != nil {
		return fmt.Errorf("%s --version: %v: %s", in.Provider, err, lastLine(out))
	}
	return nil
}

func (u *Updater) run(ctx context.Context, env []string, name string, args ...string) (string, error) {
	if u.Run != nil {
		return u.Run(ctx, env, name, args...)
	}
	return execRunner(ctx, u.lock, env, name, args...)
}

// npm is the installation's own npm, so the update lands where the
// launches look, whichever node (Homebrew, nvm) the shell would pick.
func (in Install) npm() string { return filepath.Join(in.Prefix, "bin", "npm") }

// env puts the installation's node first: npm and the CLI's own launcher
// script find node through PATH.
func (in Install) env() []string {
	env := os.Environ()
	for i, kv := range env {
		if strings.HasPrefix(kv, "PATH=") {
			env[i] = "PATH=" + filepath.Join(in.Prefix, "bin") + string(os.PathListSeparator) + strings.TrimPrefix(kv, "PATH=")
			return env
		}
	}
	return append(env, "PATH="+filepath.Join(in.Prefix, "bin"))
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	return strings.TrimSpace(s)
}
