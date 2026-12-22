package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orlenko/aiq/internal/pool"
	"github.com/orlenko/aiq/internal/provider/claude"
	"github.com/orlenko/aiq/internal/state"
)

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{
		"claude/work": "claude/work",
		"user@x.com":  "user@x.com",
		"team&prod":   "'team&prod'",
		"$(rm -rf ~)": "'$(rm -rf ~)'",
		"it's":        `'it'\''s'`,
		"":            "''",
		"=ls":         "'=ls'",
		"a=b":         "'a=b'",
	} {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

// Telemetry comes from a poll: a usage row with a poll time, with or without
// windows (a good poll may find none running).
func TestPolledNeedsAPollTime(t *testing.T) {
	for _, c := range []struct {
		name string
		u    state.Usage
		ok   bool
		want bool
	}{
		{"poll time", state.Usage{ObservedAt: 300}, true, true},
		{"no usage row", state.Usage{}, false, false},
		{"no poll time", state.Usage{}, true, false},
	} {
		if got := polled(c.u, c.ok); got != c.want {
			t.Errorf("%s: polled = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestDoctorTelemetryAgeIsTheLastPolls(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("AIQ_DATA_DIR", filepath.Join(root, "data"))
	t.Setenv("AIQ_CONFIG", filepath.Join(root, "config.toml"))
	a, err := openApp()
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	now := time.Now()
	old := now.Add(-240 * time.Hour)
	telemetry := func(acc state.Account) (bool, string) {
		r := &doctorReport{byKey: map[string]*doctorFix{}}
		a.checkAccount(r, acc, now, nil)
		for _, c := range r.checks {
			if strings.Contains(c.text, "telemetry") {
				return c.ok, c.text
			}
		}
		t.Fatal("no telemetry check")
		return false, ""
	}
	add := func(id string, polled time.Time, ws ...state.Window) state.Account {
		acc := state.Account{ID: id, Provider: "codex", Name: strings.TrimPrefix(id, "codex/"), Enabled: true, Home: filepath.Join(root, id)}
		if err := a.st.AddAccount(acc); err != nil {
			t.Fatal(err)
		}
		if polled.IsZero() {
			// Never polled: only an exhaustion mark wrote the usage row.
			a.st.MarkExhausted(id, "limit", now.Add(time.Hour), now)
		} else {
			a.st.SetUsageMeta(id, "", 0, "", polled)
		}
		for _, w := range ws {
			w.AccountID = id
			if err := a.st.UpsertWindow(w); err != nil {
				t.Fatal(err)
			}
		}
		return acc
	}
	// Polled just now; the status line's session window is days old.
	fresh := add("codex/fresh", now,
		state.Window{Key: "session", Kind: state.KindShort, Source: "statusline", ObservedAt: old.Unix()},
		state.Window{Key: "weekly", Kind: state.KindWeekly, Source: "aiq", ObservedAt: now.Unix()})
	if ok, text := telemetry(fresh); !ok {
		t.Errorf("fresh poll reported stale: %s", text)
	}
	// Last polled days ago; a running status line keeps one window new.
	stalled := add("codex/stalled", old,
		state.Window{Key: "session", Kind: state.KindShort, Source: "statusline", ObservedAt: now.Unix()},
		state.Window{Key: "weekly", Kind: state.KindWeekly, Source: "aiq", ObservedAt: old.Unix()})
	if ok, text := telemetry(stalled); ok {
		t.Errorf("stalled poll reported fresh: %s", text)
	}
	// Polled just now, then a running session's status line rewrote every
	// row the poll stored.
	rewritten := add("codex/rewritten", now,
		state.Window{Key: "weekly", Kind: state.KindWeekly, Source: "statusline", ObservedAt: now.Unix()})
	if ok, text := telemetry(rewritten); !ok {
		t.Errorf("status line after a poll: %s", text)
	}
	// Polled just now, with no window running.
	if ok, text := telemetry(add("codex/idle", now)); !ok {
		t.Errorf("a good poll with no windows: %s", text)
	}
	// Never polled: a status line and an exhaustion mark wrote the records.
	never := add("codex/never", time.Time{},
		state.Window{Key: "session", Kind: state.KindShort, Source: "statusline", ObservedAt: now.Unix()})
	if ok, text := telemetry(never); ok || !strings.Contains(text, "no telemetry yet") {
		t.Errorf("never polled: %v %s", ok, text)
	}
}

func TestDoctorClaudeGrantLikelyWrong(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("AIQ_DATA_DIR", filepath.Join(root, "data"))
	t.Setenv("AIQ_CONFIG", filepath.Join(root, "config.toml"))
	a, err := openApp()
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()

	accA := state.Account{ID: "claude/work-a", Provider: "claude", Name: "work-a", Identity: "b@example.com", Enabled: true, Home: filepath.Join(root, "a")}
	accB := state.Account{ID: "claude/work-b", Provider: "claude", Name: "work-b", Identity: "b@example.com", Enabled: true, Home: filepath.Join(root, "b")}
	accNamed := state.Account{ID: "claude/c@example.com", Provider: "claude", Name: "c@example.com", Identity: "d@example.com", Enabled: true, Home: filepath.Join(root, "c")}
	for _, acc := range []state.Account{accA, accB, accNamed} {
		if err := a.st.AddAccount(acc); err != nil {
			t.Fatal(err)
		}
	}

	// Poll grant duplicates claude/work-b while CLI login is unique -> grant is wrong.
	uDupGrant := state.Usage{CLILogin: state.LoginIn, CLIIdentity: "a@example.com"}
	if !a.claudeGrantLikelyWrong(accA, uDupGrant) {
		t.Error("expected duplicate poll grant to point at authorize")
	}

	// Account named after the CLI email (neither is a duplicate) -> grant is wrong.
	uNamed := state.Usage{CLILogin: state.LoginIn, CLIIdentity: "c@example.com"}
	if !a.claudeGrantLikelyWrong(accNamed, uNamed) {
		t.Error("expected account named after CLI email to point at authorize")
	}

	// CLI login duplicates another account -> CLI login is wrong, not the grant.
	accClean := state.Account{ID: "claude/work-e", Provider: "claude", Name: "work-e", Identity: "e@example.com", Enabled: true, Home: filepath.Join(root, "e")}
	if err := a.st.AddAccount(accClean); err != nil {
		t.Fatal(err)
	}
	uDupCLI := state.Usage{CLILogin: state.LoginIn, CLIIdentity: "b@example.com"}
	if a.claudeGrantLikelyWrong(accClean, uDupCLI) {
		t.Error("expected duplicate CLI login to point at login, not authorize")
	}

	// Ambiguous mismatch (neither duplicates, name matches neither) -> default to login.
	uAmbig := state.Usage{CLILogin: state.LoginIn, CLIIdentity: "other@example.com"}
	if a.claudeGrantLikelyWrong(accClean, uAmbig) {
		t.Error("expected ambiguous mismatch to default to login")
	}
}

func TestDoctorPlanAccountFixUsesTargetIdentityForGrant(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("AIQ_DATA_DIR", filepath.Join(root, "data"))
	t.Setenv("AIQ_CONFIG", filepath.Join(root, "config.toml"))
	a, err := openApp()
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()

	acc := state.Account{
		ID:       "claude/a@example.com",
		Provider: "claude",
		Name:     "a@example.com",
		Identity: "b@example.com",
		Enabled:  true,
		Home:     filepath.Join(root, "a"),
	}
	fix := &doctorFix{key: "account:" + acc.ID, account: true}
	a.planAccountFix(fix, acc, accountNeeds{grant: true, targetIdentity: "a@example.com"})
	if !strings.Contains(fix.command, "aiq account authorize claude/a@example.com") {
		t.Errorf("command = %q, want account authorize", fix.command)
	}
	if strings.Contains(fix.command, "account login") {
		t.Errorf("command = %q, should not run account login", fix.command)
	}
	steps := strings.Join(fix.steps, "\n")
	if !strings.Contains(steps, "sign in as a@example.com") {
		t.Errorf("steps = %q, want target identity a@example.com", steps)
	}
	if strings.Contains(steps, "b@example.com") {
		t.Errorf("steps = %q, should not mention wrong grant identity b@example.com", steps)
	}
}

func TestDoctorGrantRepairPersistsWithoutFollowupPoll(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		name := "disabled"
		if enabled {
			name = "enabled"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv("AIQ_DATA_DIR", t.TempDir())
			a, err := openApp()
			if err != nil {
				t.Fatal(err)
			}
			defer a.close()
			acc := state.Account{ID: "claude/right@example.org", Name: "right@example.org", Provider: "claude", Identity: "wrong@example.org", Home: t.TempDir(), Enabled: enabled}
			if err := a.st.AddAccount(acc); err != nil {
				t.Fatal(err)
			}
			if err := a.st.SetCLILogin(acc.ID, true, acc.Name, time.Now()); err != nil {
				t.Fatal(err)
			}
			u, ok, err := a.st.GetUsage(acc.ID)
			if err != nil || !ok || !pool.CLIMismatch(acc.Identity, u) || !a.claudeGrantLikelyWrong(acc, u) {
				t.Fatal("grant repair was not indicated", err)
			}
			if err := a.adoptGrantIdentity(acc, &claude.Usage{}); err == nil {
				t.Fatal("a missing profile cannot prove the repair")
			}
			cur, err := a.grantRetryAccount(acc)
			if err != nil || cur.Identity != acc.Identity {
				t.Fatal("unverified grant changed identity", err)
			}
			if err := a.adoptGrantIdentity(cur, &claude.Usage{Identity: u.CLIIdentity}); err != nil {
				t.Fatal(err)
			}
			repaired, err := a.st.GetAccount(acc.ID)
			if err != nil || repaired.Enabled != enabled || repaired.Identity != u.CLIIdentity || pool.CLIMismatch(repaired.Identity, u) {
				t.Fatal("repair did not persist before optional follow-up poll", err)
			}
		})
	}
}
