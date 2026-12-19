package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/agent-fox-dev/agentkit-go/core"
	agentmcp "github.com/agent-fox-dev/agentkit-go/mcp"
	"github.com/agent-fox-dev/agentkit-go/wire"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

const (
	initFrame  = `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"raw","version":"1"}}}`
	readyFrame = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
)

// session is the command serving mcp on pipes, with AgentKit's MCP client
// connected to it.
type session struct {
	cmd    *exec.Cmd
	conn   *agentmcp.ServerConnection
	stderr *bytes.Buffer
}

// startSession starts `codebox mcp` with args and connects to it.
func startSession(t *testing.T, args ...string) *session {
	t.Helper()
	return startSessionIn(t, testEnv(), args...)
}

// startSessionIn is startSession with the environment env.
func startSessionIn(t *testing.T, env []string, args ...string) *session {
	t.Helper()
	cmd := exec.Command(binary(t), append([]string{"mcp"}, args...)...)
	cmd.Env = env
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	s := &session{cmd: cmd, stderr: &bytes.Buffer{}}
	cmd.Stderr = s.stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	s.conn, err = agentmcp.Connect(context.Background(), agentmcp.ServerConfig{Name: "codebox", Timeout: time.Minute},
		agentmcp.NewPipeTransport(stdout, stdin, wire.Defaults()), agentmcp.ConnectionOptions{})
	if err != nil {
		t.Fatalf("connecting: %v; stderr %s", err, s.stderr)
	}
	return s
}

// call is the text of a tools/call result, and fails the test when the call
// is an error.
func (s *session) call(t *testing.T, name string, args map[string]any) string {
	t.Helper()
	text, isErr := s.try(t, name, args)
	if isErr {
		t.Fatalf("%s failed: %s", name, text)
	}
	return text
}

// try is the text of a tools/call result and whether the result is an error.
func (s *session) try(t *testing.T, name string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := s.conn.Call(context.Background(), name, args)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*agentmcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String(), res.IsError
}

func TestAHarnessSearchesEditsAndSearchesAgainInOneSession(t *testing.T) {
	// A checkout on a feature branch, as a harness edits one: origin's HEAD
	// is main, which is therefore protected.
	g := newGitRepo(t, sampleFiles()).remote("origin", "https://127.0.0.1:1/r.git").remoteHEAD("origin").
		branch("fix/x", nil).checkout("fix/x")
	dir := g.dir
	repo := g.reopen()
	ref := func(name string) plumbing.Hash {
		t.Helper()
		r, err := repo.Reference(plumbing.NewBranchReferenceName(name), true)
		if err != nil {
			t.Fatal(err)
		}
		return r.Hash()
	}
	oldHead, oldMain := ref("fix/x"), ref("main")
	s := startSessionIn(t, authorlessEnv("CODEBOX_AUTHOR_NAME=Session Author", "CODEBOX_AUTHOR_EMAIL=session@example.com"), "--dir", dir)
	list, err := s.conn.ListTools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range list {
		names = append(names, tl.Name)
	}
	if !slices.Equal(names, []string{"code_mode"}) {
		t.Fatalf("tools/list = %v, want [code_mode]", names)
	}
	var desc string
	for _, tl := range list {
		desc = tl.Description
	}
	want := wantTools(t, dir)
	var wantNames []string
	for _, tl := range want {
		wantNames = append(wantNames, tl.Name)
	}
	declaresExactly(t, desc, allTools(t, dir), wantNames)
	searches := slices.ContainsFunc(want, func(tl core.Tool) bool { return tl.Name == "code_search" })
	if searches {
		if got := s.call(t, "code_mode", map[string]any{"script": searchScript("needle")}); !strings.Contains(got, "a.go") {
			t.Fatalf("the first search did not find a.go:\n%s", got)
		}
	}
	// One script reads, edits, looks at the diff and commits.
	edit := `a = read_file(path="a.go")
b = read_file(path="b.go")
if is_error(a) or is_error(b):
    fail("reading a.go and b.go")
` + markScript + `
print(git_diff()["files"][0]["path"])
r = git_add(paths=["b.go"])
if is_error(r):
    fail(r.error + ": " + r.detail)
r = git_commit(message="edit b")
if is_error(r):
    fail(r.error + ": " + r.detail)
print(r["sha"])`
	out := strings.Fields(s.call(t, "code_mode", map[string]any{"script": edit}))
	if len(out) < 2 || out[0] != "b.go" || len(out[1]) != 40 {
		t.Fatalf("the editing script printed %q, want b.go and a SHA", out)
	}
	if searches {
		if got := s.call(t, "code_mode", map[string]any{"script": searchScript("fresh_marker")}); !strings.Contains(got, "b.go") {
			t.Fatalf("the search after the edit did not find b.go:\n%s", got)
		}
	}
	if err := s.conn.Close(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		_ = s.cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the command did not exit after the client closed")
	}
	if code := s.cmd.ProcessState.ExitCode(); code != 0 {
		t.Fatalf("exit %d after the client closed; stderr %s", code, s.stderr)
	}

	// fix/x moved by one commit holding the edit, by the operator's author;
	// main did not move and nothing is left uncommitted.
	repo = g.reopen()
	head := ref("fix/x")
	if head.String() != out[1] {
		t.Fatalf("fix/x is at %s, the script committed %s", head, out[1])
	}
	c, err := repo.CommitObject(head)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.ParentHashes) != 1 || c.ParentHashes[0] != oldHead {
		t.Errorf("the commit's parents are %v, want [%s]", c.ParentHashes, oldHead)
	}
	for _, sig := range []object.Signature{c.Author, c.Committer} {
		if sig.Name != "Session Author" || sig.Email != "session@example.com" {
			t.Errorf("signature %s <%s>, want Session Author <session@example.com>", sig.Name, sig.Email)
		}
	}
	f, err := c.File("b.go")
	if err != nil {
		t.Fatal(err)
	}
	if body, err := f.Contents(); err != nil || !strings.Contains(body, "fresh_marker") {
		t.Errorf("b.go in the commit lacks the edit: %v\n%s", err, body)
	}
	if got := ref("main"); got != oldMain {
		t.Errorf("main moved from %s to %s", oldMain, got)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if st, err := wt.Status(); err != nil || !st.IsClean() {
		t.Errorf("the checkout is not clean: %v\n%s", err, st)
	}
}

func TestAFrameThatBreaksTheWireLimitsEndsTheSessionWithoutQuotingIt(t *testing.T) {
	cmd := exec.Command(binary(t), "mcp", "--dir", sampleTree(t))
	cmd.Env = testEnv()
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = io.Discard, &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	bad := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read_file","arguments":{"secret_marker":"a","secret_marker":"b"}}}`
	go func() {
		for _, f := range []string{initFrame, readyFrame, bad} {
			if _, err := io.WriteString(stdin, f+"\n"); err != nil {
				return
			}
		}
	}()
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the session did not end on the rejected frame")
	}
	if code := cmd.ProcessState.ExitCode(); code != 1 {
		t.Fatalf("exit %d, want 1; stderr %s", code, stderr.String())
	}
	var own []string
	for _, l := range lines(stderr.String()) {
		if strings.HasPrefix(l, "codebox:") {
			own = append(own, l)
		}
	}
	if len(own) != 1 || !strings.HasPrefix(own[0], "codebox: mcp session ended: frame rejected: ") {
		t.Fatalf("the command's stderr lines = %q", own)
	}
	if strings.Contains(stderr.String(), "secret_marker") {
		t.Fatalf("stderr quotes the frame:\n%s", stderr.String())
	}
}

func TestASignalEndsTheCommandWithItsStatus(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX signals")
	}
	dir := sampleTree(t)
	sleep := `run_command(argv=["sleep", "30"])`
	req := scriptRequest(t, sleep)
	for _, c := range []struct {
		sig  os.Signal
		code int
	}{{syscall.SIGINT, 130}, {syscall.SIGTERM, 143}} {
		t.Run("mcp/"+c.sig.String(), func(t *testing.T) {
			s := startSession(t, "--dir", dir, "--allow", "sleep")
			go func() {
				_, _ = s.conn.Call(context.Background(), "code_mode", map[string]any{"script": sleep})
			}()
			time.Sleep(1500 * time.Millisecond) // the call has started its sleep
			if err := s.cmd.Process.Signal(c.sig); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() {
				_ = s.cmd.Wait()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(20 * time.Second):
				t.Fatal("the session outlived the signal")
			}
			if code := s.cmd.ProcessState.ExitCode(); code != c.code {
				t.Fatalf("exit %d, want %d; stderr %s", code, c.code, s.stderr)
			}
		})
		t.Run("call/"+c.sig.String(), func(t *testing.T) {
			p := start(t, testEnv(), "call", "--dir", dir, "--allow", "sleep", "--request", req)
			time.Sleep(1500 * time.Millisecond) // the call has started its sleep
			if err := p.cmd.Process.Signal(c.sig); err != nil {
				t.Fatal(err)
			}
			if code := p.wait(20 * time.Second); code != c.code {
				t.Fatalf("exit %d, want %d; stderr %s", code, c.code, p.stderr)
			}
			if p.stdout.Len() != 0 {
				t.Fatalf("stdout = %q, want nothing", p.stdout)
			}
		})
	}
}
