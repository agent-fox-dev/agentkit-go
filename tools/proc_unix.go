//go:build !windows

package tools

import (
	"fmt"
	"os/exec"
	"syscall"
)

// signalExitCode reports a signal-killed child as 128+signum, the convention
// every unix shell uses for $?. Go's ExitCode() returns -1 for the same case,
// which no shell script, CI matcher or human reads as "killed by SIGKILL".
func signalExitCode(ee *exec.ExitError) (int, bool) {
	ws, ok := ee.Sys().(syscall.WaitStatus)
	if !ok || !ws.Signaled() {
		return 0, false
	}
	return 128 + int(ws.Signal()), true
}

func resolveShell() (string, []string, error) {
	// Fixed ladder. $SHELL is deliberately not consulted: it names the user's
	// INTERACTIVE shell, and a command written for bash is not portable to
	// fish or nushell.
	if p, ok := lookPathAny("/bin/bash"); ok {
		return p, []string{"-c"}, nil
	}
	if p, ok := lookPathAny("bash"); ok {
		return p, []string{"-c"}, nil
	}
	if p, ok := lookPathAny("sh"); ok {
		return p, []string{"-c"}, nil
	}
	return "", nil, fmt.Errorf(
		"tools: no usable shell found (searched /bin/bash, bash on PATH, sh on PATH)")
}
