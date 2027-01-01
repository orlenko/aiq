//go:build windows

package herdr

import "errors"

// processTTY is what the shared discovery test asks for a controlling TTY. Windows has
// none, so the test expects the terminal-ownership guard there.
func processTTY(int) (string, error) { return "", errors.New("Windows has no controlling TTY") }
