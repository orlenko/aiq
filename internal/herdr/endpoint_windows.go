//go:build windows

package herdr

import (
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// On Windows herdr-core listens on a named pipe (\\.\pipe\herdr-core-...), which the net
// package does not dial. aiq's own runner control endpoint is a Unix socket there too, as
// Windows 10 and later have them.

const pipePrefix = `\\.\pipe\`

func dial(socket string, timeout time.Duration) (net.Conn, error) {
	if !strings.HasPrefix(socket, pipePrefix) {
		return net.DialTimeout("unix", socket, timeout)
	}
	name, err := windows.UTF16PtrFromString(socket)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(timeout)
	for {
		// SECURITY_IDENTIFICATION: the pipe's server may learn who connects, and may not
		// act as them.
		h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING,
			windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
		if err == nil {
			return &pipeConn{h: h, name: socket}, nil
		}
		// Every instance of the pipe is taken for a moment; one is free again shortly.
		if !errors.Is(err, windows.ERROR_PIPE_BUSY) || time.Now().After(deadline) {
			return nil, err
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// pipeConn is one connection to a named pipe, read and written as a file. A deadline
// cancels the read or write in hand, which Windows allows from another thread.
type pipeConn struct {
	h       windows.Handle
	name    string
	mu      sync.Mutex
	timer   *time.Timer
	expired atomic.Bool
	closed  atomic.Bool
}

func (c *pipeConn) Read(p []byte) (int, error) {
	if c.expired.Load() {
		return 0, os.ErrDeadlineExceeded
	}
	var n uint32
	err := windows.ReadFile(c.h, p, &n, nil)
	switch {
	// A message longer than p: the rest of it is the next read.
	case err == nil, errors.Is(err, windows.ERROR_MORE_DATA):
		if n == 0 && len(p) > 0 {
			return 0, io.EOF
		}
		return int(n), nil
	case errors.Is(err, windows.ERROR_BROKEN_PIPE), errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED):
		return int(n), io.EOF
	case errors.Is(err, windows.ERROR_OPERATION_ABORTED):
		return int(n), os.ErrDeadlineExceeded
	}
	return int(n), err
}

func (c *pipeConn) Write(p []byte) (int, error) {
	written := 0
	for written < len(p) {
		if c.expired.Load() {
			return written, os.ErrDeadlineExceeded
		}
		var n uint32
		err := windows.WriteFile(c.h, p[written:], &n, nil)
		written += int(n)
		if errors.Is(err, windows.ERROR_OPERATION_ABORTED) {
			return written, os.ErrDeadlineExceeded
		}
		if err != nil {
			return written, err
		}
	}
	return written, nil
}

func (c *pipeConn) Close() error {
	if c.closed.Swap(true) {
		return nil
	}
	c.mu.Lock()
	if c.timer != nil {
		c.timer.Stop()
	}
	c.mu.Unlock()
	return windows.CloseHandle(c.h)
}

// SetDeadline ends the reads and writes still going at t, and those started after it.
func (c *pipeConn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	c.expired.Store(false)
	if t.IsZero() {
		return nil
	}
	c.timer = time.AfterFunc(time.Until(t), func() {
		c.expired.Store(true)
		// A read may start between the check of expired and this cancel, so cancel
		// until the connection closes.
		for !c.closed.Load() {
			cancelIo(c.h)
			time.Sleep(10 * time.Millisecond)
		}
	})
	return nil
}

func (c *pipeConn) SetReadDeadline(t time.Time) error  { return c.SetDeadline(t) }
func (c *pipeConn) SetWriteDeadline(t time.Time) error { return c.SetDeadline(t) }
func (c *pipeConn) LocalAddr() net.Addr                { return pipeAddr(c.name) }
func (c *pipeConn) RemoteAddr() net.Addr               { return pipeAddr(c.name) }

type pipeAddr string

func (a pipeAddr) Network() string { return "pipe" }
func (a pipeAddr) String() string  { return string(a) }

var (
	kernel32                  = windows.NewLazySystemDLL("kernel32.dll")
	procCancelIoEx            = kernel32.NewProc("CancelIoEx")
	procGetConsoleProcessList = kernel32.NewProc("GetConsoleProcessList")
)

func cancelIo(h windows.Handle) { procCancelIoEx.Call(uintptr(h), 0) }

// consoleProcesses lists the processes attached to this process's console.
func consoleProcesses() ([]uint32, error) {
	pids := make([]uint32, 64)
	for {
		n, _, err := procGetConsoleProcessList.Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)))
		if n == 0 {
			return nil, err
		}
		if int(n) <= len(pids) {
			return pids[:n], nil
		}
		pids = make([]uint32, n)
	}
}

// directTerminal checks that this process sits on the console of the Herdr terminal whose
// root process is pid. A terminal multiplexer inside that terminal gives its programs a
// console of its own, so they do not pass: an inherited HC_TERMINAL_ID is not enough.
func directTerminal(pid int) error {
	pids, err := consoleProcesses()
	if err != nil {
		return errors.New("cannot verify Herdr terminal ownership")
	}
	for _, p := range pids {
		if int(p) == pid {
			return nil
		}
	}
	return errors.New("cannot verify Herdr terminal ownership: this console is not the direct Herdr terminal (nested multiplexers are unsupported)")
}

// controlDir makes the folder for a runner's control socket. A Unix socket's path is
// short (108 bytes on Windows), so the folder sits right under base.
func controlDir(base string) (string, error) {
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(base, "c-")
}

// envName is an environment variable's name as the system compares it. Windows ignores
// case, so a key under any spelling (Anthropic_Api_Key) is the key ChildEnv drops.
func envName(k string) string { return strings.ToUpper(k) }
