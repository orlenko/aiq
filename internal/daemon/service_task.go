package daemon

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/orlenko/aiq/internal/paths"
	"github.com/orlenko/aiq/internal/proc"
)

// Windows user services.
//
// On Windows a Service is a Task Scheduler task in this user's \aiq\ folder that starts
// at logon and restarts when it fails. Task Scheduler gives a console program a visible
// window, so the task starts it through `conhost.exe --headless`. Ending a task does not
// end the processes it started, so the task does not run the service's command
// directly: it runs `aiq __service`, which loads the environment saved at install,
// sends output to the service's log, records its own pid, and runs the command as a
// child in a job that ends with it (proc.Exec). Stopping the service ends the task and
// that pid.
//
// Three files under the data directory's services folder describe a service: the task
// definition (<label>.xml), the environment (<label>.env), and, while it runs, its pid
// and creation time (<label>.pid).

// TaskFolder is the Task Scheduler folder that holds aiq's tasks.
const TaskFolder = `\aiq\`

func servicesDir() string { return filepath.Join(paths.DataDir(), "services") }

func (s Service) taskName() string    { return TaskFolder + s.Label }
func (s Service) taskXMLPath() string { return filepath.Join(servicesDir(), s.Label+".xml") }

// EnvPath is where a Windows service's environment is saved.
func (s Service) EnvPath() string { return filepath.Join(servicesDir(), s.Label+".env") }

// PIDPath is where a running Windows service records its pid.
func (s Service) PIDPath() string { return filepath.Join(servicesDir(), s.Label+".pid") }

// taskXML is the task definition: a logon trigger for the installing user, run with that
// user's ordinary rights while they are logged on, no time limit, no start when one
// already runs, and restarts after a failure.
func (s Service) taskXML(aiqPath string) (string, error) {
	user := os.Getenv("USERDOMAIN") + `\` + os.Getenv("USERNAME")
	if os.Getenv("USERNAME") == "" {
		return "", fmt.Errorf("USERNAME is not set; cannot name the user the task runs as")
	}
	args := []string{"--headless", aiqPath, "__service", s.Label, s.EnvPath(), s.LogPath(), s.PIDPath(), "--"}
	args = append(args, s.Args...)
	var quoted []string
	for _, a := range args {
		quoted = append(quoted, winQuote(a))
	}
	return `<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Description>` + xmlEscape(s.Description) + `</Description>
  </RegistrationInfo>
  <Triggers>
    <LogonTrigger>
      <Enabled>true</Enabled>
      <UserId>` + xmlEscape(user) + `</UserId>
    </LogonTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">
      <UserId>` + xmlEscape(user) + `</UserId>
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>LeastPrivilege</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>true</StartWhenAvailable>
    <IdleSettings>
      <StopOnIdleEnd>false</StopOnIdleEnd>
      <RestartOnIdle>false</RestartOnIdle>
    </IdleSettings>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <Hidden>false</Hidden>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Priority>7</Priority>
    <RestartOnFailure>
      <Interval>PT1M</Interval>
      <Count>999</Count>
    </RestartOnFailure>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>conhost.exe</Command>
      <Arguments>` + xmlEscape(strings.Join(quoted, " ")) + `</Arguments>
    </Exec>
  </Actions>
</Task>
`, nil
}

// winQuote quotes one argument for a Windows command line, as CommandLineToArgvW
// reads it back: backslashes are literal except before a quote, where they double.
func winQuote(a string) string {
	if a != "" && !strings.ContainsAny(a, " \t\"") {
		return a
	}
	var b strings.Builder
	b.WriteByte('"')
	slashes := 0
	for i := 0; i < len(a); i++ {
		c := a[i]
		if c == '\\' {
			slashes++
			continue
		}
		if c == '"' {
			b.WriteString(strings.Repeat(`\`, 2*slashes+1))
		} else {
			b.WriteString(strings.Repeat(`\`, slashes))
		}
		b.WriteByte(c)
		slashes = 0
	}
	b.WriteString(strings.Repeat(`\`, 2*slashes))
	b.WriteByte('"')
	return b.String()
}

// serviceEnv is what the service runs with on top of the logon environment: the
// service PATH and the variables carried from the installing shell.
func (s Service) serviceEnv() ([][2]string, error) {
	carried, err := s.carried()
	if err != nil {
		return nil, err
	}
	return append([][2]string{{"PATH", ServicePATH()}}, carried...), nil
}

func (s Service) installTask(aiqPath string) (string, error) {
	if err := os.MkdirAll(servicesDir(), 0o700); err != nil {
		return "", err
	}
	def, err := s.taskXML(aiqPath)
	if err != nil {
		return "", err
	}
	env, err := s.serviceEnv()
	if err != nil {
		return "", err
	}
	var envText strings.Builder
	for _, kv := range env {
		if strings.ContainsAny(kv[1], "\r\n") {
			return "", fmt.Errorf("%s holds a line break; cannot save it for the service", kv[0])
		}
		envText.WriteString(kv[0] + "=" + kv[1] + "\n")
	}
	if err := os.WriteFile(s.EnvPath(), []byte(envText.String()), 0o600); err != nil {
		return "", err
	}
	// schtasks reads the file as UTF-16 when it says so; plain ASCII declared UTF-16
	// fails, so write what the declaration names.
	if err := os.WriteFile(s.taskXMLPath(), utf16File(def), 0o600); err != nil {
		return "", err
	}
	// A reinstall replaces a running service, as launchctl unload/load does on macOS.
	if err := s.stopTask(); err != nil {
		return s.taskXMLPath(), err
	}
	args := []string{"/Create", "/TN", s.taskName(), "/XML", s.taskXMLPath(), "/F"}
	if out, err := manage("schtasks", args...); err != nil {
		return s.taskXMLPath(), manageErr("schtasks", args, out, err)
	}
	if err := s.runTask(); err != nil {
		return s.taskXMLPath(), err
	}
	return s.taskXMLPath(), nil
}

func (s Service) runTask() error {
	args := []string{"/Run", "/TN", s.taskName()}
	if out, err := manage("schtasks", args...); err != nil {
		return manageErr("schtasks", args, out, err)
	}
	return nil
}

// taskProc is what a service's pid file says: its pid and when that process was
// created. A pid file outlives its process, and Windows gives the number to the next
// process that starts, which may be another aiq such as a long session's runner. So the
// pid alone never names the service; the pid and the creation time do.
type taskProc struct {
	pid  int
	born int64     // creation time in Unix nanoseconds; 0 in a file from before it was recorded
	file time.Time // when the pid file was written
}

// readPID reads the pid file. ok is false when there is none or it does not parse.
func (s Service) readPID() (p taskProc, ok bool) {
	b, err := os.ReadFile(s.PIDPath())
	if err != nil {
		return p, false
	}
	info, err := os.Stat(s.PIDPath())
	if err != nil {
		return p, false
	}
	p.file = info.ModTime()
	fields := strings.Fields(string(b))
	if len(fields) < 1 || len(fields) > 2 {
		return p, false
	}
	if p.pid, err = strconv.Atoi(fields[0]); err != nil || p.pid <= 0 {
		return p, false
	}
	if len(fields) == 2 {
		if p.born, err = strconv.ParseInt(fields[1], 10, 64); err != nil || p.born <= 0 {
			return p, false
		}
	}
	return p, true
}

// is reports whether a process with this pid, created at born, is the service that
// wrote the file. A file without a creation time comes from an earlier version: that
// service wrote the file after it started, so it is older than the file, and a process
// that took the number later is younger.
func (p taskProc) is(born time.Time) bool {
	if p.born != 0 {
		return born.UnixNano() == p.born
	}
	if _, exe, err := proc.Parent(p.pid); err != nil || !strings.EqualFold(exe, "aiq.exe") {
		return false
	}
	return !born.After(p.file)
}

// taskPID is the pid of the running service, or 0.
func (s Service) taskPID() int {
	p, ok := s.readPID()
	if !ok || !proc.Alive(p.pid) {
		return 0
	}
	if born, err := proc.Born(p.pid); err != nil || !p.is(born) {
		return 0
	}
	return p.pid
}

// stopWait is how long a stopped service has to be gone.
const stopWait = 10 * time.Second

// stopTask ends the task, then the service process it started, which ending the task
// does not reach. It ends that process only: a pid file left by a service that has
// gone, whose number another process now has, stops nothing.
func (s Service) stopTask() error {
	manage("schtasks", "/End", "/TN", s.taskName()) // fails when it is not running or not there
	p, ok := s.readPID()
	if !ok {
		return nil
	}
	if _, err := proc.TerminateBorn(p.pid, p.is, stopWait); err != nil {
		return fmt.Errorf("could not stop the service (pid %d): %w", p.pid, err)
	}
	os.Remove(s.PIDPath())
	return nil
}

func (s Service) uninstallTask() (string, error) {
	path := s.taskXMLPath()
	if err := s.stopTask(); err != nil {
		return path, fmt.Errorf("%w, so %s stays", err, path)
	}
	args := []string{"/Delete", "/TN", s.taskName(), "/F"}
	if out, err := manage("schtasks", args...); err != nil {
		if _, statErr := os.Stat(path); statErr == nil {
			return path, manageErr("schtasks", args, out, err)
		}
	}
	for _, p := range []string{path, s.EnvPath(), s.PIDPath()} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return path, err
		}
	}
	return path, nil
}

func (s Service) restartTask() (Restarted, error) {
	if err := s.stopTask(); err != nil {
		return NotRunning, err
	}
	if err := s.runTask(); err != nil {
		return NotRunning, err
	}
	deadline := time.Now().Add(restartWait)
	for {
		if pid := s.taskPID(); pid != 0 {
			time.Sleep(restartSettle)
			if s.taskPID() == pid {
				return Running, nil
			}
		}
		if time.Now().After(deadline) {
			return DownAfterRestart, nil
		}
		time.Sleep(restartPoll)
	}
}

// RunService is `aiq __service`, the program a Windows service task starts: it loads
// the saved environment, sends output to the log, records its pid, and runs args as a
// child in a job that ends with it. It returns only when that child could not start.
func RunService(envPath, logPath, pidPath string, self string, args []string) error {
	f, err := os.Open(envPath)
	if err != nil {
		return err
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		if name, value, ok := strings.Cut(sc.Text(), "="); ok && name != "" {
			os.Setenv(name, value)
		}
	}
	f.Close()
	if err := sc.Err(); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		return err
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	os.Stdout, os.Stderr = logFile, logFile
	// The pid with this process's creation time: see taskProc.
	id := strconv.Itoa(os.Getpid())
	if born, err := proc.Born(os.Getpid()); err == nil {
		id += " " + strconv.FormatInt(born.UnixNano(), 10)
	}
	if err := os.WriteFile(pidPath, []byte(id+"\n"), 0o600); err != nil {
		return err
	}
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		return err
	}
	os.Stdin = devNull
	return proc.Exec(self, append([]string{self}, args...), os.Environ())
}

// utf16File encodes s as UTF-16LE with a byte-order mark.
func utf16File(s string) []byte {
	out := []byte{0xFF, 0xFE}
	for _, r := range s {
		if r >= 0x10000 {
			r -= 0x10000
			hi, lo := 0xD800+(r>>10), 0xDC00+(r&0x3FF)
			out = append(out, byte(hi), byte(hi>>8), byte(lo), byte(lo>>8))
			continue
		}
		out = append(out, byte(r), byte(r>>8))
	}
	return out
}
