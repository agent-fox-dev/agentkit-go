package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// readOnlyDir makes dir mode 0555 until the test ends.
func readOnlyDir(t *testing.T, dir string) string {
	t.Helper()
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	return dir
}

// runMode runs codebox in mode with env and args as each mode needs them to
// start: call with a valid request, serve on a free loopback port and mcp
// with stdin held open. It fails the test when codebox runs past ten seconds.
func runMode(t *testing.T, mode string, env []string, args ...string) result {
	t.Helper()
	full := append([]string{mode}, args...)
	switch mode {
	case "call":
		full = append(full, "--request", scriptRequest(t, `print("x")`))
	case "serve":
		full = append(full, "--listen", "127.0.0.1:0")
	}
	cmd := exec.Command(binary(t), full...)
	cmd.Env = env
	stdin, keep, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = keep.Close() }()
	cmd.Stdin = stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = stdin.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err = <-done:
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("codebox %s ran past ten seconds (%v); stderr:\n%s", mode, <-done, stderr.String())
	}
	res := result{stdout: stdout.String(), stderr: stderr.String()}
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		res.exit = ee.ExitCode()
	case err != nil:
		t.Fatalf("running codebox %s: %v", mode, err)
	}
	return res
}

func TestAnUnwritablePathIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory modes do not stop writes on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("root writes a directory of mode 0555")
	}
	r := newCloneRemote(t)
	for _, c := range []struct {
		name string
		// setup returns the extra environment, the flags and the directory
		// the refusal must name.
		setup func(t *testing.T) (env, args []string, path string)
		// clones is whether the row names a clone, which must not reach the
		// remote.
		clones bool
	}{
		{"an unwritable temporary directory", func(t *testing.T) ([]string, []string, string) {
			tmp := readOnlyDir(t, t.TempDir())
			return []string{"TMPDIR=" + tmp}, []string{"--dir", sampleTree(t)}, tmp
		}, false},
		{"an unwritable temporary directory with --read-only", func(t *testing.T) ([]string, []string, string) {
			tmp := readOnlyDir(t, t.TempDir())
			return []string{"TMPDIR=" + tmp}, []string{"--dir", sampleTree(t), "--read-only"}, tmp
		}, false},
		{"an unwritable --dir", func(t *testing.T) ([]string, []string, string) {
			dir := readOnlyDir(t, sampleTree(t))
			return nil, []string{"--dir", dir}, dir
		}, false},
		{"a clone into a missing --dir under an unwritable parent", func(t *testing.T) ([]string, []string, string) {
			dir := filepath.Join(readOnlyDir(t, t.TempDir()), "repo")
			return nil, r.args(dir), dir
		}, true},
		{"a clone into an empty unwritable --dir", func(t *testing.T) ([]string, []string, string) {
			dir := readOnlyDir(t, t.TempDir())
			return nil, r.args(dir), dir
		}, true},
		{"a clone with --read-only into a missing --dir under an unwritable parent", func(t *testing.T) ([]string, []string, string) {
			dir := filepath.Join(readOnlyDir(t, t.TempDir()), "repo")
			return nil, append(r.args(dir), "--read-only"), dir
		}, true},
	} {
		for _, mode := range []string{"tools", "mcp", "call", "serve"} {
			t.Run(c.name+"/"+mode, func(t *testing.T) {
				env, args, path := c.setup(t)
				idx := filepath.Join(t.TempDir(), "idx")
				before := r.Requests()
				res := runMode(t, mode, testEnv(env...), append(args, "--index-dir", idx)...)
				want := "codebox: " + filepath.Clean(path) + " cannot be written: "
				if res.exit != 1 || len(lines(res.stderr)) != 1 || !strings.HasPrefix(res.stderr, want) {
					t.Fatalf("exit %d, stderr %q; want 1 and the one line %q…", res.exit, res.stderr, want)
				}
				if res.stdout != "" {
					t.Errorf("stdout = %q, want nothing", res.stdout)
				}
				if strings.Contains(res.stderr, servingLine) {
					t.Error("codebox served")
				}
				if _, err := os.Stat(idx); err == nil {
					t.Error("the index directory was made")
				}
				if c.clones && r.Requests() != before {
					t.Errorf("the remote saw %d requests, want none", r.Requests()-before)
				}
			})
		}
	}

	t.Run("an unwritable --dir with --read-only is served", func(t *testing.T) {
		dir := readOnlyDir(t, sampleTree(t))
		res := run(t, "tools", "--dir", dir, "--read-only")
		if res.exit != 0 {
			t.Fatalf("exit %d, stderr %q", res.exit, res.stderr)
		}
		if names := listedNames(t, res.stdout); !slices.Equal(names, []string{"code_mode"}) {
			t.Errorf("tools listed %v, want code_mode alone", names)
		}
	})
}
