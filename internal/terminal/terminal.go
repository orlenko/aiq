// Package terminal is the small lifecycle seam shared by aiq's tmux and
// native Herdr long sessions. Provider routing remains in the existing runner.
package terminal

import (
	"context"
	"errors"
	"fmt"

	"github.com/orlenko/aiq/internal/herdr"
	"github.com/orlenko/aiq/internal/tmux"
	"github.com/orlenko/aiq/internal/transcript"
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

func Respawn(ref string, pid int, dir string, args []string) error {
	if herdr.IsRef(ref) {
		return herdr.Replace(ref, pid, dir, args)
	}
	return tmux.Respawn(ref, dir, tmux.Quote(args))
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

// PromptHandoff submits no path, account, model, or user-controlled text.
// The turn hook provides the actual instructions against the current lease.
func PromptHandoff(ref string, pid int) error {
	const cue = transcript.AiqSwitchCue
	if herdr.IsRef(ref) {
		return herdr.SendIdle(ref, pid, cue)
	}
	if !Owns(ref, pid) {
		return errors.New("tmux child changed")
	}
	return tmux.SendPrompt(ref, pid, cue)
}
