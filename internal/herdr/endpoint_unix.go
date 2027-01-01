//go:build !windows

package herdr

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

func dial(socket string, timeout time.Duration) (net.Conn, error) {
	return net.DialTimeout("unix", socket, timeout)
}

// directTerminal checks that this process's controlling TTY is that of the Herdr terminal
// whose root process is pid. An inherited HC_TERMINAL_ID inside tmux/screen is not
// sufficient.
func directTerminal(pid int) error {
	ours, err := processTTY(os.Getpid())
	if err != nil {
		return err
	}
	theirs, err := processTTY(pid)
	if err != nil || ours == "" || ours == "??" || ours == "?" || ours != theirs {
		return errors.New("this TTY is not the direct Herdr terminal; nested multiplexers are unsupported")
	}
	return nil
}

func processTTY(pid int) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/bin/ps", "-o", "tty=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return "", errors.New("cannot verify Herdr terminal ownership")
	}
	return strings.TrimSpace(string(out)), nil
}

// envName is an environment variable's name as the system compares it: as written.
func envName(k string) string { return k }
