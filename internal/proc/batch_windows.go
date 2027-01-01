//go:build windows

package proc

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

// Batch files.
//
// npm installs a CLI on Windows as a batch file (codex.cmd), and Windows runs a batch
// file through cmd.exe, which reads the command line a second time by its own rules:
// `&` and `|` start another command, `%NAME%` becomes a variable's value, `^` vanishes.
// The quoting Go applies is the C runtime's, which cmd.exe does not follow, so an
// argument such as `a&b` or a JSON value would be cut short or run as a command. So a
// batch file is started through cmd.exe by name, with a command line written for it.

// isBatch reports whether path is a file cmd.exe interprets.
func isBatch(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".cmd" || ext == ".bat"
}

// command is the process that runs path with argv (argv[0] is the program's name) and
// env. A batch file runs under cmd.exe with every argument quoted for it.
func command(path string, argv, env []string) (*exec.Cmd, error) {
	if !isBatch(path) {
		return &exec.Cmd{Path: path, Args: argv, Env: env}, nil
	}
	var args []string
	if len(argv) > 1 {
		args = argv[1:]
	}
	line, err := batchCommandLine(path, args)
	if err != nil {
		return nil, err
	}
	sys, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, fmt.Errorf("find cmd.exe: %w", err)
	}
	shell := filepath.Join(sys, "cmd.exe")
	return &exec.Cmd{Path: shell, Args: []string{shell}, Env: env,
		SysProcAttr: &syscall.SysProcAttr{CmdLine: line}}, nil
}

// batchCommandLine is the cmd.exe command line that runs script with args, each
// reaching the program the script starts as it was given.
//
// /d skips AutoRun commands, /e:ON turns on the extensions the percent rule below
// needs, /v:OFF keeps `!` literal. Inside the outer quotes each argument is quoted
// unless it is made only of characters cmd.exe leaves alone. A quote is doubled, and
// backslashes before a quote are doubled, which both cmd.exe and the C runtime's parser
// read as one quote. A percent sign is followed by `%cd:~,%`, an empty slice of the
// current directory, so no `%NAME%` is left for cmd.exe to expand. A line break cannot
// be passed through cmd.exe at all: it ends the command.
func batchCommandLine(script string, args []string) (string, error) {
	if strings.ContainsAny(script, "\"\r\n\x00") {
		return "", fmt.Errorf("cannot run the batch file %q: its path holds a quote or a line break", script)
	}
	var b strings.Builder
	b.WriteString(`cmd.exe /e:ON /v:OFF /d /c "`)
	b.WriteByte('"')
	b.WriteString(strings.ReplaceAll(script, "%", "%%cd:~,%"))
	b.WriteByte('"')
	for _, arg := range args {
		if strings.ContainsAny(arg, "\r\n\x00") {
			return "", fmt.Errorf("%s is a batch file, and Windows cannot pass it an argument that holds a line break; "+
				"put the text on one line, or pass it on standard input or in a file", filepath.Base(script))
		}
		b.WriteByte(' ')
		appendBatchArg(&b, arg)
	}
	b.WriteByte('"')
	return b.String(), nil
}

// batchBare are the ASCII symbols cmd.exe passes through unquoted.
const batchBare = `#$*+-./:?@\_`

func appendBatchArg(b *strings.Builder, arg string) {
	quote := arg == "" || strings.HasSuffix(arg, `\`)
	for _, r := range arg {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
		case r < 0x80 && !strings.ContainsRune(batchBare, r), r >= 0x80 && r < 0xa0:
			quote = true
		}
	}
	if quote {
		b.WriteByte('"')
	}
	backslashes := 0
	for _, r := range arg {
		switch r {
		case '\\':
			backslashes++
			b.WriteRune(r)
			continue
		case '"':
			b.WriteString(strings.Repeat(`\`, backslashes))
			b.WriteString(`""`)
		case '%':
			b.WriteString("%%cd:~,%")
		default:
			b.WriteRune(r)
		}
		backslashes = 0
	}
	if quote {
		b.WriteString(strings.Repeat(`\`, backslashes))
		b.WriteByte('"')
	}
}
