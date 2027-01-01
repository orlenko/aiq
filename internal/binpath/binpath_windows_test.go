package binpath

import (
	"debug/buildinfo"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func copyExe(t *testing.T, src, dir, name string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	dst := filepath.Join(dir, name)
	out, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	return dst
}

// A bare name finds name.exe through PATHEXT, and a copy of aiq under the CLI's name,
// which is what a Windows shim is, is never the CLI, wherever it sits on PATH.
func TestResolveOnWindows(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if info, err := buildinfo.ReadFile(self); err != nil || info.Main.Path != aiqModule {
		t.Skipf("the test binary does not record aiq's module (%v), so it cannot stand in for aiq", err)
	}
	root := t.TempDir()
	aiqCopyDir, realDir := filepath.Join(root, "stray"), filepath.Join(root, "bin")
	copyExe(t, self, aiqCopyDir, "codex.exe")
	// Any program that is not aiq stands in for the real CLI.
	real := copyExe(t, filepath.Join(os.Getenv("SystemRoot"), "System32", "PING.EXE"), realDir, "codex.exe")
	t.Setenv("PATHEXT", ".COM;.EXE;.BAT;.CMD")
	t.Setenv("PATH", strings.Join([]string{aiqCopyDir, realDir}, string(os.PathListSeparator)))
	got, err := Resolve("codex", "", filepath.Join(root, "shims"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(got, real) {
		t.Fatalf("got %s, want %s", got, real)
	}
	if got, err := Resolve("codex.exe", "", "", nil); err != nil || !strings.EqualFold(got, real) {
		t.Errorf("a name with its extension: %s, %v", got, err)
	}
}

// Windows compares paths without case: the shim directory is found on PATH whatever
// case either spells it in.
func TestWithoutDirIgnoresCaseOnWindows(t *testing.T) {
	root := t.TempDir()
	shims := filepath.Join(root, "Shims")
	if err := os.MkdirAll(shims, 0o755); err != nil {
		t.Fatal(err)
	}
	got := WithoutDir(strings.ToUpper(shims)+`;C:\other`, strings.ToLower(shims))
	if got != `C:\other` {
		t.Errorf("got %q", got)
	}
}
