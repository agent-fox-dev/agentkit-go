package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/agent-fox-dev/agentkit-go/internal/testutil"
	"github.com/agent-fox-dev/agentkit-go/mcpserve"
)

// servingLine begins the line codebox serve writes once it listens.
const servingLine = "codebox serve: serving MCP at "

// syncBuffer is a buffer the command writes while the test reads it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// serving is a running `codebox serve`, and where it serves.
type serving struct {
	cmd    *exec.Cmd
	stderr *syncBuffer
	url    string
	done   chan struct{}
}

// startServe starts `codebox serve --listen 127.0.0.1:0` with env and the
// further args, and waits until it says where it serves.
func startServe(t *testing.T, env []string, args ...string) *serving {
	t.Helper()
	cmd := exec.Command(binary(t), append([]string{"serve", "--listen", "127.0.0.1:0"}, args...)...)
	cmd.Env = env
	s := &serving{cmd: cmd, stderr: &syncBuffer{}, done: make(chan struct{})}
	cmd.Stderr = s.stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		_ = cmd.Wait()
		close(s.done)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-s.done
	})
	testutil.Within(30*time.Second, func() bool {
		for _, l := range lines(s.stderr.String()) {
			if u, ok := strings.CutPrefix(l, servingLine); ok {
				s.url = u
				return true
			}
		}
		return s.exitWithin(0) != -1
	})
	if s.url == "" {
		t.Fatalf("codebox serve did not say where it serves; stderr:\n%s", s.stderr)
	}
	return s
}

// exitWithin is the command's exit code once it exits, waiting at most d, or
// -1 when it is still running.
func (s *serving) exitWithin(d time.Duration) int {
	select {
	case <-s.done:
		return s.cmd.ProcessState.ExitCode()
	case <-time.After(d):
		return -1
	}
}

// bearer adds "Authorization: Bearer <token>" to every request, or nothing
// when it is empty.
type bearer string

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	if b != "" {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "Bearer "+string(b))
	}
	return http.DefaultTransport.RoundTrip(r)
}

// connect connects the MCP SDK's client to url with token, retrying for up
// to 5 s while the one session the server serves is still taken.
func connect(t *testing.T, url, token string) *sdk.ClientSession {
	t.Helper()
	var cs *sdk.ClientSession
	var err error
	if !testutil.Within(5*time.Second, func() bool {
		c := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil)
		cs, err = c.Connect(context.Background(), &sdk.StreamableClientTransport{Endpoint: url, HTTPClient: &http.Client{Transport: bearer(token)}, MaxRetries: -1}, nil)
		return err == nil
	}) {
		t.Fatalf("connecting to %s: %v", url, err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// listed are the names of the tools the session lists.
func listed(t *testing.T, cs *sdk.ClientSession) []string {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range res.Tools {
		names = append(names, tl.Name)
	}
	return names
}

// runScript runs a code_mode script in the session and returns the text of
// its result.
func runScript(t *testing.T, cs *sdk.ClientSession, script string) string {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: "code_mode", Arguments: map[string]any{"script": script}})
	if err != nil {
		t.Fatalf("code_mode: %v", err)
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*sdk.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

// initStatus is the status of an initialize POST to url with the
// Authorization header auth ("" for none).
func initStatus(url, auth string) int {
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(initFrame))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	res, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return 0
	}
	_ = res.Body.Close()
	return res.StatusCode
}

// tokenFile writes content to a file of its own and returns its path.
func tokenFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestServeServesOneSessionAfterAnother(t *testing.T) {
	s := startServe(t, testEnv(), "--token-file", tokenFile(t, "tok-1\n"), "--dir", sampleTree(t))
	a := connect(t, s.url, "tok-1")
	if got := listed(t, a); len(got) != 1 || got[0] != "code_mode" {
		t.Fatalf("A lists %v, want code_mode alone", got)
	}
	if out := runScript(t, a, "print(1)"); !strings.Contains(out, "1") {
		t.Fatalf("A's script answered %q, want 1", out)
	}
	_ = a.Close()
	c := connect(t, s.url, "tok-1")
	if got := listed(t, c); len(got) != 1 || got[0] != "code_mode" {
		t.Fatalf("C lists %v, want code_mode alone", got)
	}
	if code := s.exitWithin(0); code != -1 {
		t.Fatalf("codebox serve exited %d after a session ended; stderr:\n%s", code, s.stderr)
	}
}

func TestServeTakesItsTokenFromTheFileThenTheVariable(t *testing.T) {
	dir := sampleTree(t)
	file := tokenFile(t, "filetok\n")
	for _, c := range []struct {
		name     string
		env      []string
		args     []string
		refused  []string // Authorization headers answered 401
		accepted string   // the Authorization header of an initialize answered 200
		warning  int      // lines saying no token is set
	}{
		{"the file wins", []string{"CODEBOX_TOKEN=envtok"}, []string{"--token-file", file}, []string{"Bearer envtok", ""}, "Bearer filetok", 0},
		{"the variable", []string{"CODEBOX_TOKEN=envtok"}, nil, []string{"", "Bearer filetok"}, "Bearer envtok", 0},
		{"the file's variable", []string{"CODEBOX_TOKEN_FILE=" + file}, nil, []string{""}, "Bearer filetok", 0},
		{"neither", nil, nil, nil, "", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := startServe(t, testEnv(c.env...), append(c.args, "--dir", dir)...)
			for _, auth := range c.refused {
				if got := initStatus(s.url, auth); got != http.StatusUnauthorized {
					t.Errorf("Authorization %q: %d, want 401", auth, got)
				}
			}
			if got := initStatus(s.url, c.accepted); got != http.StatusOK {
				t.Errorf("Authorization %q: %d, want 200", c.accepted, got)
			}
			if n := strings.Count(s.stderr.String(), "codebox serve: no token is set (--token-file, CODEBOX_TOKEN); serving without authentication\n"); n != c.warning {
				t.Errorf("%d lines saying no token is set, want %d; stderr:\n%s", n, c.warning, s.stderr)
			}
		})
	}
}

func TestServeRefusesAnUnusableToken(t *testing.T) {
	dir := sampleTree(t)
	for _, c := range []struct {
		name, names string
		env         []string
		args        []string
	}{
		{"a token file that is missing", "--token-file", nil, []string{"--token-file", filepath.Join(t.TempDir(), "missing")}},
		{"a token file that is empty", "--token-file", nil, []string{"--token-file", tokenFile(t, "\n")}},
		{"an empty CODEBOX_TOKEN", "CODEBOX_TOKEN", []string{"CODEBOX_TOKEN="}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			begin := time.Now()
			res := runIn(t, "", testEnv(c.env...), append([]string{"serve", "--listen", "127.0.0.1:0", "--dir", dir}, c.args...)...)
			ls := lines(res.stderr)
			if res.exit != 2 || time.Since(begin) > 5*time.Second || res.stdout != "" || len(ls) != 1 ||
				!strings.HasPrefix(ls[0], "codebox serve: ") || !strings.Contains(ls[0], c.names) || strings.Contains(res.stderr, servingLine) {
				t.Fatalf("exit %d after %v, stdout %q, stderr %q; want 2 within 5s, nothing on stdout and one line naming %s", res.exit, time.Since(begin), res.stdout, res.stderr, c.names)
			}
		})
	}
}

func TestServeFailsOnAnAddressItCannotUse(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	dir := sampleTree(t)
	for _, addr := range []string{held.Addr().String(), "nope"} {
		begin := time.Now()
		res := runIn(t, "", testEnv(), "serve", "--listen", addr, "--dir", dir)
		if res.exit != 1 || time.Since(begin) > 5*time.Second || !strings.Contains(res.stderr, "codebox serve: cannot listen on "+addr+": ") {
			t.Errorf("--listen %s: exit %d after %v, stderr %q; want 1 within 5s and the line naming the address", addr, res.exit, time.Since(begin), res.stderr)
		}
	}
}

func TestServeEndsOnASignal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX signals")
	}
	for _, c := range []struct {
		sig     os.Signal
		session bool
		code    int
	}{{syscall.SIGINT, false, 130}, {syscall.SIGTERM, true, 143}} {
		t.Run(c.sig.String(), func(t *testing.T) {
			dir := sampleTree(t)
			s := startServe(t, testEnv(), "--dir", dir, "--allow", "sleep")
			if c.session {
				cs := connect(t, s.url, "")
				go func() {
					_, _ = cs.CallTool(context.Background(), &sdk.CallToolParams{Name: "code_mode", Arguments: map[string]any{
						"script": "write_file(path=\"started\", content=\"x\")\nrun_command(argv=[\"sleep\", \"30\"])"}})
				}()
				if !testutil.Within(20*time.Second, func() bool { _, err := os.Stat(filepath.Join(dir, "started")); return err == nil }) {
					t.Fatal("the script did not start")
				}
			}
			if err := s.cmd.Process.Signal(c.sig); err != nil {
				t.Fatal(err)
			}
			if code := s.exitWithin(5 * time.Second); code != c.code {
				t.Fatalf("exit %d, want %d within 5s; stderr:\n%s", code, c.code, s.stderr)
			}
		})
	}
}

func TestServeListensOnTheDefaultAddress(t *testing.T) {
	old := serveListen
	defer func() { serveListen = old }()
	var got []mcpserve.ListenOptions
	serveListen = func(_ context.Context, _ *mcpserve.Server, opts mcpserve.ListenOptions) (*mcpserve.Endpoint, error) {
		got = append(got, opts)
		return nil, errors.New("recorded")
	}
	dir := sampleTree(t)
	for _, c := range []struct {
		env, want string
		args      []string
	}{
		{"", ":8080", nil},
		{"", "127.0.0.1:9", []string{"--listen", "127.0.0.1:9"}},
		{":7000", ":7000", nil},
	} {
		got = nil
		if c.env != "" {
			t.Setenv("CODEBOX_LISTEN", c.env)
		}
		res := inProcess(append([]string{"serve", "--dir", dir}, c.args...)...)
		if res.exit != 1 || len(got) != 1 || got[0].Addr != c.want || got[0].IdleTimeout != 30*time.Minute {
			t.Errorf("%v (CODEBOX_LISTEN %q): exit %d, ServeListen given %+v; want %s and an idle timeout of 30m", c.args, c.env, res.exit, got, c.want)
		}
	}
}

func TestAHarnessClonesWorksAndPushesOverHTTP(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX signals")
	}
	const bearerToken = "btok-path-1"
	r := newCloneRemoteWith(t, "gtok", nil)
	dir := filepath.Join(t.TempDir(), "empty")
	srv := startServe(t, testEnv(tokenVariable+"="+bearerToken), append(r.args(dir), "--ref", "main", "--protect", "main")...)

	a := connect(t, srv.url, bearerToken)
	if got := initStatus(srv.url, "Bearer "+bearerToken); got != http.StatusConflict {
		t.Fatalf("a second harness's initialize got %d, want 409", got)
	}
	if out := runScript(t, a, `def must(x):
    if is_error(x):
        fail(x.error + ": " + x.detail)
    return x
must(git_branch(action="create", name="fix/x"))
must(git_checkout(target="fix/x"))
must(edit_file(path="a.go", edits=[{"old_string": "package sample", "new_string": "package sample // fixed"}]))
must(git_add(paths=["a.go"]))
must(git_commit(message="fix: x"))
must(git_push())
print("pushed")`); !strings.Contains(out, "pushed") {
		t.Fatalf("the fix/x script: %s", out)
	}
	if out := runScript(t, a, `git_checkout(target="main")
write_file(path="m.txt", content="m")
git_add(all=True)
r = git_commit(message="m")
print(r.error)`); !strings.Contains(out, "protected_branch") {
		t.Fatalf("a commit on main: %s, want protected_branch", out)
	}
	_ = a.Close()
	if err := srv.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if code := srv.exitWithin(30 * time.Second); code != 143 {
		t.Fatalf("exit %d, want 143; stderr:\n%s", code, srv.stderr)
	}

	remote, err := git.PlainOpen(r.Dir)
	if err != nil {
		t.Fatal(err)
	}
	fix, err := remote.Reference(plumbing.NewBranchReferenceName("fix/x"), true)
	if err != nil {
		t.Fatalf("the remote has no fix/x: %v", err)
	}
	commit, err := remote.CommitObject(fix.Hash())
	if err != nil {
		t.Fatal(err)
	}
	if commit.Author.Name != "Test" || commit.Author.Email != "test@example.com" || commit.Message != "fix: x" {
		t.Errorf("the remote's fix/x is %s by %s <%s>, want the script's commit by Test <test@example.com>", commit.Message, commit.Author.Name, commit.Author.Email)
	}
	if main, err := remote.Reference(plumbing.NewBranchReferenceName("main"), true); err != nil || main.Hash().String() != r.main {
		t.Errorf("the remote's main is %v (%v), want unchanged at %s", main, err, r.main)
	}

	rs := records(srv.stderr.String())
	if len(withMsg(rs, "codebox start")) != 1 || len(withMsg(rs, "session open")) != 1 || len(callRecords(rs)) == 0 {
		t.Errorf("stderr lacks codebox start, session open or the tool call records: %v", rs)
	}
	ops := map[string]string{}
	for _, c := range withMsg(rs, "ref change") {
		ops[c.str("op")] = c.str("new")
	}
	if ops["commit"] != fix.Hash().String() || ops["push"] != fix.Hash().String() {
		t.Errorf("ref changes %v, want a commit and a push of %s", ops, fix.Hash())
	}
}
