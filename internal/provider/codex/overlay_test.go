package codex

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/orlenko/aiq/internal/overlay"
)

// The desktop app saves its state with a rename, which leaves a real file in
// the account home. It must stay there, not replace the real home's copy.
func TestTheDesktopAppsStateStaysWithItsAccount(t *testing.T) {
	real, home := t.TempDir(), t.TempDir()
	t.Setenv("CODEX_HOME", real)
	const name = ".codex-global-state.json"
	old := time.Now().Add(-time.Hour)
	for path, text := range map[string]string{filepath.Join(real, name): "own", filepath.Join(real, "config.toml"): "", filepath.Join(home, name): "account"} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	os.Chtimes(filepath.Join(real, name), old, old)
	newer := time.Now().Add(-time.Minute)
	os.Chtimes(filepath.Join(home, name), newer, newer)
	// A link from before the app's files were private goes.
	stale := filepath.Join(home, ".codex-global-state.sqlite")
	if err := os.Symlink(filepath.Join(real, ".codex-global-state.sqlite"), stale); err != nil {
		t.Fatal(err)
	}
	if _, err := overlay.Sync(OverlaySpec(home)); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{filepath.Join(real, name): "own", filepath.Join(home, name): "account"} {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Errorf("%s: %q, %v", path, got, err)
		}
	}
	if _, err := os.Lstat(stale); !os.IsNotExist(err) {
		t.Errorf("the old link is still there: %v", err)
	}
	if _, err := os.Readlink(filepath.Join(home, "config.toml")); err != nil {
		t.Errorf("config.toml is not shared: %v", err)
	}
}
