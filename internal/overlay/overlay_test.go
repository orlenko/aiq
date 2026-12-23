package overlay

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orlenko/aiq/internal/filelock"
)

var old = time.Now().Add(-time.Minute)

func write(t *testing.T, path, data string, mtime time.Time) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o700)
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(path, mtime, mtime)
}

func setup(t *testing.T) (real, over string) {
	t.Helper()
	root := t.TempDir()
	real = filepath.Join(root, "real")
	over = filepath.Join(root, "over")
	os.MkdirAll(filepath.Join(real, "projects"), 0o700)
	write(t, filepath.Join(real, "settings.json"), `{"a":1}`, old)
	write(t, filepath.Join(real, "auth.json"), `real-secret`, old)
	write(t, filepath.Join(real, ".DS_Store"), `junk`, old)
	return real, over
}

func TestSyncLinksEverythingButExcluded(t *testing.T) {
	real, over := setup(t)
	spec := Spec{Real: real, Overlay: over, Exclude: []string{"auth.json"}, SkipPrefixes: []string{".DS_Store", ".aiq-"}}
	rep, err := Sync(spec)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Linked) != 2 {
		t.Fatalf("linked %v", rep.Linked)
	}
	for _, name := range []string{"settings.json", "projects"} {
		target, err := os.Readlink(filepath.Join(over, name))
		if err != nil || target != filepath.Join(real, name) {
			t.Fatalf("%s: %v %s", name, err, target)
		}
	}
	if _, err := os.Lstat(filepath.Join(over, "auth.json")); !os.IsNotExist(err) {
		t.Fatal("excluded auth.json must not be linked")
	}
	if _, err := os.Lstat(filepath.Join(over, ".DS_Store")); !os.IsNotExist(err) {
		t.Fatal("skipped entry must not be linked")
	}
	rep, _ = Sync(spec)
	if rep.Changed() {
		t.Fatalf("second sync changed something: %+v", rep)
	}
}

func TestSyncUnlinksNewlyExcludedName(t *testing.T) {
	real, over := setup(t)
	os.MkdirAll(filepath.Join(real, "app-server-daemon"), 0o700)
	Sync(Spec{Real: real, Overlay: over, Exclude: []string{"auth.json"}})
	if _, err := os.Readlink(filepath.Join(over, "app-server-daemon")); err != nil {
		t.Fatalf("precondition: %v", err)
	}
	spec := Spec{Real: real, Overlay: over, Exclude: []string{"auth.json", "app-server-daemon"}}
	rep, err := Sync(spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(over, "app-server-daemon")); !os.IsNotExist(err) {
		t.Fatalf("stale link kept (removed %v)", rep.Removed)
	}
	if _, err := os.Stat(filepath.Join(real, "app-server-daemon")); err != nil {
		t.Fatal("real directory must survive")
	}
	// A private copy the CLI creates afterwards is left alone.
	os.MkdirAll(filepath.Join(over, "app-server-daemon"), 0o700)
	write(t, filepath.Join(over, "auth.json"), "mine", old)
	Sync(spec)
	if info, err := os.Lstat(filepath.Join(over, "app-server-daemon")); err != nil || !info.IsDir() {
		t.Fatalf("private directory disturbed: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(over, "auth.json")); string(data) != "mine" {
		t.Fatal("private credential disturbed")
	}
}

func TestSyncAdoptsNewFileAndKeepsBackups(t *testing.T) {
	real, over := setup(t)
	spec := Spec{Real: real, Overlay: over, Exclude: []string{"auth.json"}, SkipPrefixes: []string{".aiq-"}}
	Sync(spec)
	// The CLI wrote a brand-new file into the overlay.
	write(t, filepath.Join(over, "history.jsonl"), "h", old)
	// The CLI replaced a symlink with a newer real file (rename-over write).
	os.Remove(filepath.Join(over, "settings.json"))
	write(t, filepath.Join(over, "settings.json"), `{"a":2}`, old.Add(30*time.Second))

	rep, err := Sync(spec)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Adopted) != 2 {
		t.Fatalf("adopted %v (warnings %v)", rep.Adopted, rep.Warnings)
	}
	if data, _ := os.ReadFile(filepath.Join(real, "history.jsonl")); string(data) != "h" {
		t.Fatal("new file was not moved into the real home")
	}
	if data, _ := os.ReadFile(filepath.Join(real, "settings.json")); string(data) != `{"a":2}` {
		t.Fatalf("newer overlay copy should replace real: %s", data)
	}
	if data, _ := os.ReadFile(filepath.Join(real, "settings.json.aiq-bak")); string(data) != `{"a":1}` {
		t.Fatalf("displaced real copy must be kept: %q", data)
	}
	for _, name := range []string{"history.jsonl", "settings.json"} {
		if info, err := os.Lstat(filepath.Join(over, name)); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("%s should be a symlink again", name)
		}
	}

	// An older overlay copy is kept as a backup, and the previous backup rotates.
	os.Remove(filepath.Join(over, "settings.json"))
	write(t, filepath.Join(over, "settings.json"), `old`, old.Add(-time.Hour))
	rep, _ = Sync(spec)
	if len(rep.Replaced) != 1 {
		t.Fatalf("replaced %v", rep.Replaced)
	}
	if data, _ := os.ReadFile(filepath.Join(real, "settings.json")); string(data) != `{"a":2}` {
		t.Fatalf("real copy must survive: %s", data)
	}
	if data, _ := os.ReadFile(filepath.Join(real, "settings.json.aiq-bak")); string(data) != `old` {
		t.Fatalf("older overlay copy must be kept: %q", data)
	}
	if data, _ := os.ReadFile(filepath.Join(real, "settings.json.aiq-bak.1")); string(data) != `{"a":1}` {
		t.Fatalf("previous backup must rotate: %q", data)
	}
}

// Two overlays each created the same directory before the real home had it.
func TestSyncMergesDirectoriesInsteadOfDeleting(t *testing.T) {
	real, over := setup(t)
	spec := Spec{Real: real, Overlay: over}
	Sync(spec)
	other := filepath.Join(filepath.Dir(real), "over2")
	spec2 := Spec{Real: real, Overlay: other}
	Sync(spec2)

	write(t, filepath.Join(over, "session-env", "a.json"), "A", old)
	write(t, filepath.Join(other, "session-env", "b.json"), "B", old)
	write(t, filepath.Join(other, "session-env", "sub", "c.json"), "C", old)

	if rep, _ := Sync(spec); len(rep.Adopted) != 1 {
		t.Fatalf("first overlay should adopt the dir: %+v", rep)
	}
	rep, _ := Sync(spec2)
	if len(rep.Merged) != 1 || len(rep.Warnings) != 0 {
		t.Fatalf("second overlay should merge: %+v", rep)
	}
	for _, f := range []string{"a.json", "b.json", "sub/c.json"} {
		if _, err := os.Stat(filepath.Join(real, "session-env", f)); err != nil {
			t.Fatalf("%s lost in merge", f)
		}
	}
	if info, err := os.Lstat(filepath.Join(other, "session-env")); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("merged dir should be a symlink now")
	}
}

func TestSyncLeavesScratchAndFreshFilesAlone(t *testing.T) {
	real, over := setup(t)
	spec := Spec{Real: real, Overlay: over, Extra: map[string]string{".claude.json": filepath.Join(filepath.Dir(real), ".claude.json")}}
	Sync(spec)
	write(t, filepath.Join(over, ".claude.json.tmp.123.abc"), "x", old)
	write(t, filepath.Join(over, ".claude.json.lock"), "x", old)
	write(t, filepath.Join(over, "fresh.json"), "x", time.Now())
	rep, _ := Sync(spec)
	if rep.Changed() {
		t.Fatalf("scratch/fresh files must not move: %+v", rep)
	}
	for _, name := range []string{".claude.json.tmp.123.abc", ".claude.json.lock", "fresh.json"} {
		if info, err := os.Lstat(filepath.Join(over, name)); err != nil || info.Mode()&os.ModeSymlink != 0 {
			t.Fatalf("%s should still be a real file in the overlay", name)
		}
	}
	// An Extra entry created in the overlay is adopted to the Extra target.
	write(t, filepath.Join(over, ".claude.json"), `{}`, old)
	rep, _ = Sync(spec)
	if len(rep.Adopted) != 1 {
		t.Fatalf("%+v", rep)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(real), ".claude.json")); err != nil {
		t.Fatal("extra should land at its target, not inside the real home")
	}
}

func TestSyncExtraAndDangling(t *testing.T) {
	real, over := setup(t)
	extra := filepath.Join(filepath.Dir(real), ".claude.json")
	write(t, extra, `{}`, old)
	spec := Spec{Real: real, Overlay: over, Extra: map[string]string{".claude.json": extra}}
	Sync(spec)
	if target, _ := os.Readlink(filepath.Join(over, ".claude.json")); target != extra {
		t.Fatalf("extra not linked: %s", target)
	}
	os.Remove(filepath.Join(real, "settings.json"))
	rep, _ := Sync(spec)
	if len(rep.Removed) != 1 || rep.Removed[0] != "settings.json" {
		t.Fatalf("dangling link should be removed: %+v", rep)
	}
}

func TestSeed(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.json")
	dst := filepath.Join(dir, "dst.json")
	write(t, src, `{"k":1}`, old)
	if err := Seed(src, dst); err != nil {
		t.Fatal(err)
	}
	write(t, src, `{"k":2}`, old)
	Seed(src, dst)
	if data, _ := os.ReadFile(dst); string(data) != `{"k":1}` {
		t.Fatalf("seed must not overwrite: %s", data)
	}
	if err := Seed(filepath.Join(dir, "missing"), filepath.Join(dir, "x")); err != nil {
		t.Fatal("missing source is not an error")
	}
}

// A sync that cannot get the lock must give up and say so. It used to block
// on LOCK_EX forever, which showed up as a launch that printed nothing at all:
// the caller reports the account it chose only after Sync returns.
func TestSyncGivesUpWhenTheLockIsHeld(t *testing.T) {
	real, over := t.TempDir(), t.TempDir()
	locks := t.TempDir()
	spec := Spec{Real: real, Overlay: over, LockDir: locks}

	held, err := lock(spec)
	if err != nil {
		t.Fatal(err)
	}
	defer held()

	// Second holder: same spec, lock already taken.
	f, err := os.OpenFile(filepath.Join(locks,
		strings.ReplaceAll(strings.Trim(over, string(filepath.Separator)), string(filepath.Separator), "_")+".sync.lock"),
		os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	start := time.Now()
	err = filelock.WaitExclusive(f, 300*time.Millisecond)
	if err == nil {
		t.Fatal("WaitExclusive took a lock that was already held")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("WaitExclusive blocked for %s; it must give up at the deadline", elapsed)
	}
}

// A user may keep the real settings file as a symlink into their dotfiles.
// It is refused, not moved, and the backups that are there stay: they used
// to shift out one per launch.
func TestSyncKeepsBackupsOfASymlinkedFile(t *testing.T) {
	real, over := setup(t)
	target := filepath.Join(t.TempDir(), "settings.json")
	write(t, target, "dotfiles", old.Add(-time.Hour))
	path := filepath.Join(real, "settings.json")
	os.Remove(path)
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for i, name := range []string{".aiq-bak", ".aiq-bak.1", ".aiq-bak.2", ".aiq-bak.3"} {
		want[path+name] = string(rune('a' + i))
		write(t, path+name, want[path+name], old)
	}
	write(t, filepath.Join(over, "settings.json"), "newer", old)
	for i := 0; i < 2; i++ {
		if _, err := Sync(Spec{Real: real, Overlay: over}); err != nil {
			t.Fatal(err)
		}
	}
	for name, data := range want {
		if got, _ := os.ReadFile(name); string(got) != data {
			t.Errorf("%s holds %q, want %q", filepath.Base(name), got, data)
		}
	}
	if got, _ := os.ReadFile(target); string(got) != "dotfiles" {
		t.Errorf("the dotfiles copy holds %q", got)
	}
}
