package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/orlenko/aiq/internal/config"
	"github.com/orlenko/aiq/internal/fsutil"
	"github.com/orlenko/aiq/internal/paths"
	"github.com/orlenko/aiq/internal/pool"
	"github.com/orlenko/aiq/internal/proc"
	"github.com/orlenko/aiq/internal/provider/agy"
	"github.com/orlenko/aiq/internal/provider/claude"
	"github.com/orlenko/aiq/internal/provider/codex"
	"github.com/orlenko/aiq/internal/quota"
	"github.com/orlenko/aiq/internal/state"
	"github.com/orlenko/aiq/internal/tier"
)

func cmdAccount(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: aiq account list|add|login|authorize|poll|models|label|order|enable|disable|rename|remove|use|next|import|link")
	}
	a, err := openApp()
	if err != nil {
		return err
	}
	defer a.close()
	sub, rest := args[0], args[1:]
	if sub == "add" || sub == "login" {
		var err error
		if rest, a.claudeToken, err = tokenFlag(rest); err != nil {
			return err
		}
		if rest, a.codexDeviceAuth, err = loginModeFlags(rest); err != nil {
			return err
		}
		if hasFlag(rest, "-h") || hasFlag(rest, "--help") {
			rest = nil // falls through to the subcommand's usage error
		} else if err := checkLoginFlags(sub, rest, a.codexDeviceAuth); err != nil {
			return err
		} else if err := checkTokenFlag(sub, rest, a.codexDeviceAuth, a.claudeToken); err != nil {
			return err
		}
	}
	switch sub {
	case "list":
		return a.accountList()
	case "add":
		pos := positionals(rest)
		if len(pos) < 2 {
			return fmt.Errorf("usage: aiq account add <%s> <name> [--no-login] [--device-auth|--browser|--token-stdin]", config.ProviderList("|"))
		}
		return a.accountAdd(pos[0], pos[1], !hasFlag(rest, "--no-login"))
	case "login":
		if len(rest) < 1 {
			return fmt.Errorf("usage: aiq account login <provider>/<name> [--device-auth|--browser|--token-stdin]")
		}
		if err := a.accountLogin(rest[0]); err != nil {
			return err
		}
		// A successful Codex poll both verifies the new login and clears a
		// stored auth rejection so routing can use the account immediately.
		if acc, err := a.st.GetAccount(rest[0]); err == nil && acc.Provider == "codex" {
			return a.pollAndReport(rest[0])
		}
		return nil
	case "authorize":
		if len(rest) < 1 {
			return fmt.Errorf("usage: aiq account authorize claude/<name> | codex/<name>")
		}
		return a.accountAuthorize(rest[0])
	case "poll":
		return a.pollAndReport(rest...)
	case "models":
		if len(rest) != 1 || !strings.HasPrefix(rest[0], "agy/") {
			return fmt.Errorf("usage: aiq account models agy/<name>")
		}
		return a.accountAgyModels(rest[0])
	case "label":
		if len(rest) < 2 {
			return fmt.Errorf("usage: aiq account label <provider>/<name> <text>")
		}
		return a.accountLabel(rest[0], strings.Join(rest[1:], " "))
	case "order":
		return a.accountOrder(rest)
	case "enable", "disable":
		if len(rest) < 1 {
			return fmt.Errorf("usage: aiq account %s <provider>/<name>", sub)
		}
		if err := a.st.SetEnabled(rest[0], sub == "enable"); err != nil {
			return err
		}
		fmt.Printf("%s %sd\n", rest[0], sub)
		return nil
	case "rename":
		var pos []string
		for _, r := range rest {
			if r != "--keep-home" {
				pos = append(pos, r)
			}
		}
		if len(pos) != 2 {
			return fmt.Errorf("usage: aiq account rename <provider>/<name> <new-name> [--keep-home]")
		}
		return a.accountRename(pos[0], pos[1], hasFlag(rest, "--keep-home"))
	case "remove":
		if len(rest) < 1 {
			return fmt.Errorf("usage: aiq account remove <provider>/<name> [--purge]")
		}
		return a.accountRemove(rest[0], hasFlag(rest, "--purge"))
	case "use":
		if len(rest) < 1 {
			return fmt.Errorf("usage: aiq account use <provider>/<name>")
		}
		acc, err := a.st.GetAccount(rest[0])
		if err != nil {
			return err
		}
		ws := workspaceID()
		if err := a.st.SetAffinity(acc.Provider, ws, acc.ID, time.Now()); err != nil {
			return err
		}
		fmt.Printf("%s pinned to %s\n", ws, acc.ID)
		return nil
	case "next":
		if len(rest) < 1 {
			return fmt.Errorf("usage: aiq account next <provider>")
		}
		return a.accountNext(rest[0])
	case "import":
		return a.accountImport(rest)
	case "link":
		if len(rest) < 2 {
			return fmt.Errorf("usage: aiq account link <provider>/<name> <aiquota-id>")
		}
		return a.accountLink(rest[0], rest[1])
	}
	return fmt.Errorf("unknown account subcommand %q", sub)
}

// accountAgyModels checks the default tier IDs on one account without starting
// a session. The diagnostic stays off the launch path.
func (a *app) accountAgyModels(id string) error {
	acc, err := a.st.GetAccount(id)
	if err != nil {
		return err
	}
	if acc.Provider != "agy" {
		return fmt.Errorf("model catalog check requires an agy account")
	}
	agyCLI, err := a.agyProvider()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	env := agyCLI.Env(acc.Home, acc.Native, false)
	// The launch trampoline still needs the router's config and state when
	// Antigravity's HOME points at an account overlay.
	env = append(proc.SanitizeEnv(env, "AIQ_CONFIG", "AIQ_DATA_DIR"),
		"AIQ_CONFIG="+paths.ConfigFile(), "AIQ_DATA_DIR="+paths.DataDir())
	cmd := providerCommandContext(ctx, "agy", []string{"models"}, env)
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return fmt.Errorf("agy model catalog check timed out for %s", acc.ID)
	}
	if err != nil {
		return fmt.Errorf("could not list agy models for %s: %w; verify the account login", acc.ID, err)
	}
	available := make(map[string]bool)
	for line := range strings.SplitSeq(string(out), "\n") {
		if model, _, ok := strings.Cut(line, "\t"); ok {
			available[strings.TrimSpace(model)] = true
		}
	}
	if len(available) == 0 {
		return fmt.Errorf("agy models returned no recognizable catalog entries for %s", acc.ID)
	}
	var missing []string
	for n, model := range tier.Models["agy"] {
		if model == "" {
			continue
		}
		status := "available"
		if !available[model] {
			status = "unavailable"
			if !slices.Contains(missing, model) { // one model may fill two tiers
				missing = append(missing, model)
			}
		}
		fmt.Printf("tier %d  %-28s  %s\n", n, model, status)
	}
	if len(missing) > 0 {
		return fmt.Errorf("agy account %s does not list %s", acc.ID, strings.Join(missing, ", "))
	}
	return nil
}

// loginModeFlags strips --device-auth and --browser from args. They pick
// how `codex login` authenticates; with neither, a headless machine gets
// the device code.
func loginModeFlags(args []string) (rest []string, deviceAuth *bool, err error) {
	for _, arg := range args {
		var v bool
		switch arg {
		case "--device-auth":
			v = true
		case "--browser":
			v = false
		default:
			rest = append(rest, arg)
			continue
		}
		if deviceAuth != nil && *deviceAuth != v {
			return nil, nil, fmt.Errorf("--device-auth and --browser cannot be combined")
		}
		deviceAuth = &v
	}
	return rest, deviceAuth, nil
}

// checkLoginFlags refuses what `add` and `login` would otherwise ignore: a
// misspelled flag, and a login mode for a login that has no such choice.
func checkLoginFlags(sub string, rest []string, deviceAuth *bool) error {
	for _, arg := range rest {
		if strings.HasPrefix(arg, "-") && !(sub == "add" && arg == "--no-login") {
			return fmt.Errorf("unknown flag %s for aiq account %s (account names cannot start with -)", arg, sub)
		}
	}
	pos := positionals(rest)
	if deviceAuth == nil || len(pos) == 0 {
		return nil
	}
	target := pos[0]
	if hasFlag(rest, "--no-login") {
		return fmt.Errorf("--device-auth and --browser choose a login mode, and --no-login skips the login")
	}
	if target != "codex" && !strings.HasPrefix(target, "codex/") {
		return fmt.Errorf("--device-auth and --browser apply only to Codex logins")
	}
	return nil
}

// tokenFlag strips --token-stdin from args. Its errors never repeat an
// argument, which could be the token itself.
func tokenFlag(args []string) (rest []string, token bool, err error) {
	for _, arg := range args {
		switch {
		case arg == "--token-stdin":
			token = true
		case strings.HasPrefix(arg, "--token"):
			return nil, false, errors.New("--token-stdin takes no value: the token is read from standard input, because other users can see arguments")
		default:
			rest = append(rest, arg)
		}
	}
	return rest, token, nil
}

// checkTokenFlag refuses --token-stdin where it would do nothing, and an extra
// argument beside it, which could be a token that missed standard input.
func checkTokenFlag(sub string, rest []string, deviceAuth *bool, token bool) error {
	if !token {
		return nil
	}
	if deviceAuth != nil || hasFlag(rest, "--no-login") {
		return errors.New("--token-stdin is a login of its own; it cannot be combined with --device-auth, --browser or --no-login")
	}
	want := 1
	if sub == "add" {
		want = 2
	}
	pos := positionals(rest)
	if len(pos) > want {
		return errors.New("too many arguments with --token-stdin: the token is read from standard input")
	}
	if len(pos) > 0 && pos[0] != "claude" && !strings.HasPrefix(pos[0], "claude/") {
		return errors.New("--token-stdin applies only to Claude accounts")
	}
	return nil
}

const maxTokenInput = 8 << 10

// readClaudeToken reads a `claude setup-token` token from in, without echo
// when in is a terminal.
func readClaudeToken(in *os.File) (string, error) {
	var data []byte
	var err error
	terminal := term.IsTerminal(int(in.Fd()))
	if terminal {
		fmt.Fprint(os.Stderr, "Paste the token from `claude setup-token` (it stays hidden): ")
		data, err = term.ReadPassword(int(in.Fd()))
		fmt.Fprintln(os.Stderr)
	} else {
		data, err = io.ReadAll(io.LimitReader(in, maxTokenInput+1))
	}
	if err != nil {
		return "", fmt.Errorf("read the token: %w", err)
	}
	return checkClaudeTokenInput(data, terminal)
}

func checkClaudeTokenInput(data []byte, terminal bool) (string, error) {
	// ReadPassword uses canonical input on Unix. The terminal can silently
	// discard an oversized paste after 1023 bytes on macOS or 4095 on Linux.
	// Stay below both cutoffs so a truncated prefix cannot replace a login.
	if terminal && len(data) > 512 {
		return "", errors.New("token paste exceeds 512 bytes, pipe the token to --token-stdin instead")
	}
	if len(data) > maxTokenInput {
		return "", fmt.Errorf("token input exceeds %d bytes", maxTokenInput)
	}
	return claude.CheckToken(string(data))
}

// positionals is args without its flags.
func positionals(args []string) []string {
	var pos []string
	for _, arg := range args {
		if !strings.HasPrefix(arg, "-") {
			pos = append(pos, arg)
		}
	}
	return pos
}

func hasFlag(args []string, flag string) bool {
	for _, a := range args {
		if a == flag {
			return true
		}
	}
	return false
}

func (a *app) accountList() error {
	accounts, err := a.st.ListAccounts("")
	if err != nil {
		return err
	}
	if len(accounts) == 0 {
		fmt.Printf("no accounts — run: aiq account add <%s> <name>\n", config.ProviderList("|"))
		return nil
	}
	fmt.Printf("%-20s %-8s %-6s %-6s %-30s %-24s %s\n", "ACCOUNT", "STATE", "LOGIN", "POLL", "IDENTITY", "LABEL", "HOME")
	for _, acc := range accounts {
		st := "enabled"
		if !acc.Enabled {
			st = "disabled"
		}
		login := "yes"
		u, _, _ := a.st.GetUsage(acc.ID)
		switch {
		case !pool.HasCredential(acc) || u.CLILogin == state.LoginOut:
			login = "NO"
		case u.CLILogin == state.LoginUnreadable:
			login = "NO ACCESS"
		case pool.CLIMismatch(acc.Identity, u):
			login = "WRONG"
		}
		poll := "yes"
		if acc.Provider == "claude" && !claude.HasGrant(acc.Home) {
			poll = "NO"
		}
		home := acc.Home
		if acc.Native {
			home += " (native)"
		}
		fmt.Printf("%-20s %-8s %-6s %-6s %-30s %-24s %s\n", acc.ID, st, login, poll, acc.Identity, a.cfg.Display.Labels[acc.ID], shortHome(home))
	}
	return nil
}

func shortHome(p string) string {
	home, _ := os.UserHomeDir()
	if home != "" && strings.HasPrefix(p, home) {
		return "~" + p[len(home):]
	}
	return p
}

func homeFor(provider, name string) string {
	return filepath.Join(homesDir(provider), name)
}

// homeOwner names the account other than except whose recorded home is home,
// or "". An account's home holds its login, so each home belongs to one account.
func (a *app) homeOwner(home, except string) (string, error) {
	accounts, err := a.st.ListAccounts("")
	if err != nil {
		return "", err
	}
	for _, acc := range accounts {
		if acc.ID != except && acc.Home != "" && sameHome(acc.Home, home) {
			return acc.ID, nil
		}
	}
	return "", nil
}

// sameHome says whether two paths name one directory: the same path, the same
// existing directory under two names, or on macOS, whose file system ignores
// case, two paths that differ only in case.
func sameHome(x, y string) bool {
	x, y = filepath.Clean(x), filepath.Clean(y)
	if x == y || runtime.GOOS == "darwin" && strings.EqualFold(x, y) {
		return true
	}
	xi, errx := os.Stat(x)
	yi, erry := os.Stat(y)
	return errx == nil && erry == nil && os.SameFile(xi, yi)
}

func validName(name string) error {
	if name == "" || strings.ContainsAny(name, "/ \t\n") || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "-") {
		return fmt.Errorf("invalid account name %q", name)
	}
	return nil
}

// accountAdd creates an overlay home for a new account, logs the CLI in,
// and (Claude) authorizes the poll grant. An Antigravity account is the
// user's real ~/.gemini login, registered as native: its CLI reads no
// variable for another home, so one account per machine for now.
func (a *app) accountAdd(provider, name string, login bool) error {
	if !knownProvider(provider) {
		return fmt.Errorf("provider must be %s", providerList())
	}
	if err := validName(name); err != nil {
		return err
	}
	id := state.AccountID(provider, name)
	if _, err := a.st.GetAccount(id); err == nil {
		return fmt.Errorf("%s already exists", id)
	}
	acc := state.Account{
		ID: id, Provider: provider, Name: name, Enabled: true,
		Home: homeFor(provider, name), Priority: 100, CreatedAt: time.Now().Unix(),
	}
	if provider == "agy" {
		others, err := a.st.ListAccounts("agy")
		if err != nil {
			return err
		}
		if len(others) > 0 {
			return fmt.Errorf("%s is already registered as the agy account; agy runs on the real ~/.gemini login, one account per machine in this release (aiq account remove %s first)", others[0].ID, others[0].ID)
		}
		acc.Native, acc.Home = true, paths.RealAgyHome()
	}
	if provider == "copilot" {
		others, err := a.st.ListAccounts("copilot")
		if err != nil {
			return err
		}
		if len(others) > 0 {
			return fmt.Errorf("%s is already registered as the copilot account; copilot runs on the real ~/.copilot login, one account per machine in this release (aiq account remove %s first)", others[0].ID, others[0].ID)
		}
		acc.Native, acc.Home = true, paths.RealCopilotHome()
	}
	if !acc.Native {
		owner, err := a.homeOwner(acc.Home, "")
		if err != nil {
			return err
		}
		if owner != "" {
			return fmt.Errorf("%s is already the home of %s; pick another name", shortHome(acc.Home), owner)
		}
	}
	// Read the token first: a bad one leaves no half-made account behind.
	token := ""
	if a.claudeToken && login {
		var err error
		if token, err = readClaudeToken(os.Stdin); err != nil {
			return err
		}
	}
	if err := a.prepareHome(acc); err != nil {
		return err
	}
	if err := a.st.AddAccount(acc); err != nil {
		return err
	}
	a.appendOrder(id)
	fmt.Printf("added %s (home %s)\n", id, shortHome(acc.Home))
	if provider == "agy" {
		a.maybeInstallAgyStatusline()
	}
	if !login {
		return nil
	}
	if token != "" {
		return a.saveClaudeToken(acc, token)
	}
	if err := a.accountLogin(id); err != nil {
		return err
	}
	if provider == "claude" {
		if err := a.accountAuthorize(id); err != nil {
			return err
		}
	}
	return a.pollAndReport(id)
}

// saveClaudeToken makes a `claude setup-token` token the account's login. The
// token names nobody, so the identity stays what the account had. The poll
// grant remains a step of its own: it asks for a code on the standard input,
// which a piped token has used up.
func (a *app) saveClaudeToken(acc state.Account, token string) error {
	now := time.Now()
	if err := claude.SaveToken(acc.Home, token, now); err != nil {
		return err
	}
	a.st.SetCLILogin(acc.ID, true, "", now)
	a.st.LogEvent(acc.Provider, acc.ID, "login", "token", now)
	fmt.Printf("%s logs in with a token; aiq cannot tell whose it is, so check that you made it as the right account\n", acc.ID)
	if !claude.HasGrant(acc.Home) {
		fmt.Printf("to let aiq read its quota, run: aiq account authorize %s\n", shellQuote(acc.ID))
	}
	return nil
}

// accountLoginToken replaces an account's login with a token.
func (a *app) accountLoginToken(acc state.Account) error {
	if acc.Native {
		return fmt.Errorf("%s runs on your real Claude Code login; a token needs an account of its own: aiq account add claude <name> --token-stdin", acc.ID)
	}
	token, err := readClaudeToken(os.Stdin)
	if err != nil {
		return err
	}
	if err := a.prepareHome(acc); err != nil {
		return err
	}
	return a.saveClaudeToken(acc, token)
}

// accountLogin runs the provider's browser login inside the account home.
func (a *app) accountLogin(id string) error {
	acc, err := a.st.GetAccount(id)
	if err != nil {
		return err
	}
	if a.claudeToken {
		return a.accountLoginToken(acc)
	}
	if err := a.prepareHome(acc); err != nil {
		return err
	}
	// who is the identity the login itself reported, where it can differ
	// from the account's.
	who := ""
	switch acc.Provider {
	case "claude":
		p, err := a.claudeProvider()
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "Step 1/2 for %s: Claude Code login.\n", id)
		if err := p.Login(acc.Home, acc.Native); err != nil {
			return err
		}
		// Read the stored credential rather than asking the CLI, which run
		// from inside another Claude Code session can answer for that one.
		login, err := claude.ProbeStoredLogin(acc.Home, acc.Native, time.Now())
		if err != nil {
			return err
		}
		email, ok := login.Email, login.LoggedIn
		if ok && email == "" {
			// The profile read failed; the token is fresh, so the CLI can
			// answer without starting a refresh.
			if email, ok, err = p.AuthStatus(acc.Home, acc.Native); err != nil {
				return err
			}
		}
		a.st.SetCLILogin(acc.ID, ok, email, time.Now())
		if !ok {
			return fmt.Errorf("login did not complete for %s", id)
		}
		if !acc.Native {
			claude.MarkLoggedIn(acc.Home, email)
			// A token outranks the stored login in every launch.
			if err := claude.DeleteToken(acc.Home); err != nil {
				return fmt.Errorf("%s is logged in, but its old token is still in use: %w", id, err)
			}
		}
		// With a poll grant, the identity is the account whose quota aiq
		// reads. A login as someone else must not overwrite it, or the
		// mismatch that holds the account from routing would vanish.
		who = email
		if acc.Identity != "" && claude.HasGrant(acc.Home) && !strings.EqualFold(email, acc.Identity) {
			fmt.Fprintf(os.Stderr, "aiq: warning: %s is now logged in as %s, but its quota poll reads %s; aiq will not route to it until they match.\n"+
				"aiq: log in again as %s, or if the account really changed hands, run: aiq account authorize %s\n", id, email, acc.Identity, acc.Identity, shellQuote(id))
			break
		}
		acc.Identity = email
	case "codex":
		p, err := a.codexProvider()
		if err != nil {
			return err
		}
		p.AccountID = shellQuote(acc.ID)
		if err := p.Login(acc.Home, acc.Native); err != nil {
			return err
		}
		acc, who = a.checkCodexLogin(acc)
	case "agy":
		p, err := a.agyProvider()
		if err != nil {
			return err
		}
		// The CLI keeps its token in the OS keyring, so the only way to
		// tell a login is to ask it: /usage succeeds or reports that a
		// sign-in is needed. Identity arrives through session telemetry.
		a.maybeInstallAgyStatusline()
		probe := func() (*agy.Usage, error) {
			return p.Poll(acc.Home, acc.Native, agy.ProbeDir(paths.DataDir()), time.Now(), time.Duration(a.cfg.Poll.TimeoutSeconds)*time.Second)
		}
		u, err := probe()
		if errors.Is(err, agy.ErrNotLoggedIn) {
			if err := p.Login(acc.Home, acc.Native); err != nil {
				return err
			}
			u, err = probe()
		}
		if err != nil {
			return fmt.Errorf("%s: %w", id, err)
		}
		if !acc.Native {
			agy.MarkLoggedIn(acc.Home, u.Identity)
		}
		if u.Identity != "" {
			acc.Identity = u.Identity
		}
	case "copilot":
		p, err := a.copilotProvider()
		if err != nil {
			return err
		}
		if err := p.Login(acc.Home, acc.Native); err != nil {
			return err
		}
	}
	loggedIn := cmp.Or(who, acc.Identity)
	a.st.UpdateAccount(acc)
	a.st.LogEvent(acc.Provider, acc.ID, "login", loggedIn, time.Now())
	a.warnDuplicateIdentity(acc, loggedIn, "login")
	fmt.Printf("%s logged in%s\n", id, identitySuffix(loggedIn))
	return nil
}

// checkCodexLogin compares the email a Codex login left in the home with
// the account's identity. A login as someone else keeps the identity, so
// the account is held from routing instead of spending the other person's
// quota, and says how to settle it.
func (a *app) checkCodexLogin(acc state.Account) (state.Account, string) {
	email, _ := codex.Identity(codex.AuthPath(acc.Home))
	if email == "" {
		fmt.Fprintf(os.Stderr, "aiq: warning: could not read which account signed in to %s; aiq keeps it recorded as %s\n", acc.ID, cmp.Or(acc.Identity, "unknown"))
		return acc, ""
	}
	stored := acc.Identity
	acc, mismatch := a.pool.RecordCodexLogin(acc, email, time.Now())
	if mismatch {
		fmt.Fprintf(os.Stderr, "aiq: warning: %s is now logged in as %s, but aiq has it as %s; aiq will not route to it until they match.\n"+
			"aiq: log in again as %s, or if the account really changed hands, run: aiq account authorize %s\n", acc.ID, email, stored, stored, shellQuote(acc.ID))
	}
	return acc, email
}

// accountAuthorizeCodex confirms that a Codex account changed hands: it
// adopts the email its home is logged in as. It reads only that home's
// auth.json, with no browser and no network.
func (a *app) accountAuthorizeCodex(acc state.Account) error {
	email, _ := codex.Identity(codex.AuthPath(acc.Home))
	if email == "" {
		return fmt.Errorf("cannot read which account %s is logged in as (%s); run: aiq account login %s", acc.ID, shortHome(codex.AuthPath(acc.Home)), shellQuote(acc.ID))
	}
	was := acc.Identity
	acc.Identity = email
	if err := a.st.UpdateAccount(acc); err != nil {
		return err
	}
	now := time.Now()
	a.st.SetCLILogin(acc.ID, true, email, now)
	a.st.LogEvent(acc.Provider, acc.ID, "login", fmt.Sprintf("identity confirmed: was %s, now %s", cmp.Or(was, "none"), email), now)
	fmt.Printf("%s identity: was %s, now %s\n", acc.ID, cmp.Or(was, "none"), email)
	a.warnDuplicateIdentity(acc, email, "login")
	return nil
}

// errGrantPollFailed reports a poll grant that was saved but could not be
// used: the authorization itself need not be redone.
var errGrantPollFailed = errors.New("grant saved but the first poll failed")

// accountAuthorize mints aiq's own poll grant for a Claude account.
func (a *app) accountAuthorize(id string) error {
	acc, err := a.st.GetAccount(id)
	if err != nil {
		return err
	}
	if acc.Provider == "codex" {
		return a.accountAuthorizeCodex(acc)
	}
	if acc.Provider != "claude" {
		return fmt.Errorf("only Claude accounts (poll grant) and Codex accounts (confirm the logged-in identity) can be authorized; %s is polled through its own CLI", acc.ID)
	}
	fmt.Fprintf(os.Stderr, "Step 2/2 for %s: quota polling grant.\n", id)
	g, err := claude.Authorize(os.Stdin, os.Stderr)
	if err != nil {
		return err
	}
	if err := claude.SaveGrant(claude.GrantPath(acc.Home), g); err != nil {
		return err
	}
	u, err := claude.Poll(claude.GrantPath(acc.Home), time.Now())
	if err != nil {
		return fmt.Errorf("%w: %w", errGrantPollFailed, err)
	}
	if err := a.adoptGrantIdentity(acc, u); err != nil {
		return fmt.Errorf("%w: %w", errGrantPollFailed, err)
	}
	fmt.Printf("%s poll grant saved%s\n", id, identitySuffix(u.Identity))
	return nil
}

// adoptGrantIdentity adopts a new grant's identity on the account, warns if
// it disagrees with the CLI login or duplicates another account, and logs
// the authorization.
func (a *app) adoptGrantIdentity(acc state.Account, u *claude.Usage) error {
	id := acc.ID
	usage, _, err := a.st.GetUsage(id)
	if err != nil {
		return err
	}
	// A successful usage request can still lack the separate profile
	// response. Keep the saved grant for retry until the mismatch is proven
	// resolved, including for accounts that the daemon does not poll.
	if u.Identity == "" && pool.CLIMismatch(acc.Identity, usage) {
		return fmt.Errorf("grant profile unavailable for %s; retry the saved grant poll", id)
	}
	if u.Identity != "" {
		if usage.CLILogin == state.LoginIn && usage.CLIIdentity != "" && !strings.EqualFold(usage.CLIIdentity, u.Identity) {
			fmt.Fprintf(os.Stderr, "WARNING: Claude Code in %s is logged in as %s but the poll grant belongs to %s. Redo one of them so they match: aiq account login %s / aiq account authorize %s\n",
				id, usage.CLIIdentity, u.Identity, shellQuote(id), shellQuote(id))
		}
		if !strings.EqualFold(acc.Identity, u.Identity) {
			err := a.st.SaveClaudePoll(acc, u.Identity, pool.SourceAIQ, u.Windows, state.Usage{
				Plan: u.Plan, ResetCredits: u.ResetCredits, ResetCreditExpiry: u.ResetCreditExpiry,
				ResetCreditID: u.ResetCreditID, Extra: u.Extra, ObservedAt: time.Now().Unix(),
			})
			if errors.Is(err, state.ErrClaudePollChanged) {
				// The daemon can poll the new grant first. Keep its quota if
				// it already adopted this identity in the original home.
				cur, readErr := a.grantRetryAccount(acc)
				if readErr != nil {
					return readErr
				}
				if strings.EqualFold(cur.Identity, u.Identity) {
					err = nil
				}
			}
			if err != nil {
				return err
			}
		}
		a.warnDuplicateIdentity(acc, u.Identity, "authorize")
	}
	a.st.LogEvent("claude", acc.ID, "authorize", u.Identity, time.Now())
	return nil
}

func (a *app) pollAndReport(ids ...string) error {
	results := a.pool.Refresh(ids...)
	failed := 0
	for _, r := range results {
		if r.Err != nil {
			failed++
			fmt.Printf("%-20s %s\n", r.ID, r.Err)
		} else {
			fmt.Printf("%-20s polled\n", r.ID)
		}
	}
	if failed > 0 && failed == len(results) {
		return fmt.Errorf("every poll failed")
	}
	return nil
}

func identitySuffix(email string) string {
	if email == "" {
		return ""
	}
	return " as " + email
}

// warnDuplicateIdentity flags two accounts that authenticated as one login.
func (a *app) warnDuplicateIdentity(acc state.Account, identity, redoCmd string) {
	if identity == "" {
		return
	}
	accounts, _ := a.st.ListAccounts(acc.Provider)
	for _, other := range accounts {
		if other.ID != acc.ID && strings.EqualFold(other.Identity, identity) {
			fmt.Fprintf(os.Stderr, "WARNING: %s and %s are both %s — the browser authorized the account it was already signed in as. Sign out of the provider and run: aiq account %s %s\n",
				acc.ID, other.ID, identity, redoCmd, shellQuote(acc.ID))
		}
	}
}

// --- display config ---

func (a *app) appendOrder(id string) {
	for _, o := range a.cfg.Display.Order {
		if o == id {
			return
		}
	}
	a.cfg.Display.Order = append(a.cfg.Display.Order, id)
	config.Save(a.cfg)
}

func (a *app) accountLabel(id, label string) error {
	if _, err := a.st.GetAccount(id); err != nil {
		return err
	}
	if label == "" || label == "-" {
		delete(a.cfg.Display.Labels, id)
	} else {
		a.cfg.Display.Labels[id] = label
	}
	if err := config.Save(a.cfg); err != nil {
		return err
	}
	fmt.Printf("%s label: %q (in %s)\n", id, a.cfg.Display.Labels[id], paths.ConfigFile())
	return nil
}

// accountOrder sets the display order; with no ids it prints the current one.
func (a *app) accountOrder(ids []string) error {
	accounts, err := a.st.ListAccounts("")
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		view, err := a.pool.View(0)
		if err != nil {
			return err
		}
		var all []string
		for _, v := range view.Accounts {
			all = append(all, v.ID)
			fmt.Printf("%-20s %s\n", v.ID, a.cfg.Display.Labels[v.ID])
		}
		fmt.Printf("\nreorder with:\n  aiq account order %s\n(or edit [display] order in %s)\n", strings.Join(all, " "), paths.ConfigFile())
		return nil
	}
	known := map[string]bool{}
	for _, acc := range accounts {
		known[acc.ID] = true
	}
	seen := map[string]bool{}
	var order []string
	for _, id := range ids {
		if !known[id] {
			return fmt.Errorf("no such account: %s", id)
		}
		if seen[id] {
			return fmt.Errorf("repeated: %s", id)
		}
		seen[id] = true
		order = append(order, id)
	}
	// Anything not named keeps its relative position, after the named ones.
	for _, id := range a.cfg.Display.Order {
		if known[id] && !seen[id] {
			order = append(order, id)
			seen[id] = true
		}
	}
	for _, acc := range accounts {
		if !seen[acc.ID] {
			order = append(order, acc.ID)
		}
	}
	a.cfg.Display.Order = order
	if err := config.Save(a.cfg); err != nil {
		return err
	}
	fmt.Printf("order: %s\n", strings.Join(order, " · "))
	return nil
}

// --- lifecycle ---

// noRunningSessions is an error naming acc's running sessions, if it has any.
func (a *app) noRunningSessions(acc state.Account) error {
	live, err := a.st.PruneLeases(pool.Hostname(), proc.Alive)
	if err != nil {
		return err
	}
	var busy []string
	for _, l := range live {
		if l.AccountID == acc.ID {
			busy = append(busy, fmt.Sprintf("lease %d (%s, pid %d, %s)", l.ID, l.Mode, l.PID, shortHome(l.Cwd)))
		}
	}
	if len(busy) > 0 {
		return fmt.Errorf("%s has running sessions; end them first (long ones with aiq long stop <lease>):\n  %s",
			acc.ID, strings.Join(busy, "\n  "))
	}
	return nil
}

func (a *app) accountRemove(id string, purge bool) error {
	acc, err := a.st.GetAccount(id)
	if err != nil {
		return err
	}
	// Another account on the same home keeps it, purge or not.
	sharer := ""
	if !acc.Native {
		if sharer, err = a.homeOwner(acc.Home, acc.ID); err != nil {
			return err
		}
	}
	deletes := purge && !acc.Native && sharer == "" &&
		strings.HasPrefix(filepath.Clean(acc.Home), filepath.Clean(paths.DataDir())+string(filepath.Separator))
	if deletes {
		if err := a.noRunningSessions(acc); err != nil {
			return err
		}
	}
	if err := a.st.RemoveAccount(id); err != nil {
		return err
	}
	var order []string
	for _, o := range a.cfg.Display.Order {
		if o != id {
			order = append(order, o)
		}
	}
	a.cfg.Display.Order = order
	delete(a.cfg.Display.Labels, id)
	config.Save(a.cfg)
	fmt.Printf("removed %s\n", id)
	if sharer != "" {
		fmt.Printf("home kept at %s: %s uses it too\n", shortHome(acc.Home), sharer)
	} else if deletes {
		if acc.Provider == "claude" {
			if err := claude.DeleteKeychainCredential(acc.Home); err != nil {
				fmt.Fprintf(os.Stderr, "aiq: the login is still in the keychain as %q: %v\n", claude.KeychainService(acc.Home), err)
			}
		}
		if err := os.RemoveAll(acc.Home); err != nil {
			return err
		}
		fmt.Printf("deleted %s\n", shortHome(acc.Home))
	} else if purge && !acc.Native {
		fmt.Printf("home kept at %s: it is outside aiq's data directory\n", shortHome(acc.Home))
	} else if !acc.Native {
		fmt.Printf("home kept at %s (pass --purge to delete it)\n", shortHome(acc.Home))
	}
	return nil
}

// accountRename renames an account everywhere aiq keeps its name: the state
// database (usage, windows, leases, affinity, launch history, events), the
// display labels and order, and, when it sits at the default path, the
// overlay home with its macOS keychain credential and any aiquota pointer
// into it. A session running on the account holds the old name and home in
// its environment, so the rename waits until none is.
func (a *app) accountRename(oldID, newName string, keepHome bool) error {
	acc, err := a.st.GetAccount(oldID)
	if err != nil {
		return err
	}
	if p, n, ok := strings.Cut(newName, "/"); ok {
		if p != acc.Provider {
			return fmt.Errorf("%s is a %s account; it cannot become %s", acc.ID, acc.Provider, newName)
		}
		newName = n
	}
	if err := validName(newName); err != nil {
		return err
	}
	newID := state.AccountID(acc.Provider, newName)
	if newID == acc.ID {
		return fmt.Errorf("%s already has that name", acc.ID)
	}
	if _, err := a.st.GetAccount(newID); err == nil {
		return fmt.Errorf("%s already exists", newID)
	}
	newHome := acc.Home
	move := !acc.Native && !keepHome && filepath.Clean(acc.Home) == homeFor(acc.Provider, acc.Name)
	if move {
		newHome = homeFor(acc.Provider, newName)
		owner, err := a.homeOwner(newHome, acc.ID)
		if err != nil {
			return err
		}
		if owner != "" {
			return fmt.Errorf("%s is already the home of %s; pick another name or pass --keep-home", shortHome(newHome), owner)
		}
		if owner, err = a.homeOwner(acc.Home, acc.ID); err != nil {
			return err
		}
		if owner != "" {
			return fmt.Errorf("%s is also the home of %s; pass --keep-home", shortHome(acc.Home), owner)
		}
	}
	if err := a.noRunningSessions(acc); err != nil {
		return err
	}

	keychain := false
	if move {
		if _, err := os.Lstat(newHome); err == nil {
			return fmt.Errorf("%s already exists; move it aside or pass --keep-home", shortHome(newHome))
		}
		if acc.Provider == "claude" {
			if keychain, err = claude.CopyKeychainCredential(acc.Home, newHome); err != nil {
				return err
			}
		}
		if err := os.Rename(acc.Home, newHome); err != nil && !os.IsNotExist(err) {
			if keychain {
				claude.DeleteKeychainCredential(newHome)
			}
			return err
		}
	}
	if err := a.st.RenameAccount(acc.ID, newID, newName, newHome); err != nil {
		if move {
			os.Rename(newHome, acc.Home)
			if keychain {
				claude.DeleteKeychainCredential(newHome)
			}
		}
		return err
	}
	if keychain {
		if err := claude.DeleteKeychainCredential(acc.Home); err != nil {
			fmt.Fprintf(os.Stderr, "aiq: the old keychain item %s is still there: %v\n", claude.KeychainService(acc.Home), err)
		}
	}

	if label, ok := a.cfg.Display.Labels[acc.ID]; ok {
		delete(a.cfg.Display.Labels, acc.ID)
		a.cfg.Display.Labels[newID] = label
	}
	for i, o := range a.cfg.Display.Order {
		if o == acc.ID {
			a.cfg.Display.Order[i] = newID
		}
	}
	if err := config.Save(a.cfg); err != nil {
		fmt.Fprintf(os.Stderr, "aiq: renamed, but saving %s failed: %v\n", paths.ConfigFile(), err)
	}
	if move && acc.QuotaID != "" {
		a.repointAiquota(acc.QuotaID, acc.Home, newHome)
	}
	a.st.LogEvent(acc.Provider, newID, "rename", "from "+acc.ID, time.Now())

	fmt.Printf("renamed %s to %s\n", acc.ID, newID)
	if move {
		fmt.Printf("home moved to %s", shortHome(newHome))
		if keychain {
			fmt.Print(" (keychain login carried over)")
		}
		fmt.Println()
	}
	return nil
}

// repointAiquota follows a home move in aiquota's config when its credential
// path lies inside the old home. aiquota is optional, so failures only warn.
func (a *app) repointAiquota(quotaID, oldHome, newHome string) {
	path := quota.ConfigPath(a.cfg.Aiquota.Config)
	qcfg, err := quota.LoadConfig(path)
	if err != nil {
		return
	}
	for _, qa := range qcfg.Accounts {
		if qa.ID != quotaID {
			continue
		}
		rel, err := filepath.Rel(oldHome, qa.Credentials)
		if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
			return
		}
		if err := quota.SetCredentials(path, quotaID, filepath.Join(newHome, rel)); err != nil {
			fmt.Fprintf(os.Stderr, "aiq: aiquota %s still points into the old home: %v\n", quotaID, err)
			return
		}
		fmt.Printf("aiquota %s re-pointed\n", quotaID)
		return
	}
}

func (a *app) accountNext(provider string) error {
	ws := workspaceID()
	current, _ := a.st.GetAffinity(provider, ws)
	cands, err := a.pool.Candidates(provider)
	if err != nil {
		return err
	}
	pol := a.pool.Policy(provider, state.ModeInteractive, time.Now())
	pol.Sticky = false
	pol.SkipID = current
	ranked := selectorRank(pol, cands)
	for _, r := range ranked {
		if r.Eligible {
			a.st.SetAffinity(provider, ws, r.ID, time.Now())
			fmt.Printf("%s now uses %s (was %s)\n", ws, r.ID, orNone(current))
			return nil
		}
	}
	return fmt.Errorf("no other eligible %s account", provider)
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// --- import from aiquota (optional convenience on machines that have it) ---

// accountImport adopts aiquota accounts. Codex credentials and Claude poll
// grants are copied into the aiq homes and aiquota's config is re-pointed at
// them, so one file is refreshed by both tools. Labels and grid order come
// along into [display]. The Claude account matching the current ~/.claude
// login is registered as native; the others need `aiq account login`.
func (a *app) accountImport(args []string) error {
	cfgPath := quota.ConfigPath(a.cfg.Aiquota.Config)
	qcfg, err := quota.LoadConfig(cfgPath)
	if err != nil {
		return fmt.Errorf("aiquota config: %w (aiquota is optional; use `aiq account add` instead)", err)
	}
	identity := map[string]string{}
	if snap, err := quota.LoadSnapshot(quota.SnapshotPath(a.cfg.Aiquota.Snapshot)); err == nil {
		for _, qa := range snap.Accounts {
			identity[qa.ID] = qa.Identity
		}
	}
	names := map[string]string{}
	var only []string
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
			continue
		}
		id, name, _ := strings.Cut(arg, "=")
		only = append(only, id)
		if name != "" {
			names[id] = name
		}
	}
	wanted := func(id string) bool {
		if len(only) == 0 {
			return true
		}
		for _, o := range only {
			if o == id {
				return true
			}
		}
		return false
	}

	nativeClaude := ""
	if p, err := a.claudeProvider(); err == nil {
		if email, ok, err := p.AuthStatus(paths.RealClaudeHome(), true); err == nil && ok {
			nativeClaude = email
		}
	}

	existing := map[string]state.Account{}
	if accounts, err := a.st.ListAccounts(""); err == nil {
		for _, acc := range accounts {
			if acc.QuotaID != "" {
				existing[acc.QuotaID] = acc
			}
		}
	}

	var needLogin []string
	for _, qa := range qcfg.Accounts {
		if !wanted(qa.ID) || (qa.Provider != "claude" && qa.Provider != "codex") {
			continue
		}
		acc, known := existing[qa.ID]
		if !known {
			name := names[qa.ID]
			if name == "" {
				name = defaultName(qa.ID, qa.Provider)
			}
			if err := validName(name); err != nil {
				return err
			}
			id := state.AccountID(qa.Provider, name)
			if _, err := a.st.GetAccount(id); err == nil {
				return fmt.Errorf("%s already exists; pick another name with %s=<name>", id, qa.ID)
			}
			acc = state.Account{
				ID: id, Provider: qa.Provider, Name: name, Enabled: true,
				Home: homeFor(qa.Provider, name), QuotaID: qa.ID, Identity: identity[qa.ID],
				Priority: 100, CreatedAt: time.Now().Unix(),
			}
			if qa.Provider == "claude" && nativeClaude != "" && strings.EqualFold(nativeClaude, identity[qa.ID]) {
				acc.Native = true
				acc.Home = paths.RealClaudeHome()
			}
			if acc.Native {
				claudes, err := a.st.ListAccounts("claude")
				if err != nil {
					return err
				}
				for _, other := range claudes {
					if other.Native {
						return fmt.Errorf("%s is already the native claude login; one per machine in this release (aiq account link %s %s, and import then treats it as %s)", other.ID, other.ID, qa.ID, other.ID)
					}
				}
			} else {
				owner, err := a.homeOwner(acc.Home, "")
				if err != nil {
					return err
				}
				if owner != "" {
					return fmt.Errorf("%s is already the home of %s; pick another name with %s=<name>", shortHome(acc.Home), owner, qa.ID)
				}
			}
		}
		if qa.Provider == "codex" && !known {
			if err := codex.ImportAuth(qa.Credentials, acc.Home); err != nil {
				return fmt.Errorf("%s: %w", qa.ID, err)
			}
			// The poll checks the account against the email in auth.json,
			// so record the same value rather than aiquota's.
			if email, _ := codex.Identity(codex.AuthPath(acc.Home)); email != "" {
				acc.Identity = email
			}
			if err := a.prepareHome(acc); err != nil {
				return err
			}
			if err := quota.SetCredentials(cfgPath, qa.ID, codex.AuthPath(acc.Home)); err != nil {
				return fmt.Errorf("repoint aiquota %s: %w", qa.ID, err)
			}
			fmt.Printf("imported %s from aiquota %s (auth.json moved to %s; aiquota re-pointed)\n", acc.ID, qa.ID, shortHome(acc.Home))
		}
		if qa.Provider == "claude" {
			if !known && !acc.Native {
				if err := a.prepareHome(acc); err != nil {
					return err
				}
			}
			// aiquota's Claude grant is a PKCE grant of exactly the shape aiq
			// polls with: adopt it as the poll grant and share the file.
			if !claude.HasGrant(acc.Home) && qa.Credentials != "" && qa.Credentials != "keychain" {
				if err := fsutil.CopyFileAtomic(qa.Credentials, claude.GrantPath(acc.Home)); err != nil {
					return fmt.Errorf("%s: copy grant: %w", qa.ID, err)
				}
				if err := quota.SetCredentials(cfgPath, qa.ID, claude.GrantPath(acc.Home)); err != nil {
					return fmt.Errorf("repoint aiquota %s: %w", qa.ID, err)
				}
				fmt.Printf("%s: poll grant adopted from aiquota %s (aiquota re-pointed)\n", acc.ID, qa.ID)
			}
			if !known {
				if acc.Native {
					fmt.Printf("imported %s from aiquota %s as the native ~/.claude login (%s)\n", acc.ID, qa.ID, nativeClaude)
				} else {
					needLogin = append(needLogin, acc.ID)
					fmt.Printf("imported %s from aiquota %s (home %s) — needs a login\n", acc.ID, qa.ID, shortHome(acc.Home))
				}
			}
		}
		if !known {
			if err := a.st.AddAccount(acc); err != nil {
				return err
			}
			a.st.LogEvent(acc.Provider, acc.ID, "import", "from aiquota "+qa.ID, time.Now())
		}
		if qa.Label != "" {
			if _, set := a.cfg.Display.Labels[acc.ID]; !set {
				a.cfg.Display.Labels[acc.ID] = qa.Label
			}
		}
		a.appendOrder(acc.ID)
	}
	if err := config.Save(a.cfg); err != nil {
		return err
	}
	if err := a.pollAndReport(); err != nil {
		fmt.Fprintln(os.Stderr, "aiq:", err)
	}
	if len(needLogin) > 0 {
		fmt.Println()
		fmt.Println("Log the remaining Claude accounts in (browser opens; sign out of claude.ai first, or use a private window):")
		for _, id := range needLogin {
			fmt.Printf("  aiq account login %s\n", id)
		}
	}
	return nil
}

func (a *app) accountLink(id, quotaID string) error {
	acc, err := a.st.GetAccount(id)
	if err != nil {
		return err
	}
	cfg, err := quota.LoadConfig(quota.ConfigPath(a.cfg.Aiquota.Config))
	if err != nil {
		return fmt.Errorf("aiquota config: %w", err)
	}
	for _, qa := range cfg.Accounts {
		if qa.ID == quotaID {
			if qa.Provider != acc.Provider {
				return fmt.Errorf("aiquota %s is a %s account, %s is %s", quotaID, qa.Provider, id, acc.Provider)
			}
			acc.QuotaID = quotaID
			if err := a.st.UpdateAccount(acc); err != nil {
				return err
			}
			fmt.Printf("%s linked to aiquota %s\n", id, quotaID)
			return nil
		}
	}
	return fmt.Errorf("aiquota has no account %q", quotaID)
}

// defaultName strips a provider prefix from an aiquota id: "codex-work" →
// "work", "claude-personal" → "personal", "codex1" → "codex1".
func defaultName(quotaID, provider string) string {
	name := strings.TrimPrefix(quotaID, provider+"-")
	if name == "" {
		return quotaID
	}
	return name
}
