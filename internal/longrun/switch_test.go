package longrun

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orlenko/aiq/internal/herdr"
	"github.com/orlenko/aiq/internal/state"
)

func TestSwitchProviderPairs(t *testing.T) {
	h := newHoldPool(t, true, true)
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg := h.s.Pool.Cfg
	cfg.Providers.Claude.Binary = bin
	cfg.Providers.Codex.Binary = bin
	cfg.Providers.Agy.Binary = bin
	if err := h.st.AddAccount(state.Account{ID: "agy/carbon", Provider: "agy", Name: "carbon", Enabled: true, Native: true}); err != nil {
		t.Fatal(err)
	}
	setUsed(t, h.st, "agy/carbon", 15)
	models := map[string]string{"claude": "opus", "codex": "gpt-6.3-astra", "agy": "gemini-4-carbon-high"}
	for from, model := range models {
		for to, want := range models {
			l := state.Lease{Provider: from, AccountID: from + "/source", Args: fmt.Sprintf(`["--model",%q]`, model), SwitchTo: to, Fallback: "codex,claude,agy"}
			acc, err := h.s.successor(l, time.Now())
			if from == to {
				if err == nil {
					t.Errorf("accepted same-provider switch to %s", to)
				}
				continue
			}
			if err != nil || acc.Provider != to {
				t.Fatalf("%s to %s: %s, %v", from, to, acc.ID, err)
			}
			cmd := strings.Join(h.s.successorArgs(l, acc, "", "", false, "handoff"), " ")
			if !strings.Contains(cmd, "--model "+want) || !strings.Contains(cmd, "--fallback "+to+",") || strings.Contains(cmd, "--resume-session") {
				t.Errorf("%s to %s: %s", from, to, cmd)
			}
		}
	}
}

func TestSwitchNeverChoosesAnotherPool(t *testing.T) {
	h := newHoldPool(t, true, true)
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h.s.Pool.Cfg.Providers.Claude.Binary = bin
	l := h.lease(t, func(l *state.Lease) {
		l.Drain, l.SwitchTo, l.DrainManual = state.DrainSwitchReady, "claude", true
	})
	for _, edit := range []func(*state.Lease){
		func(l *state.Lease) { l.Fallback = "codex" },
		func(l *state.Lease) { l.Launcher = "unavailable" },
		func(l *state.Lease) { l.SwitchTo = "copilot" },
		func(l *state.Lease) { l.SwitchTo = "other" },
		func(l *state.Lease) { l.SwitchTo = "agy"; l.Fallback = "agy"; l.Args = `["--model","gpt-6-luna"]` },
	} {
		bad := l
		edit(&bad)
		if _, err := h.s.successor(bad, time.Now()); err == nil {
			t.Fatal("took disallowed route")
		}
	}
	// A normal drain would prefer the healthy Codex account.
	setUsed(t, h.st, l.AccountID, 10)
	h.tick(t, l.ID)
	if strings.Join(h.moves, ",") != "claude/acct-b" {
		t.Fatalf("wrong destination: %v", h.moves)
	}
	h.moves = nil
	setUsed(t, h.st, "claude/acct-b", 100)
	got := h.tick(t, l.ID)
	if len(h.moves) != 0 || got.SwitchTo != "" || got.Drain != "" || got.DrainManual {
		t.Fatalf("lost destination should leave source running: %+v %v", got, h.moves)
	}
}

func TestSwitchWaitsForWrapUpEvenIfBlocked(t *testing.T) {
	h := newHoldPool(t, true, true)
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h.s.Pool.Cfg.Providers.Claude.Binary = bin
	l := h.lease(t, func(l *state.Lease) {
		l.Drain, l.SwitchTo, l.DrainManual = state.DrainSwitchWriting, "claude", true
	})
	setUsed(t, h.st, l.AccountID, 100)
	h.tick(t, l.ID)
	if len(h.moves) > 0 {
		t.Fatal("interrupted handoff")
	}
	if ok, err := h.st.AdvanceSwitch(l, state.DrainSwitchReady, time.Now()); !ok || err != nil {
		t.Fatal(err)
	}
	if err := h.st.MarkTurn(l.ID, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	h.tick(t, l.ID)
	if len(h.moves) > 0 {
		t.Fatal("interrupted a new turn")
	}
}

func TestSwitchTmuxWaitsForStop(t *testing.T) {
	h := newHoldPool(t, true, true)
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h.s.Pool.Cfg.Providers.Claude.Binary = bin
	// The fixture already supplies pane liveness. Even reading the screen
	// to guess whether a draft is present would be a regression.
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	t.Setenv("CALLS", calls)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(`#!/bin/sh
echo "$1" >> "$CALLS"
printf '%s\n' "$SCREEN"
`), 0700); err != nil {
		t.Fatal(err)
	}
	l := h.lease(t, func(l *state.Lease) {
		l.SwitchTo, l.Drain, l.DrainManual = "claude", state.DrainSwitch, true
		l.DrainAt = time.Now().Add(-10 * time.Minute).Unix()
	})
	for _, screen := range []string{"> ", "> my draft", "› \n  continuation", "› earlier\n  > ", "› earlier\ndraft\n\n> "} {
		t.Setenv("SCREEN", screen)
		got := h.tick(t, l.ID)
		if got.Drain != state.DrainSwitch || got.SwitchTo != "claude" || got.DrainAt != l.DrainAt || len(h.moves) != 0 {
			t.Fatal("idle switch changed before the next turn")
		}
		if _, err := os.Stat(calls); !os.IsNotExist(err) {
			t.Fatal("idle switch tried to interact with tmux")
		}
	}
}

func TestSwitchPromptDelivery(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err       error
		hookFirst bool
		want      string
	}{
		{"delayed acknowledgement", herdr.ErrSendUnconfirmed, false, state.DrainRequested},
		{"hook before acknowledgement", herdr.ErrSendUnconfirmed, true, state.DrainSwitchWriting},
		{"generation changed", herdr.ErrGenerationChanged, false, state.DrainNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHoldPool(t, true, true)
			now := time.Now()
			l := h.lease(t, func(l *state.Lease) {
				l.SwitchTo, l.DrainManual = "claude", true
				l.DrainAt = now.Unix()
			})
			if tc.hookFirst {
				if ok, err := h.st.AdvanceSwitch(l, state.DrainSwitchWriting, now); err != nil || !ok {
					t.Fatal("could not claim handoff", err)
				}
			}
			h.s.promptResult(l, now, tc.err)
			got, err := h.st.GetLease(l.ID)
			if err != nil || got.Drain != tc.want || (tc.want != state.DrainNone && got.SwitchTo != "claude") {
				t.Fatalf("wrong result: %v %+v", err, got)
			}
			if tc.want == state.DrainRequested {
				h.s.evaluateSwitch(got, now.Add(time.Minute))
				if ok, err := h.st.AdvanceSwitch(got, state.DrainSwitchWriting, now.Add(time.Minute)); err != nil || !ok {
					t.Fatal("late hook lost its claim", err)
				}
			}
		})
	}
}
