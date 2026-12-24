//go:build takeoversmoke && (darwin || linux)

package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orlenko/aiq/internal/config"
	"github.com/orlenko/aiq/internal/longrun"
	"github.com/orlenko/aiq/internal/paths"
	"github.com/orlenko/aiq/internal/pool"
	"github.com/orlenko/aiq/internal/state"
	"github.com/orlenko/aiq/internal/testenv"
)

// Exercise a real CLI and supervisor with an invented provider on a private tmux server.
func TestNamedTmuxTakeover(t *testing.T) {
	t.Run("fresh", func(t *testing.T) { namedTmuxTakeover(t, false, true) })
	t.Run("resume by default", func(t *testing.T) { namedTmuxTakeover(t, true, false) })
	t.Run("resume with consent", func(t *testing.T) { namedTmuxTakeover(t, true, true) })
}

func namedTmuxTakeover(t *testing.T, resume, consent bool) {
	root := t.TempDir()
	aiq := filepath.Join(root, "aiq")
	if out, err := testenv.GoCommand("build", "-buildvcs=false", "-o", aiq, ".").CombinedOutput(); err != nil {
		t.Fatalf("build aiq: %v: %s", err, out)
	}
	tmuxBin, err := exec.LookPath("tmux")
	if err != nil {
		t.Fatal("the takeover smoke needs tmux")
	}
	// Exclude personal launchers and stub host services on both platforms.
	binDir := t.TempDir()
	if err := os.Symlink(tmuxBin, filepath.Join(binDir, "tmux")); err != nil {
		t.Fatal(err)
	}
	write := func(path, data string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), mode); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"security", "launchctl", "systemctl", "hc"} {
		code := "1"
		if name == "security" {
			code = "44"
		}
		write(filepath.Join(binDir, name), "#!/bin/sh\nexit "+code+"\n", 0700)
	}
	// aiq names this Mac with ioreg, which is in /usr/sbin.
	t.Setenv("PATH", binDir+":/usr/bin:/bin:/usr/sbin")
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("AIQ_CONFIG", filepath.Join(root, "config.toml"))
	t.Setenv("AIQ_DATA_DIR", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("SMOKE_RECORD_DIR", root)
	t.Setenv("CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG", "")
	if err := os.Unsetenv("CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG"); err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(root, "fake-claude")
	// Mark entry only after the whole argument list is available to the test.
	write(fake, `#!/bin/sh
[ -n "$AIQ_LEASE" ] || exit 0
printf '%s' "${CLAUDE_CODE_DISABLE_ACCOUNT_DIALOG-unset}" > "$SMOKE_RECORD_DIR/$AIQ_ACCOUNT.dialog"
printf '%s\n' "$@" > "$SMOKE_RECORD_DIR/$AIQ_ACCOUNT.tmp"
mv "$SMOKE_RECORD_DIR/$AIQ_ACCOUNT.tmp" "$SMOKE_RECORD_DIR/$AIQ_ACCOUNT.args"
exec sleep 90
`, 0700)
	write(filepath.Join(paths.RealClaudeHome(), ".credentials.json"), `{"claudeAiOauth":{"refreshToken":"fiction"}}`, 0600)
	endpoint := httptest.NewServer(http.NotFoundHandler())
	defer endpoint.Close()
	cfg := config.Default()
	cfg.Providers.Claude.Binary = fake
	cfg.Long.Fallback = []string{"claude"}
	cfg.Long.ClaudeAutoAccountSwitch = consent
	cfg.Daemon.Listen = endpoint.Listener.Addr().String()
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	st, err := state.Open(paths.StateDB())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, name := range []string{"alpha", "beta"} {
		account := state.Account{ID: "claude/" + name, Provider: "claude", Name: name, Home: t.TempDir(), Native: true, Enabled: true}
		if err := st.AddAccount(account); err != nil {
			t.Fatal(err)
		}
		setFakeUsage(t, st, account.ID, 10)
	}

	// A short socket path works under macOS too. Start tmux with no user config.
	socketDir, err := os.MkdirTemp("/tmp", "aiq-smoke-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(socketDir)
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_PANE", "")
	t.Setenv("TMUX_TMPDIR", socketDir)
	run := func(program string, args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, program, args...)
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v: %s", filepath.Base(program), args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	socketParent := filepath.Join(socketDir, fmt.Sprintf("tmux-%d", os.Getuid()))
	if err := os.Mkdir(socketParent, 0700); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(socketParent, "default")
	sentinelPane := run("tmux", "-S", socket, "-f", "/dev/null", "new-session", "-dP", "-F", "#{pane_id}", "-s", "sentinel", "exec sleep 90")
	defer run("tmux", "-S", socket, "kill-server")
	sentinel := func() string {
		return run("tmux", "display-message", "-pt", sentinelPane, "#{pane_id}:#{pane_pid}:#{pane_dead}")
	}
	before := sentinel()
	const title = "Synthetic takeover"
	run(aiq, "long", "--backend", "tmux", "claude", "--account", "alpha", "--", "--name", title)
	await := func(name string) state.Lease {
		t.Helper()
		until := time.Now().Add(12 * time.Second)
		for time.Now().Before(until) {
			args, err := os.ReadFile(filepath.Join(root, name+".args"))
			if err == nil {
				if !strings.Contains("\n"+string(args), "\n--name\n"+title+"\n") {
					t.Fatalf("%s lost the session name in the provider arguments", name)
				}
				leases, err := st.ListLeases()
				if err != nil {
					t.Fatal(err)
				}
				for _, l := range leases {
					if l.AccountID == "claude/"+name && l.Mode == state.ModeLong {
						return l
					}
				}
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s", name)
		return state.Lease{}
	}
	first := await("alpha")
	const session = "00000000-1111-4222-8333-000000000001"
	if resume {
		if err := st.SetLeaseSession(first.ID, session); err != nil {
			t.Fatal(err)
		}
		if err := st.MarkTurn(first.ID, true, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	run(aiq, "mark", "claude/alpha", "exhausted", "--until", "+1h")
	sup := &longrun.Supervisor{Pool: &pool.Pool{Cfg: cfg, St: st}, AiqBin: aiq, Logf: t.Logf}
	sup.Tick()
	second := await("beta")
	if (second.SessionID == session) != resume {
		t.Fatal("unexpected resume state for the successor")
	}
	for _, name := range []string{"alpha", "beta"} {
		want := "unset"
		if name == "beta" && resume && consent {
			want = "1"
		}
		got, err := os.ReadFile(filepath.Join(root, name+".dialog"))
		if err != nil || string(got) != want {
			t.Fatalf("%s: expected account dialog variable %q, got %q (%v)", name, want, got, err)
		}
	}
	if first.Pane == "" || second.Pane != first.Pane || second.PID == first.PID || second.TakeoverOf != first.ID {
		t.Fatal("the successor did not take over the original pane and lease")
	}
	if after := sentinel(); after != before || !strings.HasSuffix(before, ":0") {
		t.Fatalf("unrelated pane changed: %s -> %s", before, after)
	}
}
