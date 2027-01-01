//go:build !windows

package fsutil

// RestrictToOwner is for Windows, where file modes do not limit access; elsewhere the
// 0700 mode aiq creates its folders with does.
func RestrictToOwner(dir string) error { return nil }
