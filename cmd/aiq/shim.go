package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/orlenko/aiq/internal/config"
	"github.com/orlenko/aiq/internal/paths"
)

// shimScript is what `claude`, `codex` and `agy` become on PATH. AIQ_SHIM
// marks it so binpath never mistakes a copy for the real CLI.
const shimScript = `#!/bin/sh
# AIQ_SHIM: routes %[1]s to the pooled account with the most perishable quota.
exec %[2]q run %[1]s -- "$@"
`

// launcherShimScript routes a registered launcher's name. The launcher is
// named explicitly, so nothing is wrapped unless this name was typed.
const launcherShimScript = `#!/bin/sh
# AIQ_SHIM: routes %[1]s to the pooled account with the most perishable quota,
# then starts it through the %[1]s launcher.
exec %[2]q run %[3]s --launcher %[1]s -- "$@"
`

// writeLauncherShim writes the shim for a launcher name and returns its path.
func writeLauncherShim(name, provider string) (string, error) {
	if goos == "windows" {
		return writeExeShim(name)
	}
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	self, _ = filepath.EvalSymlinks(self)
	dir := paths.ShimsDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	path := paths.ShimPath(name)
	body := fmt.Sprintf(launcherShimScript, name, self, provider)
	return path, os.WriteFile(path, []byte(body), 0o755)
}

func parseShimInstallArgs(args []string) ([]string, bool, error) {
	var providers []string
	set := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		var val string
		switch {
		case arg == "--providers":
			if i+1 >= len(args) {
				return nil, false, fmt.Errorf("--providers requires a value (e.g. --providers claude)")
			}
			i++
			val = args[i]
		case strings.HasPrefix(arg, "--providers="):
			val = strings.TrimPrefix(arg, "--providers=")
		default:
			return nil, false, fmt.Errorf("unknown flag %q; usage: aiq shim install [--providers %s]", arg, config.ProviderList(","))
		}
		parsed, err := config.ParseProviders(val)
		if err != nil {
			return nil, false, err
		}
		providers = parsed
		set = true
	}
	return providers, set, nil
}

// Only modify files that aiq installed as provider shims.
func checkProviderShim(path, name string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("unexpected file type at %s", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	s := bufio.NewScanner(f)
	managed := s.Scan() && s.Text() == "#!/bin/sh" && s.Scan() && strings.HasPrefix(s.Text(), "# AIQ_SHIM: routes "+name+" ")
	f.Close()
	if !managed {
		return fmt.Errorf("refusing to modify an unrecognized file at %s", path)
	}
	return nil
}

func cmdShim(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: aiq shim install [--providers <list>]|uninstall|path")
	}
	dir := paths.ShimsDir()
	switch args[0] {
	case "path":
		fmt.Println(dir)
		return nil
	case "install":
		selected, hasFlag, err := parseShimInstallArgs(args[1:])
		if err != nil {
			return err
		}
		cfg, err := config.Load()
		if err != nil {
			return err
		}
		// A Windows shim is a copy of aiq.exe, which has no marker line to read.
		if goos != "windows" {
			for _, name := range config.Providers {
				if err := checkProviderShim(filepath.Join(dir, name), name); err != nil {
					return err
				}
			}
		}
		if hasFlag {
			want := map[string]bool{}
			for _, p := range selected {
				want[p] = true
			}
			for _, name := range config.Providers {
				cfg.SetProviderShim(name, want[name])
			}
			if err := config.Save(cfg); err != nil {
				return err
			}
		}
		if goos == "windows" {
			return installExeShims(cfg)
		}
		self, err := os.Executable()
		if err != nil {
			return err
		}
		self, _ = filepath.EvalSymlinks(self)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		var enabled []string
		for _, name := range config.Providers {
			path := filepath.Join(dir, name)
			if !cfg.ShimEnabled(name) {
				if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
					return fmt.Errorf("remove disabled %s shim: %w", name, err)
				}
				continue
			}
			if err := os.WriteFile(path, []byte(fmt.Sprintf(shimScript, name, self)), 0o755); err != nil {
				return err
			}
			if err := os.Chmod(path, 0o755); err != nil {
				return err
			}
			enabled = append(enabled, name)
		}
		// Registered launchers get their shims back too, so `shim install`
		// after an aiq upgrade regenerates every name.
		for lname, l := range cfg.Launchers {
			if _, err := writeLauncherShim(lname, l.Provider); err != nil {
				return err
			}
		}
		fmt.Printf("shims written to %s\n\n", dir)
		fmt.Printf("Put them first on PATH (add to ~/.zshrc / ~/.bashrc):\n\n  export PATH=%q:$PATH\n\n", dir)
		if len(enabled) > 0 {
			fmt.Printf("Every shell and every agent-spawned subprocess then routes %s through aiq.\n", strings.Join(enabled, "/"))
		}
		return nil
	case "uninstall":
		for _, name := range config.Providers {
			if err := removeShim(paths.ShimPath(name)); err != nil {
				return fmt.Errorf("remove %s shim: %w", name, err)
			}
		}
		os.Remove(filepath.Join(dir, shimOwnerFile)) // Windows: the aiq.exe the shims named
		fmt.Printf("shims removed from %s (drop the PATH line from your shell rc)\n", dir)
		return nil
	}
	return fmt.Errorf("unknown shim subcommand %q", args[0])
}
