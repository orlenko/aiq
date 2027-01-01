package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/orlenko/aiq/internal/config"
	"github.com/orlenko/aiq/internal/paths"
)

// A copy of aiq in the shim directory routes the name it is called by; aiq anywhere
// else, or under its own name, is plain aiq.
func TestShimArgs(t *testing.T) {
	asWindows(t)
	root := t.TempDir()
	t.Setenv("AIQ_DATA_DIR", filepath.Join(root, "data"))
	t.Setenv("AIQ_CONFIG", filepath.Join(root, "config.toml"))
	shims := paths.ShimsDir()
	cfg := &config.Config{Launchers: map[string]config.Launcher{"boxed": {Provider: "claude", Command: `C:\box\run.exe`}}}
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		exe  string
		ok   bool
		want []string
	}{
		{filepath.Join(shims, "claude.exe"), true, []string{"run", "claude", "--", "-p", "hi"}},
		{filepath.Join(strings.ToUpper(shims), "CODEX.EXE"), true, []string{"run", "codex", "--", "-p", "hi"}},
		{filepath.Join(shims, "BOXED.EXE"), true, []string{"run", "claude", "--launcher", "boxed", "--", "-p", "hi"}},
		{filepath.Join(shims, "aiq.exe"), false, nil},
		{filepath.Join(root, "bin", "claude.exe"), false, nil},
		{filepath.Join(root, "bin", "aiq.exe"), false, nil},
	}
	for _, c := range cases {
		got, ok, err := shimArgs(c.exe, []string{"-p", "hi"})
		if err != nil || ok != c.ok || !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, %v, %v; want %q, %v", c.exe, got, ok, err, c.want, c.ok)
		}
	}
	if _, ok, err := shimArgs(filepath.Join(shims, "gone.exe"), nil); !ok || err == nil {
		t.Errorf("a shim for nothing registered: ok %v, err %v; want an error", ok, err)
	}
}

// shim install writes a copy of the running binary per provider, and a second install
// replaces them in place.
func TestInstallExeShims(t *testing.T) {
	asWindows(t)
	root := t.TempDir()
	t.Setenv("AIQ_DATA_DIR", filepath.Join(root, "data"))
	t.Setenv("AIQ_CONFIG", filepath.Join(root, "config.toml"))
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	selfInfo, err := os.Stat(self)
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout, _ = os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	defer func() { os.Stdout.Close(); os.Stdout = stdout }()
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	for round := 0; round < 2; round++ {
		if err := installExeShims(cfg); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
	}
	for _, p := range config.Providers {
		info, err := os.Stat(paths.ShimPath(p))
		if !cfg.ShimEnabled(p) {
			if !os.IsNotExist(err) {
				t.Errorf("%s: a shim for a provider whose shim is off (%v)", p, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", p, err)
			continue
		}
		if info.Size() != selfInfo.Size() {
			t.Errorf("%s: %d bytes, want %d", p, info.Size(), selfInfo.Size())
		}
	}
	if left, _ := filepath.Glob(filepath.Join(paths.ShimsDir(), "*.old-*")); len(left) > 0 {
		t.Errorf("replaced shims left behind: %q", left)
	}
	// The shims know the aiq they are copies of.
	if got, err := aiqFor(paths.ShimPath("claude")); err != nil || got != self {
		t.Errorf("a shim's aiq = %q, %v; want %q", got, err, self)
	}
}

// A launcher's shim written on its own, by `aiq launcher add` before any `aiq shim
// install`, knows its aiq too: without the record, starting the launcher by name refused.
func TestALauncherShimKnowsItsAiq(t *testing.T) {
	asWindows(t)
	root := t.TempDir()
	t.Setenv("AIQ_DATA_DIR", filepath.Join(root, "data"))
	t.Setenv("AIQ_CONFIG", filepath.Join(root, "config.toml"))
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	shim, err := writeLauncherShim("boxed", "claude")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := aiqFor(shim); err != nil || got != self {
		t.Errorf("the launcher shim's aiq = %q, %v; want %q", got, err, self)
	}
}

// A shim started again is still a shim: `claude.exe __launch claude -- -p hi` would
// route another launch, not run the trampoline, and a worker would launch workers until
// the depth limit refused. What aiq starts again, and names in hooks, is the aiq.exe
// that installed the shims.
func TestAShimStartsTheRealAiq(t *testing.T) {
	asWindows(t)
	root := t.TempDir()
	t.Setenv("AIQ_DATA_DIR", filepath.Join(root, "data"))
	shims := paths.ShimsDir()
	if err := os.MkdirAll(shims, 0o700); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(root, "bin", "aiq.exe")
	shim := filepath.Join(shims, "claude.exe")
	old := executable
	t.Cleanup(func() { executable = old })

	// Plain aiq is itself, wherever it is and with or without a record.
	for _, exe := range []string{real, filepath.Join(shims, "aiq.exe"), filepath.Join(root, "bin", "claude.exe")} {
		if got, err := aiqFor(exe); err != nil || got != exe {
			t.Errorf("%s: %q, %v", exe, got, err)
		}
	}

	// A shim with no record, or one whose aiq is gone, refuses: it must not start itself.
	executable = func() (string, error) { return shim, nil }
	if got, err := selfExe(); err == nil {
		t.Errorf("a shim with no record answered %q", got)
	}
	cmd := providerCommand("claude", []string{"-p", "hi"}, nil)
	if err := cmd.Start(); err == nil || !strings.Contains(err.Error(), "aiq shim install") {
		cmd.Process.Kill()
		t.Errorf("a worker launch from a shim with no record: %v", err)
	}
	record := filepath.Join(shims, shimOwnerFile)
	if err := os.WriteFile(record, []byte(real+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := selfExe(); err == nil {
		t.Errorf("a shim whose aiq is gone answered %q", got)
	}
	// A record that names a shim would loop the same way.
	if err := os.WriteFile(record, []byte(filepath.Join(shims, "codex.exe")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := selfExe(); err == nil {
		t.Errorf("a record naming a shim answered %q", got)
	}

	if err := os.MkdirAll(filepath.Dir(real), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{real, filepath.Join(shims, "codex.exe")} {
		if err := os.WriteFile(p, nil, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(record, []byte(real+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, exe := range []string{shim, filepath.Join(strings.ToUpper(shims), "CODEX.EXE")} {
		if got, err := aiqFor(exe); err != nil || got != real {
			t.Errorf("%s: %q, %v; want %q", exe, got, err, real)
		}
	}
	cmd = providerCommand("claude", []string{"-p", "hi"}, nil)
	if cmd.Err != nil || cmd.Path != real || !slices.Equal(cmd.Args[1:], []string{"__launch", "claude", "--", "-p", "hi"}) {
		t.Errorf("the worker trampoline from a shim: %q %q, %v; want %q", cmd.Path, cmd.Args, cmd.Err, real)
	}
}
