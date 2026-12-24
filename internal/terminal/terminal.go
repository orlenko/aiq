// Package terminal is the small lifecycle seam shared by aiq's tmux and
// native Herdr long sessions. Provider routing remains in the existing runner.
package terminal

import (
	"context"
	"errors"
	"fmt"

	"github.com/orlenko/aiq/internal/herdr"
	"github.com/orlenko/aiq/internal/tmux"
)

func Current() string { return herdr.Current() }

// State preserves unknown/query failure as an error. It is never evidence
// that a live session disappeared and can safely be replaced.
func State(ref string) (exists, running bool, err error) {
	if !herdr.IsRef(ref) {
		return tmux.PaneState(ref)
	}
	r, err := herdr.Info(ref)
	if errors.Is(err, herdr.ErrEnded) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if r.State == "lost" || r.State == "stopping" {
		return true, false, fmt.Errorf("Herdr session is %s; explicit recovery is required", r.State)
	}
	return true, r.PID > 0, nil
}

func Info(ref string) (tmux.Pane, error) {
	if !herdr.IsRef(ref) {
		return tmux.PaneInfo(ref)
	}
	r, err := herdr.Info(ref)
	if err != nil {
		return tmux.Pane{}, err
	}
	return tmux.Pane{ID: r.Target(), Session: r.Session, PID: r.PID, Dead: r.State == "ended", StartCommand: "native Herdr agent"}, nil
}

// Respawn replaces the session that runs in ref as pid.
func Respawn(ref string, pid int, dir string, args []string) error {
	if herdr.IsRef(ref) {
		return herdr.Replace(ref, pid, dir, args)
	}
	if exists, err := Endable(ref, pid); err != nil {
		return err
	} else if !exists {
		return fmt.Errorf("pane %s is gone", ref)
	}
	return tmux.Respawn(ref, dir, tmux.Quote(args))
}

// Endable says whether a tmux pane is there to end. It refuses one that runs
// something other than the session that ran there as pid: the user may have
// started their own command in it since, and tmux ends whatever is in a pane.
// A dead pane holds nothing.
func Endable(ref string, pid int) (exists bool, err error) {
	exists, running, err := tmux.PaneState(ref)
	if err != nil || !running {
		return exists, err
	}
	p, err := tmux.PaneInfo(ref)
	if err != nil {
		return true, err
	}
	if !p.Dead && p.PID != pid {
		return true, fmt.Errorf("pane %s runs something else now (pid %d, not the session's %d); left alone", ref, p.PID, pid)
	}
	return true, nil
}

func Diagnostic(ref string) string {
	if !herdr.IsRef(ref) {
		return tmux.PaneDiag(ref) + " | screen: " + tmux.Tail(ref, 6)
	}
	r, err := herdr.Info(ref)
	if err != nil {
		return "Herdr state unavailable"
	}
	return fmt.Sprintf("Herdr %s, generation %d, pid %d", r.State, r.Generation, r.PID)
}

// Owns checks the child, including the generation for a native terminal.
func Owns(ref string, pid int) bool {
	if ref == "" || pid <= 0 {
		return false
	}
	if herdr.IsRef(ref) {
		r, err := herdr.Info(ref)
		return err == nil && r.Target() == ref && r.PID == pid && r.State == "running"
	}
	return Observe(context.Background(), ObservationTarget{Ref: ref, PID: pid}) == Running
}
