package main

import (
	"bytes"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/agent-fox-dev/agentkit-go/internal/testutil"
)

// versionScript is the script the image workflow runs for the version.
var versionScript = filepath.Join("..", "..", ".github", "scripts", "image-version.sh")

func TestTheImageVersionComesFromThePrefixedTag(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the release workflow runs the script with bash on Linux")
	}
	for _, tool := range []string{"git", "bash"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not on PATH")
		}
	}
	testutil.Hermetic(t)
	script, err := filepath.Abs(versionScript)
	if err != nil {
		t.Fatal(err)
	}
	git := func(t *testing.T, dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=R", "-c", "user.email=r@x", "-c", "commit.gpgsign=false",
			"-c", "tag.gpgsign=false", "-c", "init.defaultBranch=main"}, args...)...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	for _, c := range []struct {
		name      string
		onA, onB  []string
		prefix    string
		version   string // "<B>" stands for B's short SHA
		isRelease string
	}{
		{"the prefixed tag among others on HEAD", nil, []string{"v0.12.0", "codesearch/v0.12.0", "cmd/codebox/v0.12.0"}, "cmd/codebox/", "0.12.0", "true"},
		{"a prefixed tag behind HEAD", []string{"cmd/codebox/v0.11.0"}, []string{"v0.12.0"}, "cmd/codebox/", "0.11.0-1-g<B>", "false"},
		{"no tag with a prefix", nil, nil, "cmd/codebox/", "<B>", "false"},
		{"a tag on HEAD without a prefix", nil, []string{"v0.12.0"}, "", "0.12.0", "true"},
		{"a tag behind HEAD without a prefix", []string{"v0.11.0"}, nil, "", "0.11.0-1-g<B>", "false"},
		{"other modules' tags on HEAD", []string{"cmd/codebox/v0.11.0"}, []string{"v0.12.0", "codesearch/v0.13.0"}, "cmd/codebox/", "0.11.0-1-g<B>", "false"},
		{"no tag without a prefix", nil, nil, "", "<B>", "false"},
		{"another module's tag without a prefix", nil, []string{"codesearch/v0.13.0"}, "", "codesearch/v0.13.0", "true"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			git(t, dir, "init", "-q")
			git(t, dir, "commit", "-q", "--allow-empty", "-m", "A")
			for _, tag := range c.onA {
				git(t, dir, "tag", tag)
			}
			git(t, dir, "commit", "-q", "--allow-empty", "-m", "B")
			for _, tag := range c.onB {
				git(t, dir, "tag", tag)
			}
			args := []string{script}
			if c.prefix != "" {
				args = append(args, c.prefix)
			}
			cmd := exec.Command("bash", args...)
			cmd.Dir = dir
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("image-version.sh: %v; stderr %s", err, stderr.String())
			}
			want := "version=" + strings.ReplaceAll(c.version, "<B>", git(t, dir, "rev-parse", "--short", "HEAD")) +
				"\nis_release=" + c.isRelease + "\n"
			if stdout.String() != want {
				t.Errorf("stdout = %q, want %q", stdout.String(), want)
			}
		})
	}
}
