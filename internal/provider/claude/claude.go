// Package claude implements the Claude Code provider. Each account is a
// CLAUDE_CONFIG_DIR: either the user's real ~/.claude (a "native" account)
// or an overlay home that symlinks everything in ~/.claude and carries only
// its own credential (Keychain entry on macOS, .credentials.json on Linux).
package claude

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"golang.org/x/term"

	"github.com/orlenko/aiq/internal/fsutil"
	"github.com/orlenko/aiq/internal/overlay"
	"github.com/orlenko/aiq/internal/paths"
	"github.com/orlenko/aiq/internal/proc"
)

// authEnvVars can override subscription auth per Anthropic's documented
// precedence (cloud-provider flags and ANTHROPIC_* rank above the stored
// login), so managed launches must not inherit them.
var authEnvVars = []string{
	"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN",
	"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY",
}

// Provider launches Claude Code. Command builds a child process for the
// real CLI (the caller decides how the binary is found).
type Provider struct {
	Command func(args []string, env []string) *exec.Cmd
}

// OverlaySpec describes an account home layered over the real ~/.claude.
func OverlaySpec(home string) overlay.Spec {
	// .claude.json is private per account: Claude Code rewrites it with a
	// tmp+rename on every change, which would detach a shared symlink at the
	// first write and lose one side's changes at the next sync. It is seeded
	// from the real ~/.claude.json when the account is created (see Seed).
	return overlay.Spec{
		Real:    paths.RealClaudeHome(),
		Overlay: home,
		Exclude: []string{".credentials.json", ".credentials.json.bak", ".claude.json", ".claude.json.backup"},
		// WriteFileAtomic prepends a dot to the destination basename.
		SkipPrefixes: []string{".DS_Store", ".aiq-", "." + tokenFile + ".tmp-"},
		LockDir:      paths.LocksDir(),
	}
}

// baseEnv strips auth overrides and any inherited config-dir pointer.
func baseEnv(inheritAuthEnv bool) []string {
	env := proc.ProviderEnv(inheritAuthEnv)
	if !inheritAuthEnv {
		env = proc.SanitizeEnv(env, authEnvVars...)
	} else if t := os.Getenv(tokenEnvVar); t != "" && t == parentToken() {
		env = proc.SanitizeEnv(env, tokenEnvVar)
	}
	// An inherited CLAUDE_CONFIG_DIR from a routed parent must not leak
	// into a differently routed child; the real one is re-derived below.
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" && d != paths.RealClaudeHome() {
		env = proc.SanitizeEnv(env, "CLAUDE_CONFIG_DIR")
	}
	return env
}

// Env builds the child environment for a launch on the given home, with the
// home's token when it logs in with one. A token the caller asked to inherit
// stays.
func (p *Provider) Env(home string, native bool, inheritAuthEnv bool) []string {
	env := loginEnv(home, native, inheritAuthEnv)
	if native || slices.ContainsFunc(env, func(kv string) bool { return proc.EnvNamed(kv, tokenEnvVar) }) {
		return env
	}
	if t, ok, _ := loadToken(home); ok {
		env = proc.WithClaudeToken(env, t.Token)
	}
	return env
}

// loginEnv is Env without the home's token, which would otherwise answer for
// the Claude Code login that Login makes and AuthStatus asks about.
func loginEnv(home string, native bool, inheritAuthEnv bool) []string {
	env := baseEnv(inheritAuthEnv)
	if !native {
		env = append(env, "CLAUDE_CONFIG_DIR="+home)
	} else if real := paths.RealClaudeHome(); real != filepath.Join(userHome(), ".claude") {
		env = append(env, "CLAUDE_CONFIG_DIR="+real)
	}
	return env
}

func userHome() string {
	h, _ := os.UserHomeDir()
	return h
}

// Login runs `claude auth login` interactively inside the account home.
func (p *Provider) Login(home string, native bool) error {
	fmt.Fprintln(os.Stderr, "Running `claude auth login` — authenticate in the browser as the account you are enrolling.")
	code, err := proc.RunInteractive(p.Command([]string{"auth", "login"}, loginEnv(home, native, false)))
	if err != nil {
		return fmt.Errorf("claude auth login: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("claude auth login exited with code %d", code)
	}
	return nil
}

// AuthStatus reports the email logged in for a home ("" when logged out).
func (p *Provider) AuthStatus(home string, native bool) (email string, loggedIn bool, err error) {
	cmd := p.Command([]string{"auth", "status"}, loginEnv(home, native, false))
	// A logged-out home exits 1 and still prints the JSON, so the answer is
	// read from the output whatever the exit status.
	out, runErr := cmd.Output()
	return parseAuthStatus(out, runErr)
}

func parseAuthStatus(out []byte, runErr error) (email string, loggedIn bool, err error) {
	var doc struct {
		LoggedIn *bool  `json:"loggedIn"`
		Email    string `json:"email"`
	}
	start := strings.Index(string(out), "{")
	if start < 0 || json.Unmarshal(out[start:], &doc) != nil || doc.LoggedIn == nil {
		if runErr != nil {
			return "", false, fmt.Errorf("claude auth status: %w", runErr)
		}
		return "", false, fmt.Errorf("claude auth status: no login state in output")
	}
	return doc.Email, *doc.LoggedIn, nil
}

// HasCredential reports whether the home is logged in. Cheap heuristic:
// native homes always count; overlays count once a login marker or a token exists.
func HasCredential(home string, native bool) bool {
	if native {
		return true
	}
	if _, err := os.Stat(filepath.Join(home, ".aiq-login")); err == nil {
		return true
	}
	if _, err := os.Stat(filepath.Join(home, ".credentials.json")); err == nil {
		return true
	}
	return HasToken(home)
}

// MarkLoggedIn records that an overlay home authenticated (macOS keeps the
// credential in the Keychain, so the directory itself carries no evidence).
func MarkLoggedIn(home, email string) error {
	return os.WriteFile(filepath.Join(home, ".aiq-login"), []byte(email+"\n"), 0o600)
}

// passthrough lists subcommands that manage the CLI itself and must run on
// the user's real home, unrouted.
var passthrough = map[string]bool{
	"auth": true, "setup-token": true, "update": true, "install": true,
	"doctor": true, "version": true, "--version": true, "-v": true,
	"--help": true, "-h": true,
}

// SeedPrivate copies per-account state that starts from the user's copy.
func SeedPrivate(home string) error {
	return overlay.Seed(paths.ClaudeGlobalJSON(), filepath.Join(home, ".claude.json"))
}

// Passthrough reports whether args should bypass routing.
func Passthrough(args []string) bool {
	if len(args) == 0 {
		return false
	}
	return passthrough[args[0]]
}

// IsWorker classifies an invocation: -p/--print, or a non-terminal stdout,
// means a disposable worker; everything else is an interactive session.
func IsWorker(args []string) bool {
	for _, a := range args {
		if a == "-p" || a == "--print" || strings.HasPrefix(a, "--print=") {
			return true
		}
	}
	return !term.IsTerminal(int(os.Stdout.Fd()))
}

var modelRe = regexp.MustCompile(`"model"\s*:\s*"([^"]+)"`)

// DefaultModel reads the "model" setting from the real settings.json.
func DefaultModel() string {
	data, err := os.ReadFile(filepath.Join(paths.RealClaudeHome(), "settings.json"))
	if err != nil {
		return ""
	}
	if m := modelRe.FindSubmatch(data); m != nil {
		return string(m[1])
	}
	return ""
}

// CopyProjectTrust copies the per-project entry of .claude.json (which holds
// the trust-dialog acceptance and per-project settings) from one account to
// another, so a session moved between accounts is not stopped by the trust
// prompt. Missing entries are not an error.
func CopyProjectTrust(srcHome string, srcNative bool, dstHome string, dstNative bool, workspace string) error {
	src := filepath.Join(srcHome, ".claude.json")
	if srcNative {
		src = paths.ClaudeGlobalJSON()
	}
	dst := filepath.Join(dstHome, ".claude.json")
	if dstNative {
		dst = paths.ClaudeGlobalJSON()
	}
	if src == dst {
		return nil
	}
	srcData, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	var srcDoc map[string]json.RawMessage
	if err := json.Unmarshal(srcData, &srcDoc); err != nil {
		return err
	}
	var srcProjects map[string]json.RawMessage
	if json.Unmarshal(srcDoc["projects"], &srcProjects) != nil {
		return nil
	}
	keys := projectKeys(srcProjects, workspace, runtime.GOOS)
	if len(keys) == 0 {
		return nil
	}
	dstDoc := map[string]json.RawMessage{}
	if data, err := os.ReadFile(dst); err == nil {
		if err := json.Unmarshal(data, &dstDoc); err != nil {
			return err
		}
	}
	dstProjects := map[string]json.RawMessage{}
	if raw, ok := dstDoc["projects"]; ok {
		json.Unmarshal(raw, &dstProjects)
	}
	copied := false
	for _, k := range keys {
		if _, exists := dstProjects[k]; exists {
			continue // keep the destination's own history and settings
		}
		dstProjects[k] = srcProjects[k]
		copied = true
	}
	if !copied {
		return nil
	}
	enc, err := json.Marshal(dstProjects)
	if err != nil {
		return err
	}
	dstDoc["projects"] = enc
	out, err := json.MarshalIndent(dstDoc, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(dst, out)
}

// projectKeys returns the keys of projects that name workspace. Claude Code keys a project
// by its path. On Windows it writes that path with forward slashes, and with the drive
// letter in either case, so there every spelling of the same path counts.
func projectKeys(projects map[string]json.RawMessage, workspace, goos string) []string {
	if goos != "windows" {
		if projects[workspace] == nil {
			return nil
		}
		return []string{workspace}
	}
	same := func(p string) string { return strings.ToLower(strings.ReplaceAll(p, `\`, "/")) }
	want := same(workspace)
	var keys []string
	for k, v := range projects {
		if v != nil && same(k) == want {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return keys
}

// HookSettings renders the --settings JSON that wires aiq's hooks into a
// long session. Hooks are only attached to sessions launched this way.
func HookSettings(aiqBin string) string {
	return LaunchSettings(aiqBin, "")
}
