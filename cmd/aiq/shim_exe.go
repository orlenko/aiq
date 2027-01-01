package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/orlenko/aiq/internal/config"
	"github.com/orlenko/aiq/internal/paths"
)

// Windows shims.
//
// Windows runs neither shell's #!/bin/sh script, and a .cmd shim changes how Ctrl+C and
// arguments reach the CLI. So on Windows a shim is a copy of aiq.exe under the routed
// name (claude.exe, codex.exe, a launcher's name) in the shim directory. When aiq starts
// from there, shimArgs turns the call into the `aiq run` the Unix script would have
// made. A copy elsewhere, or under another name, is plain aiq.

// shimArgs returns the aiq arguments a shim call stands for, or ok=false when this
// process is not running as a shim. exe is this process's executable and args its
// arguments after the program name.
func shimArgs(exe string, args []string) (out []string, ok bool, err error) {
	if !isShim(exe) {
		return nil, false, nil
	}
	name := strings.ToLower(strings.TrimSuffix(filepath.Base(exe), filepath.Ext(exe)))
	for _, p := range config.Providers {
		if name == p {
			return append([]string{"run", p, "--"}, args...), true, nil
		}
	}
	cfg, err := config.Load()
	if err != nil {
		return nil, true, err
	}
	for lname, l := range cfg.Launchers {
		if strings.EqualFold(lname, name) {
			return append([]string{"run", l.Provider, "--launcher", lname, "--"}, args...), true, nil
		}
	}
	return nil, true, fmt.Errorf("%s is an aiq shim for %q, which is neither a provider nor a registered launcher; remove it or run: aiq shim install", exe, name)
}

// isShim reports whether the executable exe is a Windows shim: a copy in the shim
// directory under any name but aiq's.
func isShim(exe string) bool {
	if !sameDir(filepath.Dir(exe), paths.ShimsDir()) {
		return false
	}
	return !strings.EqualFold(strings.TrimSuffix(filepath.Base(exe), filepath.Ext(exe)), "aiq")
}

// shimOwnerFile, in the shim directory, names the aiq.exe the shims are copies of.
const shimOwnerFile = "aiq-path.txt"

// selfExe is the aiq for this process to start again or to name in a hook: this
// executable, except in a Windows shim. A shim started again would route a launch, not
// run the command it was given, so a worker's `claude.exe __launch ...` would launch a
// worker that launches a worker until the depth limit refuses. A shim answers with the
// aiq.exe that installed it.
func selfExe() (string, error) {
	exe, err := executable()
	if err != nil || goos != "windows" {
		return exe, err
	}
	return aiqFor(exe)
}

// executable is os.Executable; tests replace it to stand in a shim.
var executable = os.Executable

// aiqFor is selfExe for a process whose executable is exe.
func aiqFor(exe string) (string, error) {
	if !isShim(exe) {
		return exe, nil
	}
	b, err := os.ReadFile(filepath.Join(paths.ShimsDir(), shimOwnerFile))
	owner := strings.TrimSpace(string(b))
	if err != nil || owner == "" {
		return "", fmt.Errorf("the shim %s has no record of the aiq.exe it belongs to; run: aiq shim install", exe)
	}
	if info, err := os.Stat(owner); err != nil || info.IsDir() || isShim(owner) {
		return "", fmt.Errorf("the shim %s belongs to %s, which is not there; run: aiq shim install", exe, owner)
	}
	return owner, nil
}

// sameDir compares two directory paths the way Windows does: absolute, case ignored.
func sameDir(a, b string) bool {
	a, errA := filepath.Abs(a)
	b, errB := filepath.Abs(b)
	if errA != nil || errB != nil {
		return false
	}
	if goos == "windows" {
		return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

// installExeShims writes the Windows shims for every enabled provider and registered
// launcher, and removes the shim of a provider the config turns off.
func installExeShims(cfg *config.Config) error {
	dir := paths.ShimsDir()
	var enabled []string
	for _, name := range config.Providers {
		if !cfg.ShimEnabled(name) {
			if err := removeExeShim(paths.ShimPath(name)); err != nil {
				return fmt.Errorf("remove disabled %s shim: %w", name, err)
			}
			continue
		}
		if _, err := writeExeShim(name); err != nil {
			return err
		}
		enabled = append(enabled, name)
	}
	for lname := range cfg.Launchers {
		if _, err := writeExeShim(lname); err != nil {
			return err
		}
	}
	fmt.Printf("shims written to %s\n\n", dir)
	fmt.Printf("Put them first on your user PATH (install-or-update.ps1 does this), for example in PowerShell:\n\n")
	fmt.Printf("  [Environment]::SetEnvironmentVariable('Path', '%s;' + [Environment]::GetEnvironmentVariable('Path', 'User'), 'User')\n\n", dir)
	if len(enabled) > 0 {
		fmt.Printf("New terminals then route %s through aiq.\n", strings.Join(enabled, "/"))
	}
	return nil
}

// removeShim deletes the shim at path, if there is one. Only Windows refuses to delete a
// shim that is running.
func removeShim(path string) error {
	if goos == "windows" {
		return removeExeShim(path)
	}
	os.Remove(path)
	return nil
}

// removeExeShim deletes a shim. Windows will not delete a program that is running, so one
// in use is moved aside, where removeStaleShims deletes it later.
func removeExeShim(path string) error {
	err := os.Remove(path)
	if err == nil || os.IsNotExist(err) {
		return nil
	}
	old := fmt.Sprintf("%s.old-%d", path, time.Now().UnixNano())
	if renameErr := os.Rename(path, old); renameErr != nil {
		return err
	}
	os.Remove(old)
	return nil
}

// writeExeShim copies the running aiq executable to the shim for name. Windows will not
// overwrite a program that is running, but it will rename one, so a shim in use is moved
// aside first and removed later, when nothing runs it.
func writeExeShim(name string) (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	dir := paths.ShimsDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	removeStaleShims(dir)
	dst := paths.ShimPath(name)
	if sameFile(self, dst) {
		return dst, nil // running as this very shim: it is already current
	}
	// Every shim is a copy of this aiq. Record it before the copy exists, whichever
	// command writes the shim, so no shim is without the aiq it starts (selfExe).
	if !isShim(self) {
		if err := os.WriteFile(filepath.Join(dir, shimOwnerFile), []byte(self+"\n"), 0o600); err != nil {
			return "", err
		}
	}
	src, err := os.Open(self)
	if err != nil {
		return "", err
	}
	defer src.Close()
	tmp, err := os.CreateTemp(dir, "."+name+".tmp-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, src); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if _, err := os.Stat(dst); err == nil {
		old := fmt.Sprintf("%s.old-%d", dst, time.Now().UnixNano())
		if err := os.Rename(dst, old); err != nil {
			return "", fmt.Errorf("replace shim %s: %w", dst, err)
		}
		os.Remove(old) // fails while the old copy runs; removeStaleShims retries later
	}
	if err := os.Rename(tmp.Name(), dst); err != nil {
		return "", err
	}
	return dst, nil
}

// removeStaleShims deletes shims writeExeShim moved aside, once nothing runs them.
func removeStaleShims(dir string) {
	old, _ := filepath.Glob(filepath.Join(dir, "*.exe.old-*"))
	for _, p := range old {
		os.Remove(p)
	}
}

func sameFile(a, b string) bool {
	ia, errA := os.Stat(a)
	ib, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ia, ib)
}
