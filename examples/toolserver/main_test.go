package main

import (
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/agent-fox-dev/agentkit-go/internal/testutil"
)

func TestTheProgramDrivesTheCommandInBothModes(t *testing.T) {
	env := testutil.Environ("ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_OAUTH_TOKEN", "OPENROUTER_API_KEY")
	tmp := t.TempDir()
	env["TMPDIR"] = tmp
	res := testutil.GoRun(t, "", ".", env)
	if res.Exit != 0 {
		t.Fatalf("go run exited %d:\n%s\n%s", res.Exit, res.Stdout, res.Stderr)
	}
	if !slices.Contains(strings.Split(res.Stdout, "\n"), "codebox serves code_mode") {
		t.Errorf("no line is exactly %q:\n%s", "codebox serves code_mode", res.Stdout)
	}
	wants := []string{"call: code_mode read 3 files", "toolserver example completed successfully"}
	if runtime.GOOS == "windows" {
		wants = append(wants, "code_search is not served on this platform")
	} else {
		wants = append(wants,
			"session: code_search for needle found a.go",
			"session: after edit_file, code_search for fresh_marker found b.go")
	}
	for _, w := range wants {
		if !strings.Contains(res.Stdout, w) {
			t.Errorf("the output lacks %q:\n%s", w, res.Stdout)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(tmp, "codebox-toolserver-example-*")); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}
