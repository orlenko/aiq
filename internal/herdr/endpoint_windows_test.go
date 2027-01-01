//go:build windows

package herdr

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// servePipe makes a named pipe as herdr-core does and answers one connection with reply.
// With no reply it reads the request and says nothing.
func servePipe(t *testing.T, reply string) string {
	t.Helper()
	name := fmt.Sprintf(`\\.\pipe\aiq-test-%d-%d`, os.Getpid(), time.Now().UnixNano())
	ptr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateNamedPipe(ptr, windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_FIRST_PIPE_INSTANCE,
		windows.PIPE_TYPE_BYTE|windows.PIPE_WAIT|windows.PIPE_REJECT_REMOTE_CLIENTS, 1, 4096, 4096, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() { <-done })
	go func() {
		defer close(done)
		defer windows.CloseHandle(h)
		if err := windows.ConnectNamedPipe(h, nil); err != nil && !errors.Is(err, windows.ERROR_PIPE_CONNECTED) {
			return
		}
		f := os.NewFile(uintptr(h), name)
		if _, err := bufio.NewReader(f).ReadBytes('\n'); err != nil {
			return
		}
		if reply == "" {
			time.Sleep(500 * time.Millisecond)
			return
		}
		f.WriteString(reply + "\n")
		windows.FlushFileBuffers(h)
	}()
	return name
}

// The core's endpoint on Windows is a named pipe, and a request goes over it as it does
// over the Unix socket.
func TestExchangeOverNamedPipe(t *testing.T) {
	socket := servePipe(t, `{"jsonrpc":"2.0","id":1,"result":{"generation":1}}`)
	var hello struct {
		Generation int `json:"generation"`
	}
	if err := exchange(socket, "hello", map[string]any{}, &hello, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if hello.Generation != 1 {
		t.Errorf("read %+v", hello)
	}
}

// A core that takes the request and never answers does not hold the caller past its
// deadline.
func TestExchangeOverNamedPipeTimesOut(t *testing.T) {
	socket := servePipe(t, "")
	start := time.Now()
	err := exchange(socket, "hello", map[string]any{}, nil, 150*time.Millisecond)
	if err == nil {
		t.Fatal("no answer read as success")
	}
	if waited := time.Since(start); waited > 2*time.Second {
		t.Errorf("waited %v for a 150ms deadline", waited)
	}
}

func TestDialMissingPipeFails(t *testing.T) {
	if c, err := dial(`\\.\pipe\aiq-test-no-such-pipe`, 100*time.Millisecond); err == nil {
		c.Close()
		t.Fatal("dialed a pipe that does not exist")
	}
}

// This process is on its own console, if it has one at all, so a process that is not
// there is refused.
func TestDirectTerminalRefusesAnotherProcess(t *testing.T) {
	if err := directTerminal(4); err == nil { // 4 is the System process, never on a console
		t.Error("the System process read as this console's terminal")
	}
}

// Windows reads an environment variable's name without regard to case, so an inherited
// key or routing override does not reach the agent under another spelling.
func TestChildEnvDropsKeysInAnyCase(t *testing.T) {
	env := ChildEnv([]string{`Path=C:\invented\bin`, "Anthropic_Api_Key=fiction", "openai_api_key=fiction", "Aiq_Bypass=1", "tmux=fiction",
		`aiq_data_dir=C:\invented\data`}, "herdr:fixture", 2)
	got := strings.Join(env, "\n")
	for _, key := range []string{"Anthropic_Api_Key=", "openai_api_key=", "Aiq_Bypass=", "tmux="} {
		if strings.Contains(got, key) {
			t.Errorf("%s survived", key)
		}
	}
	for _, kv := range []string{`Path=C:\invented\bin`, `aiq_data_dir=C:\invented\data`, "AIQ_TERMINAL_GENERATION=2"} {
		if !strings.Contains(got, kv) {
			t.Errorf("lost %s", kv)
		}
	}
}
