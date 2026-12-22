package pool

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

// On Linux and macOS this host's identity is what it was before Windows had its own
// branch: /etc/machine-id, else the platform UUID from ioreg, else os.Hostname. Leases
// record it, so a change would orphan every lease this host holds.
func TestHostnameUnchangedOnUnix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("pins the Unix identity")
	}
	want := func() string {
		if data, err := os.ReadFile("/etc/machine-id"); err == nil && len(strings.TrimSpace(string(data))) > 0 {
			return strings.TrimSpace(string(data))
		}
		if out, err := exec.Command("/usr/sbin/ioreg", "-rd1", "-c", "IOPlatformExpertDevice").Output(); err == nil {
			if m := platformUUIDRe.FindSubmatch(out); m != nil {
				return string(m[1])
			}
		}
		h, _ := os.Hostname()
		return h
	}()
	saved := machineID
	machineID = ""
	t.Cleanup(func() { machineID = saved })
	if got := Hostname(); got != want {
		t.Fatalf("Hostname() = %q, want %q", got, want)
	}
}

// An aiq started with a short PATH, as from cron, is on the same host as the
// daemon. macOS keeps ioreg in /usr/sbin.
func TestHostnameDoesNotDependOnPATH(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows asks no command")
	}
	saved := machineID
	t.Cleanup(func() { machineID = saved })
	t.Setenv("PATH", "/usr/bin:/bin:/usr/sbin:/sbin")
	machineID = ""
	want := Hostname()
	t.Setenv("PATH", "/usr/bin:/bin")
	machineID = ""
	if got := Hostname(); got != want {
		t.Errorf("Hostname() is another identity when PATH lacks /usr/sbin")
	}
	if got, err := HostnameContext(context.Background()); err != nil || got != want {
		t.Errorf("HostnameContext() is another identity when PATH lacks /usr/sbin (%v)", err)
	}
}
