//go:build darwin || linux

package terminal

import (
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/orlenko/aiq/internal/tmux"
)

// newPane starts command in a session of its own on the test's tmux server.
func newPane(t *testing.T, command string) tmux.Pane {
	t.Helper()
	if !tmux.Available() {
		t.Skip("tmux unavailable")
	}
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_PANE", "")
	name := "aiq-" + strings.ToLower(strings.ReplaceAll(t.Name(), "/", "-"))
	id, err := tmux.NewSession(name, t.TempDir(), command)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tmux.Kill(name) })
	return pane(t, id)
}

func pane(t *testing.T, id string) tmux.Pane {
	t.Helper()
	p, err := tmux.PaneInfo(id)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func waitDead(t *testing.T, id string) {
	t.Helper()
	for until := time.Now().Add(5 * time.Second); !pane(t, id).Dead; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(until) {
			t.Fatal("the pane's command did not exit")
		}
	}
}

// A successor starts only where the session it replaces was: in its own pane,
// still running or already dead, and never over what the user runs there now.
func TestRespawnKeepsAnotherProcess(t *testing.T) {
	successor := []string{"sleep", "61"}
	t.Run("another process", func(t *testing.T) {
		p := newPane(t, "sleep 60")
		if err := Respawn(p.ID, p.PID+1, "/", successor); err == nil {
			t.Error("respawned over a process that is not the session's")
		}
		if after := pane(t, p.ID); after.PID != p.PID || after.Dead {
			t.Fatalf("the user's process was replaced: %+v -> %+v", p, after)
		}
	})
	t.Run("the session itself", func(t *testing.T) {
		p := newPane(t, "sleep 60")
		if err := Respawn(p.ID, p.PID, "/", successor); err != nil {
			t.Fatal(err)
		}
		if after := pane(t, p.ID); after.PID == p.PID || after.Dead {
			t.Fatalf("no successor: %+v -> %+v", p, after)
		}
	})
	t.Run("a dead pane", func(t *testing.T) {
		p := newPane(t, "true")
		waitDead(t, p.ID)
		if err := Respawn(p.ID, p.PID+1, "/", successor); err != nil {
			t.Fatal(err)
		}
		if pane(t, p.ID).Dead {
			t.Fatal("no successor in the dead pane")
		}
	})
	t.Run("no pane", func(t *testing.T) {
		p := newPane(t, "sleep 60")
		if out, err := exec.Command("tmux", "kill-pane", "-t", p.ID).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		if err := Respawn(p.ID, p.PID, "/", successor); err == nil {
			t.Fatal("respawned in a pane that is gone")
		}
	})
}
