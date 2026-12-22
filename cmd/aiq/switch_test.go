//go:build darwin || linux

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orlenko/aiq/internal/config"
	"github.com/orlenko/aiq/internal/herdr"
	"github.com/orlenko/aiq/internal/longrun"
	"github.com/orlenko/aiq/internal/paths"
	"github.com/orlenko/aiq/internal/pool"
	"github.com/orlenko/aiq/internal/state"
	"github.com/orlenko/aiq/internal/testenv"
	"github.com/orlenko/aiq/internal/transcript"
)

// Drive the CLI, daemon tick, provider hooks and replacement in an isolated
// terminal. Both Codex accounts have headroom throughout.
func TestSwitchLongSession(t *testing.T) {
	for _, backend := range []string{"tmux", "herdr"} {
		t.Run(backend, func(t *testing.T) { switchFixture(t, backend) })
	}
}

func switchFixture(t *testing.T, backend string) {
	clearLongContext(t)
	tool := "tmux"
	if backend == "herdr" {
		tool = "hc"
	}
	if _, err := exec.LookPath(tool); err != nil {
		t.Skip(tool + " unavailable")
	}
	root, err := os.MkdirTemp("/tmp", "aiqh-switch-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIQ_DATA_DIR", filepath.Join(root, "data"))
	t.Setenv("AIQ_CONFIG", filepath.Join(root, "config.toml"))
	t.Setenv("TMUX_TMPDIR", root)
	t.Setenv("HC_SOCKET", filepath.Join(root, "core.sock"))
	t.Setenv("HC_SESSION", "switch-fixture")
	bin := filepath.Join(root, "aiq")
	if out, err := testenv.GoCommand("build", "-buildvcs=false", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("fixture: %v %s", err, out)
	}
	fake := filepath.Join(root, "provider")
	t.Setenv("SWITCH_ROOT", root)
	t.Setenv("SWITCH_NOTE", longrun.HandoffPath(root))
	if err := os.WriteFile(fake, []byte(`#!/bin/sh
set -eu
if [ "$AIQ_PROVIDER" = claude ]; then
  printf '%s\n' "$@" > "$SWITCH_ROOT/args"
  exec sleep 60
fi
hook() { printf '{}' | "$SWITCH_ROOT/aiq" codex-hook "$1"; }
hook sessionstart
printf '\n> '
touch "$SWITCH_ROOT/started"
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$SWITCH_ROOT/input"
  hook userpromptsubmit > "$SWITCH_ROOT/instruction"
  if [ ! -s "$SWITCH_ROOT/instruction" ]; then
    hook stop > "$SWITCH_ROOT/instruction"
  fi
  mkdir -p "$(dirname "$SWITCH_NOTE")"
  printf 'fixture handoff\n' > "$SWITCH_NOTE"
  hook stop
  touch "$SWITCH_ROOT/finished"
done
`), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Long.IdleGraceSeconds = 0
	cfg.Providers.Claude.Binary = fake
	cfg.Providers.Codex.Binary = fake
	cfg.Daemon.Listen = "127.0.0.1:1"
	cfg.Updates.Enabled = false
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	if err := paths.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	st, err := state.Open(paths.StateDB())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, id := range []string{"codex/one", "codex/two", "claude/three"} {
		p, n, _ := state.ParseAccountID(id)
		if err := st.AddAccount(state.Account{ID: id, Name: n, Provider: p, Home: root, Enabled: true, Native: true}); err != nil {
			t.Fatal(err)
		}
		setFakeUsage(t, st, id, 10)
	}
	run := func(program string, args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, program, args...)
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %s", filepath.Base(program), err, out)
		}
		return string(out)
	}
	await := func(name string) string {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(30 * time.Millisecond) {
			if b, err := os.ReadFile(filepath.Join(root, name)); err == nil {
				return string(b)
			}
		}
		leases, _ := st.ListLeases()
		events, _ := st.ListEvents(3)
		t.Fatalf("timeout waiting for %s: %+v %+v", name, leases, events)
		return ""
	}
	args := []string{"long", "--backend", backend, "codex", "--account", "one", "--model-tier", "1"}
	if backend == "herdr" {
		run("hc", "server", "start", "--json")
		defer stopFixtureCore(t)
		run("hc", append([]string{"run", "--bg", "--json", "--no-parent", "--cwd", root, "--", bin}, args...)...)
	} else {
		socket := filepath.Join(root, fmt.Sprintf("tmux-%d", os.Getuid()), "default")
		if err := os.MkdirAll(filepath.Dir(socket), 0700); err != nil {
			t.Fatal(err)
		}
		run("tmux", "-S", socket, "-f", "/dev/null", "new-session", "-d", "-s", "sentinel", "exec sleep 60")
		defer run("tmux", "-S", socket, "kill-server")
		run(bin, args...)
	}
	await("started")
	lease := func() state.Lease {
		t.Helper()
		all, err := st.ListLeases()
		if err != nil || len(all) != 1 {
			t.Fatalf("leases: %v %v", all, err)
		}
		return all[0]
	}
	first := lease()
	// A service can run without a UTF-8 locale, even if the session was
	// started from an interactive shell.
	t.Setenv("LC_ALL", "C")
	t.Setenv("LANG", "C")
	t.Setenv("LC_CTYPE", "C")
	message := run(bin, "switch", ".", "claude")
	s := &longrun.Supervisor{Pool: &pool.Pool{Cfg: cfg, St: st}, AiqBin: bin, Logf: t.Logf}
	s.Tick()
	wantInput := transcript.AiqSwitchCue
	if backend == "tmux" {
		if !strings.Contains(message, "next message") {
			t.Fatal("missing idle tmux instructions")
		}
		s.Tick()
		if l := lease(); l.Drain != state.DrainSwitch || l.SwitchTo != "claude" || l.PID != first.PID || l.InTurn() {
			t.Fatal("idle tmux session did not wait for a turn")
		}
		if _, err := os.Stat(filepath.Join(root, "input")); !os.IsNotExist(err) {
			t.Fatal("daemon submitted input to tmux")
		}
		// Simulate the user's next message on the isolated server.
		wantInput = "finish my turn"
		run("tmux", "send-keys", "-t", first.Pane, "-l", wantInput)
		run("tmux", "send-keys", "-t", first.Pane, "Enter")
	}
	await("finished")
	if l := lease(); l.Drain != state.DrainSwitchReady || l.SwitchTo != "claude" || l.PID != first.PID || l.InTurn() {
		t.Fatalf("wrong handoff state: %+v", l)
	}
	out := await("instruction")
	if !strings.Contains(out, "switch to claude") || !strings.Contains(out, "handoff note") {
		t.Fatalf("instruction: %s", out)
	}
	if backend == "tmux" && !strings.Contains(out, `"decision":"block"`) {
		t.Fatal("expected the stop hook to request the note after the user's turn")
	}
	s.Tick()
	if out := await("args"); !strings.Contains(out, "at the user's request") || !strings.Contains(out, "Read the handoff note") || !strings.Contains(out, "--model\nopus") {
		t.Fatalf("successor: %s", out)
	}
	second := lease()
	if second.AccountID != "claude/three" || second.SwitchTo != "" || second.TakeoverOf != first.ID || second.PID == first.PID || !strings.Contains(second.Fallback, "codex") {
		t.Fatalf("replacement: %+v", second)
	}
	if backend == "herdr" {
		if !sameNativeFamily(first.Pane, second.Pane) || first.Pane == second.Pane {
			t.Fatal("wrong terminal generation")
		}
		if err := herdr.Stop(second.Pane, second.PID); err != nil {
			t.Fatal(err)
		}
	} else if first.Pane != second.Pane {
		t.Fatal("changed pane")
	}
	if await("input") != wantInput+"\n" {
		t.Fatal("unexpected input to provider")
	}
}
