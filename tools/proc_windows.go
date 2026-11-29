//go:build windows

package tools

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// signalExitCode never claims a signal on Windows: a wait status there carries
// none, and tool output must not report what it cannot observe. A tree killed
// by taskkill reports the exit code Windows assigns it.
func signalExitCode(*exec.ExitError) (int, bool) { return 0, false }

func resolveShell() (string, []string, error) {
	// Git Bash, or a hard error naming what was searched. Never cmd.exe: the
	// grammar differs so completely that a command written for bash does not
	// fail loudly there, it does something else.
	var candidates []string
	for _, pf := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)")} {
		if pf != "" {
			candidates = append(candidates, filepath.Join(pf, "Git", "bin", "bash.exe"))
		}
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c, []string{"-c"}, nil
		}
	}
	if p, ok := lookPathAny("bash.exe", "bash"); ok {
		return p, []string{"-c"}, nil
	}
	return "", nil, fmt.Errorf(
		"tools: no bash-family shell found on Windows. Searched: %v, and bash.exe on PATH. "+
			"Install Git for Windows. cmd.exe is deliberately not used: its grammar differs "+
			"enough that a bash command does not fail loudly there, it does something else.",
		candidates)
}
