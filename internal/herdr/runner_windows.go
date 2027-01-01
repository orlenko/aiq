//go:build windows

package herdr

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/term"

	"github.com/orlenko/aiq/internal/proc"
)

// The Windows runner does what runner_unix.go does, with what Windows has in place of a
// process group, a controlling terminal and signals:
//
//   - The child runs in a job object, which stands for its process group. The job ends
//     every process in it when the runner's handle closes, so a child never outlives its
//     runner, however the runner ends.
//   - The runner and the child share the Herdr terminal's console. Ctrl+C reaches every
//     process on a console; the runner ignores it and leaves it to the child, as the
//     runner of a foreground Unix process never sees it.
//   - Windows has no stop a console program can answer, so a child is ended at once
//     (TerminateJobObject). A takeover and a stop both come at a turn's end, when the
//     provider has written its transcript. The runner then puts the console back itself.

// Options starts in a verified, existing core terminal. Ready releases the
// caller's workspace startup lock after ownership and the first PID are saved.
type Options struct {
	Core                    Core
	Workspace, Session, Dir string
	Args                    []string
	Ready                   func()
	Hook                    func(pid int, generation uint64, h Hook) []byte
}

type incoming struct {
	method string
	q      request
	reply  chan response
}

type session struct {
	r       Record
	options Options
	cmd     *exec.Cmd
	// job holds the child and everything it started. process is the child itself: while
	// it is open the child's PID is not given to another process.
	job, process windows.Handle
	exited       chan error
	reaped       bool
	forced       bool
	in, out      windows.Handle
	inMode       uint32
	outMode      uint32
	haveOut      bool
	stopping     atomic.Bool
	pid          atomic.Int64
	generation   atomic.Uint64
}

// consoleReset undoes what a provider's screen may have left on when it was ended at
// once: the alternate screen, a hidden cursor, mouse and focus reports, bracketed paste,
// the extended keyboard modes and colours.
const consoleReset = "\x1b[?1049l\x1b[?25h\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1006l\x1b[?1004l\x1b[?2004l\x1b[<u\x1b[>4;0m\x1b[0m"

// Run keeps the console while the provider child changes. A normal exit is final; it is
// never a reason to start fresh.
func Run(o Options) (int, error) {
	if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
		return 1, errors.New("native Herdr startup needs terminal stdin and stdout")
	}
	if err := o.Core.verify(); err != nil {
		return 1, err
	}
	ref, err := newRef(o.Workspace)
	if err != nil {
		return 1, err
	}
	dir, err := newControlDir()
	if err != nil {
		return 1, err
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "control")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return 1, errors.New("cannot open the native Herdr control endpoint")
	}
	defer listener.Close()
	s := &session{options: o, in: windows.Handle(os.Stdin.Fd()), out: windows.Handle(os.Stdout.Fd()),
		r: Record{Ref: ref, Workspace: o.Workspace, Session: o.Session, Socket: socket, RunnerPID: os.Getpid(), State: "starting", Core: o.Core}}
	if err := windows.GetConsoleMode(s.in, &s.inMode); err != nil {
		return 1, err
	}
	s.haveOut = windows.GetConsoleMode(s.out, &s.outMode) == nil
	signal.Ignore(os.Interrupt)
	defer signal.Reset(os.Interrupt)
	defer s.restore()
	if err := save(s.r); err != nil {
		return 1, err
	}
	done := make(chan struct{})
	defer close(done)
	requests := make(chan incoming, 8)
	go s.serve(listener, requests, done)
	// Closing the console, logging off and shutting down arrive as SIGTERM.
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGTERM)
	defer signal.Stop(signals)
	wakeStop := make(chan struct{}, 1)
	go func() {
		select {
		case <-signals:
			s.stopping.Store(true)
			wakeStop <- struct{}{}
		case <-done:
		}
	}()
	finish := func() {
		s.r.State = "ended"
		s.r.PID = 0
		s.pid.Store(0)
		if err := save(s.r); err != nil {
			fmt.Fprintln(os.Stderr, "aiq: could not record ended Herdr session; ownership remains uncertain")
		}
	}
	if err := s.start(o.Dir, o.Args); err != nil {
		if s.cmd == nil || s.reaped {
			finish()
		}
		return 1, err
	}
	if o.Ready != nil {
		o.Ready()
	}
	for {
		if s.stopping.Load() {
			_, err := s.stopChild()
			if err != nil {
				s.r.State = "lost"
				fmt.Fprintln(os.Stderr, "aiq: native Herdr exit observation failed:", err)
				save(s.r)
				return 1, err
			}
			finish()
			return 0, nil
		}
		select {
		case <-wakeStop:
			continue
		case err := <-s.exited:
			if err != nil {
				s.r.State = "lost"
				save(s.r)
				s.exited = nil
				continue
			}
			code, err := s.stopChild()
			if err != nil {
				s.r.State = "lost"
				fmt.Fprintln(os.Stderr, "aiq: native Herdr cleanup failed:", err)
				save(s.r)
				s.exited = nil
				continue
			}
			finish()
			return code, nil
		case in := <-requests:
			out := response{Record: s.r}
			q := in.q
			if q.Ref != s.r.Ref {
				out.Error = "Herdr runner identity mismatch"
				in.reply <- out
				continue
			}
			if in.method != "info" && (q.PID != s.r.PID || q.Generation != s.r.Generation) {
				out.Error = ErrGenerationChanged.Error()
				in.reply <- out
				continue
			}
			switch in.method {
			case "info":
			case "register":
				if q.LeaseID <= 0 || q.LaunchID <= 0 || len(q.Fallback) > 100 || s.r.State != "starting" {
					out.Error = "invalid Herdr registration"
					break
				}
				s.r.LeaseID, s.r.LaunchID, s.r.Fallback, s.r.State = q.LeaseID, q.LaunchID, q.Fallback, "running"
				if err := save(s.r); err != nil {
					out.Error = "Herdr registration could not be recorded"
				} else {
					s.status("idle", "")
					// Best effort: without its witness label the child is simply
					// not offered as a native go-to target.
					_ = s.r.Core.labelTarget(s.r.Ref, s.r.Generation)
				}
			case "hook":
				if q.Hook == nil || s.r.State != "running" || s.options.Hook == nil {
					out.Error = "Herdr child has not registered"
					break
				}
				h := *q.Hook
				h.LaunchID = s.r.LaunchID
				h.Ref = s.r.Target()
				out.Output = s.options.Hook(s.r.PID, s.r.Generation, h)
				state := ""
				switch q.Hook.Event {
				case "sessionstart", "stop":
					state = "idle"
				case "userpromptsubmit":
					state = "working"
				}
				if q.Hook.Event == "stop" && len(out.Output) > 0 {
					state = "working"
				}
				if state != "" {
					s.status(state, q.Hook.Provider)
				}
			case "label":
				s.r.Label = cleanLabel(q.Label)
				if err := save(s.r); err != nil {
					out.Error = "Herdr label could not be recorded"
				}
				// Labels are presentation only; permission-sensitive lifecycle
				// status still comes from the provider and turn hooks.
				if err := s.r.Core.call("terminal.label", map[string]any{"terminal": s.r.Core.Terminal, "labels": map[string]string{"aiq.status": s.r.Label}}, nil); err != nil {
					out.Error = err.Error()
				}
			case "replace":
				if s.r.State != "running" {
					out.Error = "Herdr child is not running; explicit resume is required"
					break
				}
				if err := s.validCommand(q.Dir, q.Args); err != nil {
					out.Error = err.Error()
					break
				}
				// A queued request cannot revive a child whose ordinary exit
				// already happened, even if the wait observer has not run yet.
				live, err := s.replacementLive()
				if err != nil {
					s.r.State = "lost"
					save(s.r)
					out.Error = err.Error()
					break
				}
				if !live {
					code, err := s.stopChild()
					if err != nil {
						s.r.State = "lost"
						save(s.r)
						out.Error = err.Error()
						break
					}
					finish()
					out.Record, out.Error = s.r, ErrEnded.Error()
					in.reply <- out
					return code, nil
				}
				s.r.State = "replacing"
				s.r.PreviousPID = s.r.PID
				if err := save(s.r); err != nil {
					out.Error = "cannot record Herdr replacement"
					break
				}
				if _, err := s.stopChild(); err != nil {
					s.r.State = "lost"
					save(s.r)
					out.Error = err.Error()
					break
				}
				if s.stopping.Load() {
					finish()
					out.Record = s.r
					in.reply <- out
					return 0, nil
				}
				if err := s.start(q.Dir, q.Args); err != nil {
					out.Error = err.Error()
					out.Record = s.r
					in.reply <- out
					if s.cmd == nil || s.reaped {
						finish()
					}
					fmt.Fprintln(os.Stderr, "aiq: native Herdr successor could not start; resume explicitly")
					return 1, err
				}
			case "stop":
				s.stopping.Store(true)
				if _, err := s.stopChild(); err != nil {
					s.r.State = "lost"
					save(s.r)
					out.Error = err.Error()
					break
				}
				finish()
				out.Record = s.r
				in.reply <- out
				return 0, nil
			default:
				out.Error = "unknown Herdr control operation"
			}
			out.Record = s.r
			in.reply <- out
		}
	}
}

// newControlDir makes the folder that holds this runner's control socket, beside the
// ownership records, and removes the folders dead runners left. A Unix socket's path is
// short on Windows, so a data folder with a long path gives way to the temporary folder.
func newControlDir() (string, error) {
	base := directory()
	if len(base) > 80 {
		base = filepath.Join(os.TempDir(), "aiq-herdr")
	}
	if left, _ := filepath.Glob(filepath.Join(base, "c-*")); len(left) > 0 {
		for _, d := range left {
			fi, err := os.Stat(d)
			if err != nil || !fi.IsDir() || time.Since(fi.ModTime()) < time.Minute {
				continue
			}
			if c, err := dial(filepath.Join(d, "control"), 200*time.Millisecond); err == nil {
				c.Close()
				continue
			}
			os.RemoveAll(d)
		}
	}
	return controlDir(base)
}

// validCommand admits a successor only as the program the runner started with. Windows
// names a file without regard to case (aiq.exe, found on PATH, may read aiq.EXE), so the
// two paths are compared that way, and start runs the runner's own spelling.
func (s *session) validCommand(dir string, args []string) error {
	if !filepath.IsAbs(dir) || len(args) == 0 || len(args) > 4096 || !filepath.IsAbs(args[0]) ||
		!strings.EqualFold(filepath.Clean(args[0]), filepath.Clean(s.options.Args[0])) {
		return errors.New("invalid Herdr successor command")
	}
	for _, a := range args {
		if strings.ContainsRune(a, 0) {
			return errors.New("invalid Herdr successor argument")
		}
	}
	return nil
}

// jobAccounting is JOBOBJECT_BASIC_ACCOUNTING_INFORMATION.
type jobAccounting struct {
	TotalUserTime             int64
	TotalKernelTime           int64
	ThisPeriodTotalUserTime   int64
	ThisPeriodTotalKernelTime int64
	TotalPageFaultCount       uint32
	TotalProcesses            uint32
	ActiveProcesses           uint32
	TotalTerminatedProcesses  uint32
}

const jobObjectBasicAccountingInformation = 1

// newJob creates the job object that holds one child. Its processes end when the runner's
// handle closes. It allows breakaway, as the job a routed launch runs in does, so a
// program that asks to outlive its parent still can.
func newJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

// jobActive says some process in job is still running.
func jobActive(job windows.Handle) (bool, error) {
	var info jobAccounting
	if err := windows.QueryInformationJobObject(job, jobObjectBasicAccountingInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil); err != nil {
		return false, errors.New("cannot establish Herdr child group cleanup")
	}
	return info.ActiveProcesses > 0, nil
}

func (s *session) start(dir string, args []string) error {
	if err := s.validCommand(dir, args); err != nil {
		return err
	}
	s.r.Generation++
	s.r.PID = 0
	s.r.LeaseID = 0
	s.r.LaunchID = 0
	s.r.Fallback = ""
	s.r.Label = ""
	s.r.State = "starting"
	s.pid.Store(0)
	s.generation.Store(s.r.Generation)
	if err := save(s.r); err != nil {
		return errors.New("cannot record Herdr startup")
	}
	job, err := newJob()
	if err != nil {
		return errors.New("could not start native Herdr agent process")
	}
	cmd := exec.Command(s.options.Args[0], args[1:]...)
	cmd.Dir = dir
	cmd.Env = ChildEnv(os.Environ(), s.r.Ref, s.r.Generation)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		windows.CloseHandle(job)
		return errors.New("could not start native Herdr agent process")
	}
	// The PID names the child for as long as cmd has not waited for it.
	const access = windows.SYNCHRONIZE | windows.PROCESS_QUERY_LIMITED_INFORMATION | windows.PROCESS_SET_QUOTA | windows.PROCESS_TERMINATE
	process, err := windows.OpenProcess(access, false, uint32(cmd.Process.Pid))
	if err == nil {
		err = windows.AssignProcessToJobObject(job, process)
	}
	var watch windows.Handle
	if err == nil {
		watch, err = windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(cmd.Process.Pid))
	}
	if err != nil {
		// Outside its job the child could outlive the runner: end it instead.
		cmd.Process.Kill()
		cmd.Wait()
		if process != 0 {
			windows.CloseHandle(process)
		}
		windows.CloseHandle(job)
		s.cmd, s.reaped = cmd, true
		return errors.New("could not start native Herdr agent process")
	}
	s.cmd, s.job, s.process = cmd, job, process
	s.reaped, s.forced = false, false
	s.exited = make(chan error, 1)
	go func(ch chan error) {
		defer windows.CloseHandle(watch)
		event, err := windows.WaitForSingleObject(watch, windows.INFINITE)
		if err == nil && event != windows.WAIT_OBJECT_0 {
			err = errors.New("Herdr child exit observation failed")
		}
		ch <- err
	}(s.exited)
	s.r.PID = cmd.Process.Pid
	s.pid.Store(int64(s.r.PID))
	if err := save(s.r); err != nil {
		_, cleanup := s.stopChild()
		if cleanup != nil {
			return cleanup
		}
		return errors.New("could not record native Herdr child; no provider was started")
	}
	return nil
}

// restore puts the console's modes back as the runner found them and, after a child that
// was ended at once, undoes what its screen left on.
func (s *session) restore() {
	windows.SetConsoleMode(s.in, s.inMode)
	if s.haveOut {
		windows.SetConsoleMode(s.out, s.outMode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING)
	}
	if s.forced {
		s.forced = false
		os.Stdout.WriteString(consoleReset)
		windows.FlushConsoleInputBuffer(s.in)
	}
	if s.haveOut {
		windows.SetConsoleMode(s.out, s.outMode)
	}
}

// stopChild ends the job and waits until nothing in it runs. The child stays unwaited
// until then, which keeps its PID from another process.
func (s *session) stopChild() (int, error) {
	if s.cmd == nil || s.reaped {
		return 0, nil
	}
	active, err := jobActive(s.job)
	if err != nil {
		return 1, err
	}
	if !active {
		return s.reapChild()
	}
	if live, _ := s.leaderLive(); live {
		s.forced = true
	}
	if err := windows.TerminateJobObject(s.job, 1); err != nil {
		if active, queryErr := jobActive(s.job); queryErr == nil && !active {
			return s.reapChild()
		}
		return 1, fmt.Errorf("cannot end owned Herdr child group: %v", err)
	}
	until := time.Now().Add(3 * time.Second)
	for {
		active, err := jobActive(s.job)
		if err != nil {
			return 1, err
		}
		if !active {
			return s.reapChild()
		}
		if time.Now().After(until) {
			return 1, errors.New("Herdr child cleanup is incomplete; workspace ownership retained")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (s *session) reapChild() (int, error) {
	err := s.cmd.Wait()
	s.reaped = true
	windows.CloseHandle(s.process)
	windows.CloseHandle(s.job)
	s.process, s.job = 0, 0
	s.restore()
	if err == nil {
		return 0, nil
	}
	var e *exec.ExitError
	if errors.As(err, &e) {
		code := e.ExitCode()
		if code < 0 {
			code = 1
		}
		return code, nil
	}
	return 1, errors.New("could not reap owned Herdr child")
}

// leaderLive says the child itself has not exited.
func (s *session) leaderLive() (bool, error) {
	event, err := windows.WaitForSingleObject(s.process, 0)
	switch {
	case event == uint32(windows.WAIT_TIMEOUT):
		return true, nil
	case event == windows.WAIT_OBJECT_0:
		return false, nil
	}
	if err == nil {
		err = errors.New("Herdr child state is uncertain")
	}
	return false, err
}

// replacementLive is the acceptance boundary: an observed exit is final,
// and a live child also covers delayed observer scheduling.
func (s *session) replacementLive() (bool, error) {
	select {
	case err := <-s.exited:
		if err != nil {
			return false, errors.New("Herdr child exit observation is uncertain")
		}
		return false, nil
	default:
	}
	return s.leaderLive()
}

// Reclaim only after positive absence evidence, under the workspace startup
// lock. Transitional crash windows retain unknown ownership even with PID 0.
// A runner's job ends its child's processes when the runner goes, so a runner and a child
// that are both gone leave no group behind.
func Reclaim(r Record) (bool, error) {
	if proc.Alive(r.RunnerPID) || r.State == "starting" || r.State == "replacing" || r.PID <= 0 {
		return false, nil
	}
	if proc.Alive(r.PID) {
		return false, nil
	}
	cur, err := load(r.Ref)
	if err != nil {
		return false, err
	}
	if cur.RunnerPID != r.RunnerPID || cur.PID != r.PID || cur.Generation != r.Generation {
		return false, errors.New("Herdr ownership changed")
	}
	cur.State = "ended"
	cur.PID = 0
	return true, save(cur)
}

func (s *session) status(state, provider string) {
	switch provider {
	case "claude", "codex", "agy":
	default:
		provider = ""
	}
	if provider == "" {
		fmt.Fprintf(os.Stdout, "\x1b]7501;state=%s\x1b\\", state)
	} else {
		fmt.Fprintf(os.Stdout, "\x1b]7501;state=%s:app=%s\x1b\\", state, provider)
	}
}

func cleanLabel(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 32 || (r >= 127 && r <= 159) {
			return ' '
		}
		return r
	}, s)
	if len(s) > 160 {
		s = string([]rune(s)[:min(80, len([]rune(s)))])
	}
	return s
}

func (s *session) serve(l net.Listener, requests chan<- incoming, done <-chan struct{}) {
	slots := make(chan struct{}, 8)
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		select {
		case slots <- struct{}{}:
		default:
			c.Close()
			continue
		}
		go func() {
			defer c.Close()
			defer func() { <-slots }()
			c.SetDeadline(time.Now().Add(callTimeout))
			var envelope struct {
				Version string  `json:"jsonrpc"`
				ID      int     `json:"id"`
				Method  string  `json:"method"`
				Params  request `json:"params"`
			}
			dec := json.NewDecoder(io.LimitReader(c, maxMessage+1))
			dec.DisallowUnknownFields()
			if dec.Decode(&envelope) != nil || envelope.ID != 1 || envelope.Version != "2.0" {
				return
			}
			if envelope.Method == "hook" {
				c.SetDeadline(time.Now().Add(8 * time.Second))
			}
			q := envelope.Params
			if envelope.Method == "stop" && q.Ref == s.r.Ref && q.PID == int(s.pid.Load()) && q.Generation == s.generation.Load() {
				s.stopping.Store(true)
			}
			in := incoming{envelope.Method, q, make(chan response, 1)}
			select {
			case requests <- in:
			case <-done:
				return
			}
			select {
			case out := <-in.reply:
				json.NewEncoder(c).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": out})
			case <-done:
			}
		}()
	}
}
