//go:build !windows

package overlay

// checkSymlinks is for Windows, where creating a link needs a privilege.
func checkSymlinks(dir string) error { return nil }
