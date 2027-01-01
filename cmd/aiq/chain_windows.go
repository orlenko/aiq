//go:build windows

package main

import (
	"os"
	"strings"

	"github.com/orlenko/aiq/internal/proc"
)

// windowsShells are the interpreters a wrapper script runs under on Windows.
var windowsShells = map[string]bool{
	"cmd.exe": true, "powershell.exe": true, "pwsh.exe": true,
	"bash.exe": true, "sh.exe": true, "zsh.exe": true, "dash.exe": true,
}

// wrapperReentry reports the Windows shape of a wrapper hop. Windows has no exec, so aiq
// runs the provider binary as its child (see proc.Exec) and the chain names aiq's own
// pid. A wrapper script that aiq started and that runs the bare command name is then a
// shell whose parent is the chain pid, and this process is that shell's child. The real
// CLI is not a shell, so its own nested calls, which reach aiq through a shell the CLI
// started, have the CLI as grandparent instead and route as new launches.
func wrapperReentry(chainPID int) bool {
	ppid, exe, err := proc.Parent(os.Getpid())
	if err != nil || !windowsShells[strings.ToLower(exe)] {
		return false
	}
	gp, _, err := proc.Parent(ppid)
	return err == nil && gp == chainPID
}
