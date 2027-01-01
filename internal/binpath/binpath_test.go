package binpath

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeExec(t *testing.T, dir, name, body string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if goos == "windows" {
		name += ".cmd" // Windows finds a program by its PATHEXT extension
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// A PATH with a wrapper ahead of the shims, the shims, then the real CLI:
// the shape an IDE terminal produces when it prepends its own shim dir.
func TestResolveStartsAfterShimDir(t *testing.T) {
	root := t.TempDir()
	wrapperDir := filepath.Join(root, "ide")
	shimDir := filepath.Join(root, "shims")
	realDir := filepath.Join(root, "bin")
	writeExec(t, wrapperDir, "codex", "#!/bin/sh\nexec codex \"$@\"\n")
	writeExec(t, shimDir, "codex", "#!/bin/sh\n# AIQ_SHIM\nexec aiq run codex -- \"$@\"\n")
	real := writeExec(t, realDir, "codex", "#!/bin/sh\necho real\n")

	t.Setenv("PATH", strings.Join([]string{wrapperDir, shimDir, realDir}, string(os.PathListSeparator)))
	got, err := Resolve("codex", "", shimDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got != real {
		t.Fatalf("wrapper ahead of the shims must not be a candidate: got %s, want %s", got, real)
	}
}

// Windows puts the machine's PATH before the user's, where the shims are, so a CLI
// installed for the whole machine comes before them. It is found there, after any CLI that
// follows the shims.
func TestResolveFindsAMachineWideCLIOnWindows(t *testing.T) {
	old := goos
	goos = "windows"
	t.Cleanup(func() { goos = old })
	t.Setenv("PATHEXT", ".EXE;.CMD")
	root := t.TempDir()
	machineDir := filepath.Join(root, "machine")
	shimDir := filepath.Join(root, "shims")
	userDir := filepath.Join(root, "user")
	machine := writeExec(t, machineDir, "codex", "@echo machine\n")
	if err := os.MkdirAll(shimDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", strings.Join([]string{machineDir, shimDir, userDir}, string(os.PathListSeparator)))
	if got, err := Resolve("codex", "", shimDir, nil); err != nil || got != machine {
		t.Fatalf("only on the machine's PATH: got %s, %v, want %s", got, err, machine)
	}
	user := writeExec(t, userDir, "codex", "@echo user\n")
	if got, err := Resolve("codex", "", shimDir, nil); err != nil || got != user {
		t.Fatalf("on both: got %s, %v, want %s", got, err, user)
	}
}

// A wrapper after the shims is the next hop; once excluded by the chain the
// real CLI follows.
func TestResolveWrapperAfterShimDir(t *testing.T) {
	root := t.TempDir()
	shimDir := filepath.Join(root, "shims")
	wrapperDir := filepath.Join(root, "ide")
	realDir := filepath.Join(root, "bin")
	writeExec(t, shimDir, "codex", "#!/bin/sh\n# AIQ_SHIM\nexec aiq run codex -- \"$@\"\n")
	wrapper := writeExec(t, wrapperDir, "codex", "#!/bin/sh\nexec codex \"$@\"\n")
	real := writeExec(t, realDir, "codex", "#!/bin/sh\necho real\n")

	t.Setenv("PATH", strings.Join([]string{shimDir, wrapperDir, realDir}, string(os.PathListSeparator)))
	got, err := Resolve("codex", "", shimDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got != wrapper {
		t.Fatalf("first hop after the shims: got %s, want %s", got, wrapper)
	}
	got, err = Resolve("codex", "", shimDir, []string{wrapper})
	if err != nil {
		t.Fatal(err)
	}
	if got != real {
		t.Fatalf("after excluding the wrapper: got %s, want %s", got, real)
	}
}

// Without the shim dir on PATH (aiq invoked directly) the whole PATH is
// walked; a copy of the shim script elsewhere is still skipped.
func TestResolveWithoutShimDirOnPath(t *testing.T) {
	root := t.TempDir()
	shimDir := filepath.Join(root, "shims")
	copyDir := filepath.Join(root, "copies")
	realDir := filepath.Join(root, "bin")
	writeExec(t, copyDir, "codex", "#!/bin/sh\n# AIQ_SHIM copy\nexec aiq run codex -- \"$@\"\n")
	real := writeExec(t, realDir, "codex", "#!/bin/sh\necho real\n")

	t.Setenv("PATH", strings.Join([]string{copyDir, realDir}, string(os.PathListSeparator)))
	got, err := Resolve("codex", "", shimDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got != real {
		t.Fatalf("got %s, want %s", got, real)
	}
}

// The shim dir listed twice: the walk starts after the first occurrence.
func TestResolveShimDirRepeated(t *testing.T) {
	root := t.TempDir()
	wrapperDir := filepath.Join(root, "ide")
	shimDir := filepath.Join(root, "shims")
	realDir := filepath.Join(root, "bin")
	writeExec(t, wrapperDir, "codex", "#!/bin/sh\nexec codex \"$@\"\n")
	writeExec(t, shimDir, "codex", "#!/bin/sh\n# AIQ_SHIM\nexec aiq run codex -- \"$@\"\n")
	real := writeExec(t, realDir, "codex", "#!/bin/sh\necho real\n")

	t.Setenv("PATH", strings.Join([]string{wrapperDir, shimDir, realDir, shimDir}, string(os.PathListSeparator)))
	got, err := Resolve("codex", "", shimDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got != real {
		t.Fatalf("got %s, want %s", got, real)
	}
}

func TestWithoutDir(t *testing.T) {
	sep := string(os.PathListSeparator)
	root := t.TempDir()
	shims := filepath.Join(root, "shims")
	other := filepath.Join(root, "bin")
	if err := os.MkdirAll(shims, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}

	// Every occurrence goes, including a trailing-slash spelling of it.
	got := WithoutDir(strings.Join([]string{shims, other, shims + "/"}, sep), shims)
	if got != other {
		t.Fatalf("got %q, want %q", got, other)
	}
	// A PATH without the directory is returned intact.
	if got := WithoutDir(other, shims); got != other {
		t.Fatalf("got %q, want %q", got, other)
	}
	// An empty directory is a no-op, and empty entries are dropped.
	if got := WithoutDir(other+sep, ""); got != other+sep {
		t.Fatalf("empty dir must not rewrite: %q", got)
	}
	// Removing the only entry leaves an empty PATH rather than a stray sep.
	if got := WithoutDir(shims, shims); got != "" {
		t.Fatalf("got %q, want empty", got)
	}
}

// The shape a service environment produces: the shims land behind the real
// binary directories, so the walk after them finds nothing. WithDirFirst is
// what the daemon applies before resolving.
func TestWithDirFirstUnburiesTheShims(t *testing.T) {
	sep := string(os.PathListSeparator)
	root := t.TempDir()
	shimDir := filepath.Join(root, "shims")
	realDir := filepath.Join(root, "bin")
	writeExec(t, shimDir, "codex", "#!/bin/sh\n# AIQ_SHIM\nexec aiq run codex -- \"$@\"\n")
	real := writeExec(t, realDir, "codex", "#!/bin/sh\necho real\n")

	buried := strings.Join([]string{realDir, shimDir}, sep)
	t.Setenv("PATH", buried)
	got, err := Resolve("codex", "", shimDir, nil)
	if goos == "windows" { // entries before the shims are the last choice there
		if err != nil || got != real {
			t.Fatalf("buried shims: got %s, %v, want %s", got, err, real)
		}
	} else if err == nil {
		t.Fatal("nothing follows the shims, so resolution must fail")
	}

	fixed := WithDirFirst(buried, shimDir)
	if want := strings.Join([]string{shimDir, realDir}, sep); fixed != want {
		t.Fatalf("got %q, want %q", fixed, want)
	}
	t.Setenv("PATH", fixed)
	got, err = Resolve("codex", "", shimDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got != real {
		t.Fatalf("got %s, want %s", got, real)
	}

	// Already first, or absent: still exactly one leading entry.
	if got := WithDirFirst(fixed, shimDir); got != fixed {
		t.Fatalf("got %q, want %q", got, fixed)
	}
	if got := WithDirFirst(realDir, shimDir); got != shimDir+sep+realDir {
		t.Fatalf("got %q, want the shims prepended", got)
	}
	if got := WithDirFirst(realDir, ""); got != realDir {
		t.Fatal("an empty dir must not rewrite the PATH")
	}
}
