package claude

import (
	"encoding/json"
	"slices"
	"testing"
)

// Claude Code on Windows keys a project by its path with forward slashes, and with the
// drive letter in either case. Elsewhere the key is the path as it is.
func TestProjectKeys(t *testing.T) {
	raw := json.RawMessage(`{}`)
	projects := map[string]json.RawMessage{
		"C:/work/app":  raw,
		"c:/work/app":  raw,
		"C:/work/app2": raw,
		"/work/app":    raw,
	}
	if got := projectKeys(projects, `C:\work\app`, "windows"); !slices.Equal(got, []string{"C:/work/app", "c:/work/app"}) {
		t.Errorf("windows: %q", got)
	}
	if got := projectKeys(projects, `C:\work\other`, "windows"); len(got) != 0 {
		t.Errorf("windows, another folder: %q", got)
	}
	if got := projectKeys(projects, "/work/app", "linux"); !slices.Equal(got, []string{"/work/app"}) {
		t.Errorf("linux: %q", got)
	}
	if got := projectKeys(projects, `C:\work\app`, "linux"); len(got) != 0 {
		t.Errorf("linux, a Windows path: %q", got)
	}
}
