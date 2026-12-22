package main

import (
	"fmt"
	"time"

	"github.com/orlenko/aiq/internal/herdr"
	"github.com/orlenko/aiq/internal/longrun"
	"github.com/orlenko/aiq/internal/pool"
	"github.com/orlenko/aiq/internal/proc"
	"github.com/orlenko/aiq/internal/state"
)

func cmdSwitch(args []string) error {
	if len(args) != 2 || !longrun.SwitchProvider(args[1]) {
		return fmt.Errorf("usage: aiq switch <.|lease-id> claude|codex|agy")
	}
	a, err := openApp()
	if err != nil {
		return err
	}
	defer a.close()
	l, err := a.longFind(args[0])
	if err != nil {
		return err
	}
	if l.Hostname != pool.Hostname() || l.Depth != 0 || l.Pane == "" || l.PID <= 0 || !proc.Alive(l.PID) {
		return fmt.Errorf("lease %d is not a live primary long session on this machine", l.ID)
	}
	if l.Drain != state.DrainNone || l.SwitchTo != "" {
		return fmt.Errorf("lease %d already has a move pending; see aiq long list", l.ID)
	}
	s := longrun.Supervisor{Pool: a.pool}
	if err := s.RequestSwitch(l, args[1], time.Now()); err != nil {
		return err
	}
	fmt.Printf("lease %d (%q): switch from %s to %s requested. The new session will receive a handoff note in the same terminal. Check aiq long list for progress.\n", l.ID, l.Workspace, l.Provider, args[1])
	if !herdr.IsRef(l.Pane) && !l.InTurn() {
		fmt.Println("This tmux session is idle. Send your next message there to trigger the handoff at the end of that turn.")
	}
	return nil
}
