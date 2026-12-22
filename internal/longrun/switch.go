package longrun

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"time"

	"github.com/orlenko/aiq/internal/binpath"
	"github.com/orlenko/aiq/internal/herdr"
	"github.com/orlenko/aiq/internal/paths"
	"github.com/orlenko/aiq/internal/selector"
	"github.com/orlenko/aiq/internal/state"
	"github.com/orlenko/aiq/internal/terminal"
	"github.com/orlenko/aiq/internal/tmux"
	"github.com/orlenko/aiq/internal/transcript"
)

// SwitchProvider limits directed handoffs to long-session CLIs with turn hooks.
func SwitchProvider(provider string) bool { return hooksDeliverWrapUp(provider) }

// switchAccount is used at admission and again before prompting and moving.
// Never broaden a session's provider list or borrow a different launcher.
func (s *Supervisor) switchAccount(l state.Lease, now time.Time) (state.Account, error) {
	to := l.SwitchTo
	var none state.Account
	switch {
	case !SwitchProvider(to) || !SwitchProvider(l.Provider):
		return none, errors.New("this switch requires providers with long-session turn hooks")
	case to == l.Provider:
		return none, fmt.Errorf("already running on %s", to)
	case !slices.Contains(fallbackOrder(l, s.Pool.Cfg.Long.Fallback), to):
		return none, fmt.Errorf("%s is outside this session's allowed providers", to)
	case s.tierSkips(l, to):
		return none, fmt.Errorf("%s has no model at this session's tier", to)
	case l.Launcher != "" && s.launcherFor(l, to) == "":
		return none, fmt.Errorf("no %s launcher in the session's fallback chain", to)
	}
	bin, err := binpath.Resolve(to, s.Pool.Cfg.Provider(to).Binary, paths.ShimsDir(), nil)
	if err == nil {
		_, err = exec.LookPath(bin)
	}
	if err != nil {
		return none, fmt.Errorf("%s executable unavailable", to)
	}
	// The destination is explicit, including when configured as last resort.
	// Still require headroom and respect paid-usage eligibility.
	floor := s.Pool.Cfg.Long.DrainPct
	acc, err := s.successorWhere(l, now, func(r selector.Ranked, rem float64) bool {
		return rem > floor || r.Rung == selector.RungExtra
	})
	if err != nil {
		return none, fmt.Errorf("no eligible %s account with enough quota", to)
	}
	return acc, nil
}

// RequestSwitch leaves the original fallback list intact. The target belongs
// to this lease only. Retire the old note only after the guarded write wins.
func (s *Supervisor) RequestSwitch(l state.Lease, to string, now time.Time) error {
	l.SwitchTo = to
	if _, err := s.switchAccount(l, now); err != nil {
		return err
	}
	if !terminal.Owns(l.Pane, l.PID) {
		return errors.New("long session terminal changed or unavailable")
	}
	note, err := PrepareNoteRetirement(l.Workspace)
	if err != nil {
		return errors.New("could not prepare the previous handoff note")
	}
	defer note.Close()
	target := state.LeaseTarget{ID: l.ID, StartedAt: l.StartedAt, PID: l.PID, Hostname: l.Hostname, AccountID: l.AccountID, Mode: l.Mode, Workspace: l.Workspace, Pane: l.Pane}
	matched, err := s.Pool.St.RequestSwitchTarget(target, to, now, func() error {
		_, err := note.Retire(now)
		return err
	})
	if err != nil {
		return fmt.Errorf("could not record the switch: %w", err)
	}
	if !matched {
		return errors.New("session changed or a move is already pending; see aiq long list")
	}
	s.Pool.St.LogEvent(l.Provider, l.AccountID, "long", fmt.Sprintf("lease %d: switch to %s requested by user", l.ID, to), now)
	return nil
}

// SwitchInstruction is delivered by the hook, never pasted into a terminal.
// Only a fixed cue is needed to start a turn in an already idle CLI.
func SwitchInstruction(l state.Lease) string {
	return fmt.Sprintf(transcript.AiqSwitchStart+"%s. Write a handoff note now to %s (create the directory if needed). Include the task, constraints, work completed, files changed, checks run, open issues and next steps. Omit credentials, tokens and private details. Another provider will read the note. "+transcript.AiqSwitchEnd, l.SwitchTo, HandoffPath(l.Workspace))
}

func (s *Supervisor) cancelSwitch(l state.Lease, now time.Time, reason string) {
	if ok, err := s.Pool.St.AdvanceSwitch(l, state.DrainNone, now); err == nil && ok {
		s.Pool.St.LogEvent(l.Provider, l.AccountID, "long", fmt.Sprintf("lease %d: switch cancelled: %s", l.ID, reason), now)
	}
}

// A failed tmux start can leave a dead pane re-adopted under the daemon's
// PID. Never use that placeholder as permission to replace a live child.
func retryingSwitch(l state.Lease) bool {
	if l.Drain != state.DrainWaiting || l.PID != os.Getpid() || l.TakeoverOf == 0 || herdr.IsRef(l.Pane) {
		return false
	}
	p, err := tmux.PaneInfo(l.Pane)
	return err == nil && p.ID == l.Pane && p.Dead
}

func (s *Supervisor) evaluateSwitch(l state.Lease, now time.Time) {
	if l.InTurn() {
		return
	}
	switch l.Drain {
	case state.DrainSwitch, state.DrainSwitchReady, state.DrainReady, state.DrainWaiting:
	case state.DrainRequested:
		// The wake-up was sent. Never submit it twice, including on restart.
		if now.Unix()-l.DrainAt > 120 {
			s.cancelSwitch(l, now, "no prompt hook acknowledged the switch")
		}
		return
	default:
		// Stop hooks own the writing phase, even when the source is blocked.
		return
	}
	acc, err := s.switchAccount(l, now)
	if err != nil {
		if retryingSwitch(l) {
			return
		}
		s.cancelSwitch(l, now, err.Error())
		return
	}
	if l.Drain != state.DrainSwitch {
		s.takeoverTo(l, acc, now)
		return
	}
	if silentLauncher(l) {
		return
	}
	if now.Unix()-l.DrainAt < s.Pool.Cfg.Long.IdleGraceSeconds {
		return
	}
	ok, err := s.Pool.St.AdvanceSwitch(l, state.DrainRequested, now)
	if err != nil || !ok {
		return
	}
	l.Drain, l.DrainAt = state.DrainRequested, now.Unix()
	if _, ok := s.unchanged(l); !ok {
		return
	}
	s.promptResult(l, now, terminal.PromptHandoff(l.Pane, l.PID))
}

func (s *Supervisor) promptResult(l state.Lease, now time.Time, err error) {
	switch {
	case err == nil, errors.Is(err, herdr.ErrSendUnconfirmed):
		// The hook can run after the terminal RPC times out. Keep the
		// claim until the hook or the acknowledgement deadline wins.
	case errors.Is(err, tmux.ErrPromptBusy):
		// No Enter. A later stop hook or a fresh empty composer can
		// still service the request. Never undo a concurrent hook.
		s.Pool.St.AdvanceSwitch(l, state.DrainSwitch, now)
	default:
		s.cancelSwitch(l, now, "terminal could not accept the handoff prompt")
	}
}
