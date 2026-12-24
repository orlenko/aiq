package longrun

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/orlenko/aiq/internal/state"
	"github.com/orlenko/aiq/internal/tmux"
)

// fakeTmux puts a tmux that prints message to stderr and fails first on PATH.
func fakeTmux(t *testing.T, message string) {
	t.Helper()
	bin := t.TempDir()
	script := fmt.Sprintf("#!/bin/sh\necho %s >&2\nexit 1\n", tmux.QuoteWord(message))
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// Only an answer that the pane is gone ends a session. A query tmux could not
// answer leaves it for the next tick.
func TestFailedPaneQueryKeepsTheSession(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		kept          bool
	}{
		{"no answer", "server exited unexpectedly", true},
		{"no access", "error connecting to /tmp/tmux-0/default (Permission denied)", true},
		{"socket file missing", "error connecting to /tmp/tmux-0/default (No such file or directory)", true},
		{"pane gone", "can't find pane: %1", false},
		{"server gone", "no server running on /tmp/tmux-0/default", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHoldPool(t, true, false)
			h.s.paneState = nil
			fakeTmux(t, tc.message)
			l := h.lease(t, nil)
			h.s.evaluate(l, time.Now())
			after, err := h.st.GetLease(l.ID)
			if kept := err == nil; kept != tc.kept {
				t.Fatalf("lease kept = %v, want %v (%v)", kept, tc.kept, err)
			}
			if tc.kept && (after.Drain != l.Drain || after.DrainAt != l.DrainAt) {
				t.Fatalf("the tick was not skipped: %+v", after)
			}
			if len(h.moves) != 0 {
				t.Fatalf("moves = %v", h.moves)
			}
		})
	}
}

// A takeover whose every start failed leaves a lease under the daemon's pid
// beside a dead pane. Once the user runs something in that pane, the lease
// goes and what they run stays.
func TestRetryLeavesAPaneTheUserTookBack(t *testing.T) {
	path := os.Getenv("PATH")
	h := newHoldPool(t, true, false)
	t.Setenv("PATH", path) // the real tmux, on the test's own server
	if !tmux.Available() {
		t.Skip("tmux unavailable")
	}
	h.s.paneState, h.s.move = nil, nil
	h.s.AiqBin = "/usr/bin/true"
	ws := t.TempDir()
	id, err := tmux.NewSession("aiq-taken-back", ws, "true")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tmux.Kill("aiq-taken-back") })
	for until := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if p, err := tmux.PaneInfo(id); err == nil && p.Dead {
			break
		}
		if time.Now().After(until) {
			t.Fatal("the pane's command did not exit")
		}
	}
	l := h.lease(t, func(l *state.Lease) { l.Pane, l.Workspace, l.Drain = id, ws, state.DrainReady })
	h.st.ReleaseLease(l.ID)
	h.s.readopt(l, time.Now())
	leases, err := h.st.ListLeases()
	if err != nil || len(leases) != 1 {
		t.Fatalf("leases %+v, %v", leases, err)
	}
	if out, err := exec.Command("tmux", "respawn-pane", "-t", id, "exec sleep 60").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	before, err := tmux.PaneInfo(id)
	if err != nil || before.Dead {
		t.Fatalf("%+v, %v", before, err)
	}
	h.s.evaluate(leases[0], time.Now())
	after, err := tmux.PaneInfo(id)
	if err != nil || after.PID != before.PID || after.Dead {
		t.Fatalf("the user's process was replaced: %+v -> %+v, %v", before, after, err)
	}
	if left, _ := h.st.ListLeases(); len(left) != 0 {
		t.Fatalf("the retry lease stays: %+v", left)
	}
	if h.events(t, "runs something else") != 1 {
		t.Fatal("the released retry was not recorded")
	}
}
