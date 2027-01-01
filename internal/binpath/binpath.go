// Package binpath finds the real provider CLI on PATH, skipping aiq's own
// shims, aiq itself, and any candidate the caller has already tried.
//
// Only PATH entries after the shim directory are candidates. A directory
// ahead of the shims either has no such command or holds the wrapper that
// the shell ran first and that delegated here; exec'ing it again would run
// it twice (an IDE wrapper that injects flags then rejects its own
// duplicates). Wrappers that sit after the shims and re-exec the bare
// command name are handled by the exec chain in cmd/aiq: each hop records
// the path it exec'd, and a re-entry into `aiq run` from the same pid
// resolves the next candidate that is not on that list.
package binpath

import (
	"debug/buildinfo"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// goos is the system aiq runs on; tests set it.
var goos = runtime.GOOS

// Resolve returns the preferred executable for name. configured (from the
// config file) is used unless it is excluded; otherwise PATH is walked from
// the entry after skipDir (from the start when skipDir is not on PATH),
// skipping skipDir, aiq itself, aiq's shim scripts and every path in exclude.
// On Windows the entries before skipDir are tried last.
func Resolve(name, configured, skipDir string, exclude []string) (string, error) {
	excluded := map[string]bool{}
	for _, e := range exclude {
		excluded[canon(e)] = true
	}
	if configured != "" && !excluded[canon(configured)] {
		if _, err := os.Stat(configured); err != nil {
			return "", fmt.Errorf("configured %s binary %s: %w", name, configured, err)
		}
		return configured, nil
	}
	self, _ := os.Executable()
	selfReal := canon(self)
	skipReal := canon(skipDir)
	dirs := filepath.SplitList(os.Getenv("PATH"))
	if skipReal != "" {
		for i, dir := range dirs {
			if dir != "" && canon(dir) == skipReal {
				before := dirs[:i]
				dirs = dirs[i+1:]
				if goos == "windows" {
					// Windows puts the machine's PATH before the user's, where the shims
					// are, so a CLI installed for the whole machine always comes before
					// them. It is the last choice rather than not found.
					dirs = append(slices.Clone(dirs), before...)
				}
				break
			}
		}
	}
	seenDir := map[string]bool{}
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		dirReal := canon(dir)
		if seenDir[dirReal] {
			continue
		}
		seenDir[dirReal] = true
		if skipReal != "" && dirReal == skipReal {
			continue
		}
		cand, ok := executableIn(dir, name)
		if !ok {
			continue
		}
		candReal := canon(cand)
		if selfReal != "" && candReal == selfReal {
			continue
		}
		if excluded[candReal] || excluded[canon(cand)] {
			continue
		}
		if isShim(cand) {
			continue
		}
		return cand, nil
	}
	return "", fmt.Errorf("%s not found on PATH (outside aiq's shims and %d wrapper(s) already tried); set providers.%s.binary in the config", name, len(exclude), name)
}

// WithoutDir returns a PATH value with every entry naming dir removed. A
// wrapper that starts the CLI by bare name must not reach aiq's shim: the
// shim would route a second time, and a wrapper that confines the CLI may
// not even be able to read it.
func WithoutDir(pathValue, dir string) string {
	if dir == "" {
		return pathValue
	}
	want := canon(dir)
	var keep []string
	for _, d := range filepath.SplitList(pathValue) {
		if d == "" || canon(d) == want {
			continue
		}
		keep = append(keep, d)
	}
	return strings.Join(keep, string(filepath.ListSeparator))
}

// executableIn returns the program name names in dir. On Unix that is the file of
// that name with an execute bit. Windows has no execute bit: a program is a file whose
// extension is listed in PATHEXT, so a bare name is tried with each of them in order,
// as the command interpreter does.
func executableIn(dir, name string) (string, bool) {
	if goos != "windows" {
		cand := filepath.Join(dir, name)
		info, err := os.Stat(cand)
		if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
			return "", false
		}
		return cand, true
	}
	for _, ext := range pathExts(name) {
		cand := filepath.Join(dir, name+ext)
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand, true
		}
	}
	return "", false
}

// pathExts lists the extensions to try after name on Windows: PATHEXT's, or none when
// name already ends in one of them.
func pathExts(name string) []string {
	v := os.Getenv("PATHEXT")
	if v == "" {
		v = ".COM;.EXE;.BAT;.CMD"
	}
	var exts []string
	for _, e := range strings.Split(strings.ToLower(v), ";") {
		if e == "" {
			continue
		}
		if !strings.HasPrefix(e, ".") {
			e = "." + e
		}
		if strings.HasSuffix(strings.ToLower(name), e) {
			return []string{""}
		}
		exts = append(exts, e)
	}
	return exts
}

// canon is p as aiq compares paths: links resolved and absolute, and on Windows, whose
// file names ignore case, lower-cased.
func canon(p string) string {
	if p == "" {
		return ""
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = p
	}
	if goos == "windows" {
		abs = strings.ToLower(abs)
	}
	return abs
}

// isShim detects a script that execs aiq (our own shim, or a copy of it). On Windows
// a shim is a copy of the aiq executable (see cmd/aiq/shim.go), told apart by the
// module path Go records in every binary it builds.
func isShim(path string) bool {
	if goos == "windows" && strings.EqualFold(filepath.Ext(path), ".exe") {
		info, err := buildinfo.ReadFile(path)
		return err == nil && info.Main.Path == aiqModule
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 512)
	n, _ := f.Read(buf)
	head := string(buf[:n])
	if !strings.HasPrefix(head, "#!") {
		return false
	}
	return strings.Contains(head, "aiq run ") || strings.Contains(head, "AIQ_SHIM")
}

// aiqModule is aiq's Go module path, which every aiq binary records.
const aiqModule = "github.com/orlenko/aiq"

// WithDirFirst returns a PATH value that begins with dir, dropping any other
// occurrence of it. Resolve only considers entries after the shim directory,
// so a PATH that buries the shims mid-list — a service environment merged
// from several sources — hides every provider CLI that sits ahead of them.
func WithDirFirst(pathValue, dir string) string {
	if dir == "" {
		return pathValue
	}
	rest := WithoutDir(pathValue, dir)
	if rest == "" {
		return dir
	}
	return dir + string(filepath.ListSeparator) + rest
}
