//go:build !windows

package main

// wrapperReentry is the Windows shape of a wrapper hop; on Unix exec keeps the chain
// pid, and inheritedChain checks for that directly.
func wrapperReentry(chainPID int) bool { return false }
