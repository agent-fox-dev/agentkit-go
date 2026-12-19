package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/agent-fox-dev/agentkit-go/internal/testutil"
)

var (
	buildOnce sync.Once
	binPath   string
	buildErr  error
)

// binary is the command built once for the package's tests.
func binary(t testing.TB) string {
	t.Helper()
	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "codebox-test-")
		if err != nil {
			buildErr = err
			return
		}
		binPath = filepath.Join(dir, "codebox")
		if runtime.GOOS == "windows" {
			binPath += ".exe"
		}
		out, err := exec.Command("go", "build", "-buildvcs=false", "-o", binPath, ".").CombinedOutput()
		if err != nil {
			buildErr = errors.New(string(out))
		}
	})
	if buildErr != nil {
		t.Fatalf("building codebox: %v", buildErr)
	}
	return binPath
}

// TestMain gives the in-process runs the test author and removes the built
// binary, and the images the image tests built, after the package's tests.
func TestMain(m *testing.M) {
	for _, kv := range testAuthor {
		k, v, _ := strings.Cut(kv, "=")
		_ = os.Setenv(k, v)
	}
	code := m.Run()
	removeImages()
	if binPath != "" {
		_ = os.RemoveAll(filepath.Dir(binPath))
	}
	os.Exit(code)
}

// result is what one run of the command printed and its exit code.
type result struct {
	stdout, stderr string
	exit           int
}

// lines are the non-empty lines of s.
func lines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}

// textLines are the non-empty lines of s that are not JSON objects: what is
// left of stderr without the audit's records.
func textLines(s string) []string {
	var out []string
	for _, l := range lines(s) {
		var obj map[string]any
		if json.Unmarshal([]byte(l), &obj) != nil {
			out = append(out, l)
		}
	}
	return out
}

// testAuthor is the commit author the tests' runs of codebox are given, so
// that codebox writes no line about a missing author.
var testAuthor = []string{"CODEBOX_AUTHOR_NAME=Test", "CODEBOX_AUTHOR_EMAIL=test@example.com"}

// testEnv is the test process's environment without provider credentials,
// with the test author and the given NAME=value entries added.
func testEnv(extra ...string) []string {
	return append(authorlessEnv(testAuthor...), extra...)
}

// authorlessEnv is testEnv without the test author: the given NAME=value
// entries are added, and no CODEBOX_AUTHOR_ variable is set otherwise.
func authorlessEnv(extra ...string) []string {
	var env []string
	for k, v := range testutil.Environ("ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_OAUTH_TOKEN", "OPENROUTER_API_KEY",
		"CODEBOX_AUTHOR_NAME", "CODEBOX_AUTHOR_EMAIL") {
		env = append(env, k+"="+v)
	}
	sort.Strings(env)
	return append(env, extra...)
}

// exitOf is the exit status a finished command's error carries: 0 for nil,
// the code for an exit error, and the error itself when the command could not
// run.
func exitOf(err error) (int, error) {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	return 0, err
}

// runIn runs the built command in dir with env and args, bounded at a minute.
func runIn(t testing.TB, dir string, env []string, args ...string) result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary(t), args...)
	cmd.Dir = dir
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	res := result{stdout: stdout.String(), stderr: stderr.String()}
	if res.exit, err = exitOf(err); err != nil {
		t.Fatalf("running codebox %v: %v", args, err)
	}
	return res
}

// run runs the built command with the test environment.
func run(t testing.TB, args ...string) result {
	t.Helper()
	return runIn(t, "", testEnv(), args...)
}

// inProcess runs the command's entry point in this process.
func inProcess(args ...string) result {
	var stdout, stderr bytes.Buffer
	code := runMain(args, &stdout, &stderr)
	return result{stdout: stdout.String(), stderr: stderr.String(), exit: code}
}

// scriptRequest writes a request file for a code_mode call of script and
// returns its path.
func scriptRequest(t *testing.T, script string) string {
	t.Helper()
	return writeRequest(t, requestBody(t, script))
}

// requestBody is a code_mode call of script, as codebox call reads it.
func requestBody(t *testing.T, script string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"name": "code_mode", "input": map[string]string{"script": script}})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// searchScript is a code_mode script that searches for query with
// code_search, fails when the search does, and prints what it found.
func searchScript(query string) string {
	return fmt.Sprintf(`r = code_search(query=%q)
if is_error(r):
    fail(r.error + ": " + r.detail)
print(r)`, query)
}

// markScript is a code_mode script that edits b.go to hold fresh_marker, and
// fails when the edit does.
const markScript = `r = edit_file(path="b.go", edits=[{"old_string": "func Other() int { return 2 }", "new_string": "func Other() int { return 2 } // fresh_marker"}])
if is_error(r):
    fail(r.error + ": " + r.detail)`

// script runs `codebox call --dir dir` with a code_mode request holding
// script, and the further args, and returns the result it wrote. The command
// must exit 0.
func script(t *testing.T, dir, script string, args ...string) callResult {
	t.Helper()
	return scriptIn(t, testEnv(), dir, script, args...)
}

// scriptIn is script with the environment env.
func scriptIn(t *testing.T, env []string, dir, src string, args ...string) callResult {
	t.Helper()
	res := runIn(t, "", env, append([]string{"call", "--dir", dir, "--request", scriptRequest(t, src)}, args...)...)
	if res.exit != 0 {
		t.Fatalf("codebox call: exit %d, stderr %s", res.exit, res.stderr)
	}
	return parseCall(t, res.stdout)
}

// sampleFiles are a small Go project with the word needle in a.go.
func sampleFiles() map[string]string {
	return map[string]string{
		"go.mod": "module sample\n\ngo 1.27\n",
		"a.go":   "package sample\n\n// Needle is what the searches find: needle.\nfunc Needle() int { return 1 }\n",
		"b.go":   "package sample\n\nfunc Other() int { return 2 }\n",
		"c.go":   "package sample\n\n// Third mentions needle too.\nfunc Third() int { return 3 }\n",
		"README": "a sample project\n",
	}
}

// plainTree is the sample project in a plain directory, not a repository.
func plainTree(t testing.TB) string {
	t.Helper()
	return testutil.Tree(t, sampleFiles())
}

// sampleTree is the sample project as a repository: its files committed on
// main, with the remote origin at an https URL nothing listens on and
// origin's HEAD pointing to main, so codebox starts on it without a line on
// stderr.
func sampleTree(t testing.TB) string {
	t.Helper()
	return newGitRepo(t, sampleFiles()).remote("origin", "https://127.0.0.1:1/r.git").remoteHEAD("origin").dir
}

// fixtureWhen is the time of every commit a fixture makes.
var fixtureWhen = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// gitRepo is a repository a test builds with go-git.
type gitRepo struct {
	t    testing.TB
	dir  string
	repo *git.Repository
}

// newGitRepo is a repository holding files, committed on main, which is
// checked out.
func newGitRepo(t testing.TB, files map[string]string) *gitRepo {
	t.Helper()
	dir := testutil.Tree(t, files)
	r, err := git.PlainInitWithOptions(dir, &git.PlainInitOptions{InitOptions: git.InitOptions{DefaultBranch: plumbing.Main}})
	if err != nil {
		t.Fatal(err)
	}
	g := &gitRepo{t: t, dir: dir, repo: r}
	g.commitAll("initial")
	return g
}

func (g *gitRepo) worktree() *git.Worktree {
	g.t.Helper()
	wt, err := g.repo.Worktree()
	if err != nil {
		g.t.Fatal(err)
	}
	return wt
}

// commitAll commits every change in the working tree, with a fixed author.
func (g *gitRepo) commitAll(msg string) plumbing.Hash {
	g.t.Helper()
	wt := g.worktree()
	if err := wt.AddWithOptions(&git.AddOptions{All: true}); err != nil {
		g.t.Fatal(err)
	}
	sig := &object.Signature{Name: "Fixture", Email: "fixture@example.com", When: fixtureWhen}
	h, err := wt.Commit(msg, &git.CommitOptions{Author: sig, Committer: sig, AllowEmptyCommits: true})
	if err != nil {
		g.t.Fatal(err)
	}
	return h
}

// branch creates the branch name at HEAD and commits files on it, then
// checks out what was checked out before.
func (g *gitRepo) branch(name string, files map[string]string) *gitRepo {
	g.t.Helper()
	head, err := g.repo.Head()
	if err != nil {
		g.t.Fatal(err)
	}
	wt := g.worktree()
	if err := wt.Checkout(&git.CheckoutOptions{Branch: plumbing.NewBranchReferenceName(name), Create: true}); err != nil {
		g.t.Fatal(err)
	}
	if len(files) > 0 {
		testutil.WriteTree(g.t, g.dir, files)
		g.commitAll("on " + name)
	}
	if err := wt.Checkout(&git.CheckoutOptions{Branch: head.Name()}); err != nil {
		g.t.Fatal(err)
	}
	return g
}

// checkout checks out the branch name.
func (g *gitRepo) checkout(name string) *gitRepo {
	g.t.Helper()
	if err := g.worktree().Checkout(&git.CheckoutOptions{Branch: plumbing.NewBranchReferenceName(name)}); err != nil {
		g.t.Fatal(err)
	}
	return g
}

// detach detaches HEAD at the commit it is on.
func (g *gitRepo) detach() *gitRepo {
	g.t.Helper()
	head, err := g.repo.Head()
	if err != nil {
		g.t.Fatal(err)
	}
	if err := g.worktree().Checkout(&git.CheckoutOptions{Hash: head.Hash()}); err != nil {
		g.t.Fatal(err)
	}
	return g
}

// remote adds the remote name at url.
func (g *gitRepo) remote(name, url string) *gitRepo {
	g.t.Helper()
	if _, err := g.repo.CreateRemote(&config.RemoteConfig{Name: name, URLs: []string{url}}); err != nil {
		g.t.Fatal(err)
	}
	return g
}

// remoteHEAD sets refs/remotes/<remote>/main to main's head and points
// refs/remotes/<remote>/HEAD at it, as a clone leaves them.
func (g *gitRepo) remoteHEAD(remote string) *gitRepo {
	g.t.Helper()
	main, err := g.repo.Reference(plumbing.NewBranchReferenceName("main"), true)
	if err != nil {
		g.t.Fatal(err)
	}
	tracking := plumbing.NewRemoteReferenceName(remote, "main")
	for _, ref := range []*plumbing.Reference{
		plumbing.NewHashReference(tracking, main.Hash()),
		plumbing.NewSymbolicReference(plumbing.NewRemoteHEADReferenceName(remote), tracking),
	} {
		if err := g.repo.Storer.SetReference(ref); err != nil {
			g.t.Fatal(err)
		}
	}
	return g
}

// ref is the commit the branch name points to, read from a fresh open of
// the repository.
func (g *gitRepo) ref(name string) plumbing.Hash {
	g.t.Helper()
	r, err := g.reopen().Reference(plumbing.NewBranchReferenceName(name), true)
	if err != nil {
		g.t.Fatal(err)
	}
	return r.Hash()
}

// reopen is the repository opened again, which sees what codebox wrote.
func (g *gitRepo) reopen() *git.Repository {
	g.t.Helper()
	r, err := git.PlainOpen(g.dir)
	if err != nil {
		g.t.Fatal(err)
	}
	return r
}

// listing is the parsed output of `codebox tools`.
type listing []map[string]json.RawMessage

// names are the tool names of l, in order.
func (l listing) names() []string {
	var out []string
	for _, d := range l {
		var n string
		_ = json.Unmarshal(d["name"], &n)
		out = append(out, n)
	}
	return out
}

// get is the entry of l named name, or nil.
func (l listing) get(name string) map[string]json.RawMessage {
	for _, d := range l {
		var n string
		_ = json.Unmarshal(d["name"], &n)
		if n == name {
			return d
		}
	}
	return nil
}

// parseListing parses the listing on stdout, failing the test when it is not one.
func parseListing(t testing.TB, stdout string) listing {
	t.Helper()
	var l listing
	if err := json.Unmarshal([]byte(stdout), &l); err != nil {
		t.Fatalf("the listing is not a JSON array of objects: %v\n%s", err, stdout)
	}
	return l
}

// started is the built command, started in the background with env and args,
// its stdout and stderr captured.
type started struct {
	cmd            *exec.Cmd
	stdout, stderr *bytes.Buffer
}

// start starts the built command without waiting for it.
func start(t testing.TB, env []string, args ...string) *started {
	t.Helper()
	cmd := exec.Command(binary(t), args...)
	cmd.Env = env
	s := &started{cmd: cmd, stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}}
	cmd.Stdout, cmd.Stderr = s.stdout, s.stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return s
}

// wait waits for the command, at most d, and returns its exit code, or -1
// when it is still running.
func (s *started) wait(d time.Duration) int {
	done := make(chan struct{})
	go func() {
		_ = s.cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
		return s.cmd.ProcessState.ExitCode()
	case <-time.After(d):
		return -1
	}
}

// waitExit waits up to 20 s for a session's command to exit and returns its
// exit code, failing the test when it does not.
func waitExit(t *testing.T, s *session) int {
	t.Helper()
	return waitExitWithin(t, s, 20*time.Second)
}

// waitExitWithin is waitExit with the bound d.
func waitExitWithin(t *testing.T, s *session, d time.Duration) int {
	t.Helper()
	done := make(chan struct{})
	go func() {
		_ = s.cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
		return s.cmd.ProcessState.ExitCode()
	case <-time.After(d):
		t.Fatalf("the command did not exit within %v", d)
		return -1
	}
}
