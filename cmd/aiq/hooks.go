package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/orlenko/aiq/internal/herdr"
	"github.com/orlenko/aiq/internal/longrun"
	"github.com/orlenko/aiq/internal/paths"
	"github.com/orlenko/aiq/internal/state"
	"github.com/orlenko/aiq/internal/terminal"
	"github.com/orlenko/aiq/internal/transcript"
)

// Hooks attached to long sessions. They must never break the session:
// every path exits 0, and a hook that has nothing to say prints nothing.
//
//	aiq claude-hook sessionstart|userpromptsubmit|stop
//	aiq codex-hook  sessionstart|userpromptsubmit|stop
//	aiq agy-hook    userpromptsubmit|stop
//
// Every CLI pipes a JSON payload on stdin. Claude and Codex accept the same
// output shapes: {"decision":"block","reason":…} on Stop makes the agent
// continue with the reason as its instruction; hookSpecificOutput.
// additionalContext on UserPromptSubmit injects context alongside the
// user's prompt. Antigravity's hooks are global (its CLI has no per-launch
// hook flag), fire on every model invocation rather than on the prompt, use
// camelCase fields, and take {"decision":"continue","reason":…} on Stop and
// {"injectSteps":[{"ephemeralMessage":…}]} before an invocation.
func cmdHook(provider string, args []string) {
	defer func() { recover() }()
	if len(args) == 0 {
		return
	}
	event := args[0]
	leaseID, _ := strconv.ParseInt(os.Getenv("AIQ_LEASE"), 10, 64)
	if os.Getenv("AIQ_LONG") != "1" || leaseID == 0 {
		return
	}
	input, _ := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	if provider == "codex" {
		if p := parseHookPayload(input); p.TranscriptPath != "" {
			if known, interactive := transcript.CodexInteractive(p.TranscriptPath); known && !interactive {
				return
			}
		}
	}
	if ref := terminal.Current(); herdr.IsRef(ref) {
		generation, _ := strconv.ParseUint(os.Getenv("AIQ_TERMINAL_GENERATION"), 10, 64)
		pid, _ := strconv.Atoi(os.Getenv("AIQ_TERMINAL_PID"))
		out, err := herdr.ReportHook(ref, generation, pid, herdr.Hook{Provider: provider, Event: event, Payload: input, LeaseID: leaseID})
		if err == nil {
			os.Stdout.Write(out)
		}
		return
	}
	processHook(provider, event, input, leaseID, terminal.Current(), 0, 0, os.Stdout)
}

type hookPayload struct {
	SessionID      string `json:"session_id"`
	TranscriptPath string `json:"transcript_path"`
	StopHookActive bool   `json:"stop_hook_active"`
	ConversationID string `json:"conversationId"`
	Transcript     string `json:"transcriptPath"`
}

func parseHookPayload(input []byte) hookPayload {
	var p hookPayload
	json.Unmarshal(input, &p)
	if p.SessionID == "" {
		p.SessionID = p.ConversationID
	}
	if p.TranscriptPath == "" {
		p.TranscriptPath = p.Transcript
	}
	return p
}

// Native callbacks execute inside the runner's serialized generation boundary;
// guarded SQL also excludes external pruning and numeric lease-id reuse.
func processHook(provider, event string, input []byte, leaseID int64, pane string, wantPID int, launchID int64, output io.Writer) {
	payload := parseHookPayload(input)

	open := state.Open
	if wantPID > 0 {
		open = state.OpenHook
	}
	st, err := open(paths.StateDB())
	if err != nil {
		return
	}
	defer st.Close()
	l, err := st.GetLease(leaseID)
	// Lease ids are reused once a lease is gone, so the id this session
	// carries may name a worker or another pane's session, and a session
	// re-adopted while another held its id runs under a new one. The pane
	// says which lease is this session's.
	if pane != "" && (err != nil || l.Mode != state.ModeLong || (l.Pane != "" && l.Pane != pane) || (wantPID > 0 && l.PID != wantPID)) {
		l, err = st.LongLeaseByPane(pane)
	}
	if err != nil || l.Mode != state.ModeLong {
		return
	}
	if wantPID > 0 {
		if l.PID != wantPID || l.Pane != pane {
			return
		}
		st = st.ForLease(l, launchID)
	}
	if l.Provider != "" && l.Provider != provider {
		return // a hook of one CLI inherited a lease of another (nested launch)
	}
	if provider == "codex" {
		// In-process subagents (spawn_agent, Guardian review) share the long
		// session's hook config and environment; their rollouts are not the
		// lease's session.
		if payload.TranscriptPath != "" {
			known, interactive := transcript.CodexInteractive(payload.TranscriptPath)
			if known && !interactive {
				return
			}
			if !known && l.SessionID != "" && payload.SessionID != "" && payload.SessionID != l.SessionID {
				return
			}
		} else if l.SessionID != "" && payload.SessionID != "" && payload.SessionID != l.SessionID {
			return
		}
	}
	now := time.Now()
	if payload.SessionID != "" && payload.SessionID != l.SessionID {
		st.SetLeaseSession(l.ID, payload.SessionID)
	} else if payload.SessionID != "" {
		// A resumed takeover reports the id it already had: that session, and
		// not a later /clear, is the one that continues the predecessor.
		st.SettleLeasePredecessor(l.ID)
	}
	if payload.TranscriptPath != "" && payload.TranscriptPath != l.Transcript {
		st.SetLeaseTranscript(l.ID, payload.TranscriptPath)
	}

	switch event {
	case "sessionstart":
		return
	case "userpromptsubmit":
		// Antigravity fires this before every model call of a turn; the
		// first one starts the turn and the rest keep it going.
		if provider != "agy" || !l.InTurn() {
			if err := st.MarkTurn(l.ID, true, now); err != nil {
				return
			}
			l.TurnStartedAt = now.Unix()
			l.TurnEndedAt = 0
		}
		if l.Drain == state.DrainRequested {
			instruction := beginWrapUp(st, l, now)
			if instruction == "" {
				return
			}
			st.LogEvent(provider, l.AccountID, "long", fmt.Sprintf("lease %d: wrap-up injected at prompt", l.ID), now)
			var out map[string]any
			if provider == "agy" {
				out = map[string]any{"injectSteps": []map[string]any{{"ephemeralMessage": instruction}}}
			} else {
				out = map[string]any{"hookSpecificOutput": map[string]any{
					"hookEventName":     "UserPromptSubmit",
					"additionalContext": instruction,
				}}
			}
			json.NewEncoder(output).Encode(out)
		}
	case "stop":
		// A switch that continues this turn to write the note must stay
		// busy. Publishing an idle lease first could also wake the daemon.
		continuing := l.SwitchTo != "" && !payload.StopHookActive &&
			(l.Drain == state.DrainSwitch || l.Drain == state.DrainRequested)
		if !continuing {
			if err := st.MarkTurn(l.ID, false, now); err != nil {
				return
			}
			l.TurnEndedAt = now.Unix()
		}
		switch l.Drain {
		case state.DrainRequested, state.DrainSwitch:
			if payload.StopHookActive {
				// Already continuing because of a stop hook; do not stack.
				return
			}
			instruction := beginWrapUp(st, l, now)
			if instruction == "" {
				if continuing {
					st.ForLease(l, 0).MarkTurn(l.ID, false, now)
				}
				return
			}
			st.LogEvent(provider, l.AccountID, "long", fmt.Sprintf("lease %d: wrap-up injected at turn end", l.ID), now)
			decision := "block"
			if provider == "agy" {
				decision = "continue"
			}
			out := map[string]any{"decision": decision, "reason": instruction}
			json.NewEncoder(output).Encode(out)
		case state.DrainSwitchWriting:
			st.AdvanceSwitch(l, state.DrainSwitchReady, now)
		case state.DrainDraining:
			st.SetLeaseDrain(l.ID, state.DrainReady, now)
			st.LogEvent(provider, l.AccountID, "long", fmt.Sprintf("lease %d: wrap-up finished, ready for takeover", l.ID), now)
		}
	}
}

func beginWrapUp(st *state.Store, l state.Lease, now time.Time) string {
	if l.SwitchTo != "" {
		if !longrun.SwitchProvider(l.SwitchTo) {
			return ""
		}
		if ok, err := st.AdvanceSwitch(l, state.DrainSwitchWriting, now); err != nil || !ok {
			return ""
		}
		return longrun.SwitchInstruction(l)
	}
	remaining, until := currentHeadroom(st, l)
	st.SetLeaseDrain(l.ID, state.DrainDraining, now)
	return longrun.DrainInstruction(l.Workspace, remaining, until)
}

// currentHeadroom reads the tightest binding window for the hook's message.
func currentHeadroom(st *state.Store, l state.Lease) (float64, string) {
	ws, _ := st.ListWindows(l.AccountID)
	remaining := 100.0
	until := ""
	now := time.Now().Unix()
	for _, w := range ws {
		if w.Scope != "" || w.UsedPct < 0 || (w.Kind != state.KindShort && w.Kind != state.KindWeekly) || (w.ResetsAt > 0 && w.ResetsAt <= now) {
			continue
		}
		if rem := 100 - w.UsedPct; rem < remaining {
			remaining = rem
			if w.ResetsAt > 0 {
				until = ", resets " + time.Unix(w.ResetsAt, 0).Local().Format("15:04")
			}
		}
	}
	return remaining, until
}

func nativeHook(pid int, _ uint64, h herdr.Hook) []byte {
	var output bytes.Buffer
	processHook(h.Provider, h.Event, h.Payload, h.LeaseID, h.Ref, pid, h.LaunchID, &output)
	return output.Bytes()
}
