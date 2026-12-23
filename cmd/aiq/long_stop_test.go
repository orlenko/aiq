//go:build darwin || linux

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/orlenko/aiq/internal/config"
	"github.com/orlenko/aiq/internal/longrun"
	"github.com/orlenko/aiq/internal/paths"
	"github.com/orlenko/aiq/internal/pool"
	"github.com/orlenko/aiq/internal/state"
	"github.com/orlenko/aiq/internal/tmux"
)

// Stopping a long session ends its own pane. A pane the user split off beside
// it stays. A pane that runs something else now is refused and nothing changes.
func TestLongStopEndsOnlyItsPane(t *testing.T) {
	if !tmux.Available() {
		t.Skip("tmux unavailable")
	}
	for _, tc := range []struct {
		name         string
		split, taken bool
	}{{name: "alone"}, {name: "beside a user pane", split: true}, {name: "pane taken over", split: true, taken: true}} {
		t.Run(tc.name, func(t *testing.T) {
			clearLongContext(t)
			t.Setenv("AIQ_DATA_DIR", t.TempDir())
			t.Setenv("AIQ_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
			ws := t.TempDir()
			name := longrun.SessionName(config.Default().Long.TmuxPrefix, ws)
			agent, err := tmux.NewSession(name, ws, "sleep 60")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { tmux.Kill(name) })
			user := ""
			if tc.split {
				out, err := exec.Command("tmux", "split-window", "-d", "-P", "-F", "#{pane_id}", "-t", agent, "sleep 60").CombinedOutput()
				if err != nil {
					t.Fatalf("split user pane: %v %s", err, out)
				}
				user = strings.TrimSpace(string(out))
			}
			p, err := tmux.PaneInfo(agent)
			if err != nil {
				t.Fatal(err)
			}
			pid := p.PID
			if tc.taken {
				pid = os.Getpid() // alive, and not what the pane runs
			}
			st, err := state.Open(paths.StateDB())
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			if err := st.AddAccount(state.Account{ID: "claude/acct-a", Provider: "claude", Name: "acct-a", Enabled: true, Native: true}); err != nil {
				t.Fatal(err)
			}
			id, err := st.AddLease(state.Lease{AccountID: "claude/acct-a", Provider: "claude", Mode: state.ModeLong, Hostname: pool.Hostname(),
				Workspace: ws, Pane: agent, PID: pid, StartedAt: time.Now().Unix()})
			if err != nil {
				t.Fatal(err)
			}
			err = cmdLong([]string{"stop", strconv.FormatInt(id, 10)})
			if (err != nil) != tc.taken {
				t.Fatalf("stop: %v", err)
			}
			if _, err := st.GetLease(id); (err == nil) != tc.taken {
				t.Errorf("lease after stop: %v", err)
			}
			if exists, _, err := tmux.PaneState(agent); err != nil || exists != tc.taken {
				t.Errorf("session pane exists = %v, %v; want %v", exists, err, tc.taken)
			}
			if user != "" {
				if exists, running, err := tmux.PaneState(user); err != nil || !exists || !running {
					t.Fatalf("the user's pane was ended: %v %v %v", exists, running, err)
				}
			}
		})
	}
}
