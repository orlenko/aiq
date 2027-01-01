// Package proc runs provider CLIs as child processes with the terminal
// inherited, and answers pid-liveness questions for lease bookkeeping.
package proc

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
)

// RunInteractive runs cmd with the caller's terminal. SIGINT/SIGQUIT are
// ignored in the parent (the terminal delivers them to the child directly);
// SIGTERM and SIGHUP are forwarded. Returns the child's exit code.
func RunInteractive(cmd *exec.Cmd) (int, error) {
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return Wait(cmd)
}

// Wait starts cmd and waits for it, forwarding SIGTERM/SIGHUP and leaving
// SIGINT/SIGQUIT to the terminal. Returns the child's exit code.
func Wait(cmd *exec.Cmd) (int, error) {
	signal.Ignore(os.Interrupt, syscall.SIGQUIT)
	defer signal.Reset(os.Interrupt, syscall.SIGQUIT)

	fwd := make(chan os.Signal, 4)
	signal.Notify(fwd, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(fwd)

	if err := cmd.Start(); err != nil {
		return -1, err
	}
	done := make(chan struct{})
	go func() {
		for {
			select {
			case sig := <-fwd:
				cmd.Process.Signal(sig)
			case <-done:
				return
			}
		}
	}()
	err := cmd.Wait()
	close(done)
	if err == nil {
		return 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), nil
	}
	return -1, err
}

// Alive reports whether pid refers to a live process on this host.
func Alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	return alive(pid)
}

// envFold says whether environment names ignore case, as they do on Windows: there
// Anthropic_Api_Key and ANTHROPIC_API_KEY are one variable, and a child reads either.
var envFold = runtime.GOOS == "windows"

func envKey(name string) string {
	if envFold {
		return strings.ToUpper(name)
	}
	return name
}

// EnvNamed reports whether the entry kv ("name=value") sets the variable name.
func EnvNamed(kv, name string) bool {
	if len(kv) <= len(name) || kv[len(name)] != '=' {
		return false
	}
	return envKey(kv[:len(name)]) == envKey(name)
}

// SanitizeEnv returns environ without the named variables, in whatever case the
// platform would read them.
func SanitizeEnv(environ []string, drop ...string) []string {
	blocked := map[string]bool{}
	for _, d := range drop {
		blocked[envKey(d)] = true
	}
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		name := kv
		for i := 0; i < len(kv); i++ {
			if kv[i] == '=' {
				name = kv[:i]
				break
			}
		}
		if !blocked[envKey(name)] {
			out = append(out, kv)
		}
	}
	return out
}

// Environ reads the environment of one of this user's processes: from
// /proc/<pid>/environ on Linux, and from `ps -E` on macOS, which prints it
// after the command line, so there only values without spaces come through
// whole (later words win over the command line's).
func Environ(pid int) (map[string]string, error) {
	var words []string
	if runtime.GOOS == "windows" {
		return nil, errors.New("reading another process's environment is not supported on Windows yet")
	}
	if runtime.GOOS == "linux" {
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
		if err != nil {
			return nil, err
		}
		for _, w := range bytes.Split(b, []byte{0}) {
			words = append(words, string(w))
		}
	} else {
		out, err := exec.Command("ps", "-E", "-ww", "-o", "command=", "-p", fmt.Sprint(pid)).Output()
		if err != nil {
			return nil, err
		}
		words = strings.Fields(string(out))
	}
	env := map[string]string{}
	for _, w := range words {
		if name, value, ok := strings.Cut(w, "="); ok && name != "" && !strings.ContainsAny(name, "-/.") {
			env[name] = value
		}
	}
	return env, nil
}
