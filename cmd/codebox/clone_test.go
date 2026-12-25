package main

import (
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"

	"github.com/agent-fox-dev/agentkit-go/internal/testutil"
)

// gitCLI runs git in dir with a fixed identity, trusting ca, and returns its
// trimmed output.
func gitCLI(t *testing.T, dir, ca string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=Remote", "-c", "user.email=remote@example.com",
		"-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false", "-c", "init.defaultBranch=trunk", "-c", "http.sslCAInfo=" + ca}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// A cloneRemote is a testutil.GitServer whose repository has trunk (its HEAD,
// the default branch), main and dev, the lightweight tag v1 at main and the
// annotated tag v2 at dev, with the files a client needs to reach it.
type cloneRemote struct {
	*testutil.Git
	ca, token        string // the CA file and the token file
	trunk, main, dev string // the branches' commits
}

// newCloneRemote starts a cloneRemote that requires the token tok and
// answers the password denied with 403.
func newCloneRemote(t *testing.T) *cloneRemote {
	t.Helper()
	return newCloneRemoteWith(t, "tok", nil)
}

// newCloneRemoteWith is newCloneRemote requiring token, its trunk holding
// the files extra besides the sample files.
func newCloneRemoteWith(t *testing.T, token string, extra map[string]string) *cloneRemote {
	t.Helper()
	return newCloneRemoteOn(t, token, extra, testutil.GitServerOptions{})
}

// newCloneRemoteOn is newCloneRemoteWith on a server shaped by o, whose
// Token and ForbiddenToken it sets. The setup reaches the server on
// 127.0.0.1, whatever address it listens on.
func newCloneRemoteOn(t *testing.T, token string, extra map[string]string, o testutil.GitServerOptions) *cloneRemote {
	t.Helper()
	o.Token, o.ForbiddenToken = token, "denied"
	g := testutil.GitServer(t, o)
	tmp := t.TempDir()
	r := &cloneRemote{Git: g, ca: filepath.Join(tmp, "ca.pem"), token: filepath.Join(tmp, "token")}
	if err := os.WriteFile(r.ca, g.CAPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.token, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(tmp, "work")
	testutil.WriteTree(t, work, sampleFiles())
	testutil.WriteTree(t, work, extra)
	gitCLI(t, work, r.ca, "init", "-q")
	gitCLI(t, work, r.ca, "add", "-A")
	gitCLI(t, work, r.ca, "commit", "-q", "-m", "trunk")
	r.trunk = gitCLI(t, work, r.ca, "rev-parse", "HEAD")
	for _, b := range []string{"main", "dev"} {
		gitCLI(t, work, r.ca, "checkout", "-q", "-b", b, "trunk")
		testutil.WriteTree(t, work, map[string]string{b + ".txt": b + "\n"})
		gitCLI(t, work, r.ca, "add", "-A")
		gitCLI(t, work, r.ca, "commit", "-q", "-m", b)
	}
	r.main = gitCLI(t, work, r.ca, "rev-parse", "main")
	r.dev = gitCLI(t, work, r.ca, "rev-parse", "dev")
	gitCLI(t, work, r.ca, "tag", "v1", "main")
	gitCLI(t, work, r.ca, "tag", "-a", "-m", "release two", "v2", "dev")
	authed := "https://x-access-token:" + token + "@127.0.0.1:" + urlPort(t, g.URL) + "/repo.git"
	gitCLI(t, work, r.ca, "push", "-q", authed, "--all")
	gitCLI(t, work, r.ca, "push", "-q", authed, "--tags")
	gitCLI(t, work, r.ca, "--git-dir", g.Dir, "symbolic-ref", "HEAD", "refs/heads/trunk")
	return r
}

// urlPort is the port of the URL u.
func urlPort(t *testing.T, u string) string {
	t.Helper()
	parsed, err := url.Parse(u)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.Port()
}

// args are the flags that clone r into dir with its token and CA.
func (r *cloneRemote) args(dir string) []string {
	return []string{"--clone-url", r.URL, "--dir", dir, "--git-token-file", r.token, "--git-ca-file", r.ca}
}

// branchScript writes a file, failing when the write does, and prints the
// branch git_status reports.
const branchScript = `w = write_file(path="served.txt", content="x")
if is_error(w):
    fail(w.error + ": " + w.detail)
print(git_status()["branch"])`

// entries are the names in dir, or nil when it does not exist.
func entries(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range es {
		names = append(names, e.Name())
	}
	return names
}

func TestTheCloneHoldsTheWholeRemote(t *testing.T) {
	r := newCloneRemote(t)
	for _, c := range []struct {
		ref    string // "" for none
		branch string // the branch checked out, "" when detached
		at     string // the commit HEAD is at
		label  string
	}{
		{"", "trunk", r.trunk, "trunk"},
		{"dev", "dev", r.dev, "dev"},
		{"v1", "", r.main, "v1"},
		{"v2", "", r.dev, "v2"},
		{r.dev, "", r.dev, "detached"},
	} {
		t.Run("ref "+c.label, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "missing", "repo")
			args := r.args(dir)
			if c.ref != "" {
				args = append(args, "--ref", c.ref)
			}
			res := runIn(t, "", testEnv(), append(append([]string{"call"}, args...), "--request", scriptRequest(t, branchScript))...)
			if res.exit != 0 {
				t.Fatalf("exit %d, stderr %s", res.exit, res.stderr)
			}
			if !parseCall(t, res.stdout).OK {
				t.Fatalf("the script failed over the clone: %s", res.stdout)
			}
			if c.branch != "" && output(t, parseCall(t, res.stdout)) != c.branch {
				t.Errorf("git_status reports %q, want %s", output(t, parseCall(t, res.stdout)), c.branch)
			}
			repo, err := git.PlainOpen(dir)
			if err != nil {
				t.Fatal(err)
			}
			if rem, err := repo.Remote("origin"); err != nil || rem.Config().URLs[0] != r.URL {
				t.Errorf("origin is %v (%v), want %s", rem, err, r.URL)
			}
			for _, name := range []string{"refs/remotes/origin/trunk", "refs/remotes/origin/main", "refs/remotes/origin/dev", "refs/tags/v1", "refs/tags/v2"} {
				if _, err := repo.Reference(plumbing.ReferenceName(name), false); err != nil {
					t.Errorf("the clone has no %s: %v", name, err)
				}
			}
			head, err := repo.Reference(plumbing.HEAD, false)
			switch {
			case err != nil:
				t.Fatal(err)
			case c.branch != "" && head.Target() != plumbing.NewBranchReferenceName(c.branch):
				t.Errorf("HEAD is %v, want on %s", head, c.branch)
			case c.branch == "" && (head.Type() != plumbing.HashReference || head.Hash().String() != c.at):
				t.Errorf("HEAD is %v, want detached at %s", head, c.at)
			}
			if resolved, err := repo.Head(); err != nil || resolved.Hash().String() != c.at {
				t.Errorf("HEAD resolves to %v (%v), want %s", resolved, err, c.at)
			}
			if oh, err := repo.Reference(plumbing.NewRemoteHEADReferenceName("origin"), false); err != nil ||
				oh.Type() != plumbing.SymbolicReference || oh.Target() != "refs/remotes/origin/trunk" {
				t.Errorf("refs/remotes/origin/HEAD is %v (%v), want symbolic to refs/remotes/origin/trunk", oh, err)
			}
			saidOnce(t, res.stderr, "codebox: cloning ", "codebox: cloning "+r.URL+" into "+dir)
			saidOnce(t, res.stderr, "codebox: cloned ", "codebox: cloned "+r.URL+" at "+c.at+" ("+c.label+")")
		})
	}
}

func TestARestartServesTheCloneItMade(t *testing.T) {
	r := newCloneRemote(t)
	dir := filepath.Join(t.TempDir(), "repo")
	if res := runIn(t, "", testEnv(), append([]string{"tools"}, r.args(dir)...)...); res.exit != 0 {
		t.Fatalf("the first clone: exit %d, stderr %s", res.exit, res.stderr)
	}
	repo, err := git.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	wt, _ := repo.Worktree()
	if err := wt.Checkout(&git.CheckoutOptions{Branch: plumbing.NewRemoteReferenceName("origin", "dev"), Force: true}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package sample // changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	head, _ := repo.Head()
	before := r.Requests()
	res := runIn(t, "", testEnv(), append(append([]string{"tools"}, r.args(dir)...), "--ref", "main")...)
	if res.exit != 0 {
		t.Fatalf("the restart: exit %d, stderr %s", res.exit, res.stderr)
	}
	again, _ := git.PlainOpen(dir)
	now, _ := again.Head()
	b, _ := os.ReadFile(filepath.Join(dir, "a.go"))
	if r.Requests() != before || now.Hash() != head.Hash() || now.Name() != head.Name() || string(b) != "package sample // changed\n" {
		t.Errorf("the restart made %d requests, HEAD %v (was %v), a.go %q; want none, HEAD unchanged and the change kept", r.Requests()-before, now, head, b)
	}
	saidOnce(t, res.stderr, "already holds a clone", "codebox: "+dir+" already holds a clone of "+r.URL+"; serving it as it is")
}

func TestACloneRefusesADirectoryThatHoldsSomethingElse(t *testing.T) {
	r := newCloneRemote(t)
	for name, fill := range map[string]func(dir string){
		"a file": func(dir string) { testutil.WriteTree(t, dir, map[string]string{"a.txt": "x\n"}) },
		"a clone of another remote": func(dir string) {
			g := newGitRepo(t, sampleFiles()).remote("origin", "https://other.example/r.git")
			if err := os.Rename(g.dir, dir); err != nil {
				t.Fatal(err)
			}
		},
		"a repository without origin": func(dir string) {
			if err := os.Rename(newGitRepo(t, sampleFiles()).dir, dir); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "repo")
			fill(dir)
			before, requests := snapshot(t, dir), r.Requests()
			res := runIn(t, "", testEnv(), append([]string{"tools"}, r.args(dir)...)...)
			if res.exit != 2 || !strings.Contains(res.stderr, "--dir") || len(lines(res.stderr)) != 1 ||
				!maps.Equal(snapshot(t, dir), before) || r.Requests() != requests {
				t.Fatalf("exit %d, stderr %q, %d requests, directory changed %v; want 2, one line naming --dir, none and unchanged",
					res.exit, res.stderr, r.Requests()-requests, !maps.Equal(snapshot(t, dir), before))
			}
		})
	}
	t.Run("only lost+found", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "lost+found"), 0o700); err != nil {
			t.Fatal(err)
		}
		if res := runIn(t, "", testEnv(), append([]string{"tools"}, r.args(dir)...)...); res.exit != 0 {
			t.Fatalf("exit %d, stderr %s", res.exit, res.stderr)
		}
		if fi, err := os.Stat(filepath.Join(dir, "lost+found")); err != nil || !fi.IsDir() {
			t.Fatalf("lost+found is gone: %v", err)
		}
		if _, err := git.PlainOpen(dir); err != nil {
			t.Fatalf("no clone beside lost+found: %v", err)
		}
	})
}

func TestACloneURLMustBeHTTPSWithoutCredentials(t *testing.T) {
	r := newCloneRemote(t)
	hostPort := strings.TrimPrefix(strings.TrimSuffix(r.URL, "/repo.git"), "https://")
	for _, u := range []string{
		"http://host.example/r.git",
		"git@host.example:r.git",
		"file:///tmp/r",
		"https://u7xk:s3cret-pass@" + hostPort + "/repo.git",
		"https://u7xk@" + hostPort + "/repo.git",
	} {
		t.Run(u, func(t *testing.T) {
			dir, idx := t.TempDir(), filepath.Join(t.TempDir(), "idx")
			requests := r.Requests()
			res := runIn(t, "", testEnv(), "tools", "--clone-url", u, "--dir", dir, "--index-dir", idx, "--git-token-file", r.token, "--git-ca-file", r.ca)
			if res.exit != 2 || len(lines(res.stderr)) != 1 || strings.Contains(res.stderr, "u7xk") || strings.Contains(res.stderr, "s3cret-pass") ||
				len(entries(t, dir)) != 0 || r.Requests() != requests || entries(t, idx) != nil {
				t.Fatalf("exit %d, stderr %q, %d requests, --dir %v, --index-dir %v; want 2, one line without the user information, none, empty and absent",
					res.exit, res.stderr, r.Requests()-requests, entries(t, dir), entries(t, idx))
			}
			if _, err := os.Stat(idx); err == nil {
				t.Fatal("the index directory was created")
			}
		})
	}
	idx := filepath.Join(t.TempDir(), "idx")
	res := run(t, "tools", "--ref", "main", "--dir", sampleTree(t), "--index-dir", idx)
	if res.exit != 2 || strings.TrimSpace(res.stderr) != "codebox tools: --ref: needs --clone-url" {
		t.Fatalf("--ref without --clone-url: exit %d, stderr %q", res.exit, res.stderr)
	}
	if _, err := os.Stat(idx); err == nil {
		t.Fatal("the index directory was created")
	}
}

func TestAFailedCloneLeavesTheDirectoryAsItWas(t *testing.T) {
	r := newCloneRemote(t)
	closed := newCloneRemote(t)
	closed.Close()
	tmp := t.TempDir()
	wrong, denied := filepath.Join(tmp, "wrong"), filepath.Join(tmp, "denied")
	_ = os.WriteFile(wrong, []byte("not-the-token\n"), 0o600)
	_ = os.WriteFile(denied, []byte("denied\n"), 0o600)
	missingCommit := strings.Repeat("ab", 20)
	for _, c := range []struct {
		name  string
		args  func(dir string) []string
		cause string
	}{
		{"an unreachable remote", func(dir string) []string { return closed.args(dir) }, "the remote cannot be reached"},
		{"a wrong token", func(dir string) []string {
			return []string{"--clone-url", r.URL, "--dir", dir, "--git-token-file", wrong, "--git-ca-file", r.ca}
		}, "the credential was refused"},
		{"a denied token", func(dir string) []string {
			return []string{"--clone-url", r.URL, "--dir", dir, "--git-token-file", denied, "--git-ca-file", r.ca}
		}, "the credential was refused"},
		{"no token", func(dir string) []string { return []string{"--clone-url", r.URL, "--dir", dir, "--git-ca-file", r.ca} }, "the remote needs a credential"},
		{"a ref that names nothing", func(dir string) []string { return append(r.args(dir), "--ref", "nope") }, "ref nope does not exist"},
		{"a commit the remote does not have", func(dir string) []string { return append(r.args(dir), "--ref", missingCommit) }, "ref " + missingCommit + " does not exist"},
	} {
		for kind, mk := range map[string]func(t *testing.T) (dir, gone string){
			"an empty directory": func(t *testing.T) (string, string) { return t.TempDir(), "" },
			"only lost+found": func(t *testing.T) (string, string) {
				dir := t.TempDir()
				if err := os.Mkdir(filepath.Join(dir, "lost+found"), 0o700); err != nil {
					t.Fatal(err)
				}
				return dir, ""
			},
			"a missing directory": func(t *testing.T) (string, string) {
				missing := filepath.Join(t.TempDir(), "missing")
				return filepath.Join(missing, "repo"), missing
			},
		} {
			t.Run(c.name+"/"+kind, func(t *testing.T) {
				dir, gone := mk(t)
				before := entries(t, dir)
				res := runIn(t, "", testEnv(), append([]string{"tools"}, c.args(dir)...)...)
				url := r.URL
				if c.name == "an unreachable remote" {
					url = closed.URL
				}
				if res.exit != 1 || !strings.Contains(res.stderr, "codebox: cloning "+url+" failed: "+c.cause+"\n") {
					t.Fatalf("exit %d, stderr %q; want 1 and the cause %q", res.exit, res.stderr, c.cause)
				}
				if got := entries(t, dir); strings.Join(got, ",") != strings.Join(before, ",") {
					t.Errorf("--dir holds %v, want %v as before", got, before)
				}
				if gone != "" {
					if _, err := os.Stat(gone); err == nil {
						t.Errorf("%s was created and left behind", gone)
					}
				}
			})
		}
	}
}

func TestACloneRefusesASelectionBeforeItClones(t *testing.T) {
	r := newCloneRemote(t)
	held := filepath.Join(t.TempDir(), "held")
	if res := runIn(t, "", testEnv(), append([]string{"tools"}, r.args(held)...)...); res.exit != 0 {
		t.Fatalf("the first clone: exit %d, stderr %s", res.exit, res.stderr)
	}
	for _, d := range []struct {
		name string
		dir  func(t *testing.T) string
	}{
		{"a missing --dir", func(t *testing.T) string { return filepath.Join(t.TempDir(), "repo") }},
		{"an occupied --dir", func(t *testing.T) string { return testutil.Tree(t, map[string]string{"a.txt": "x\n"}) }},
	} {
		for _, c := range []struct {
			name  string
			flags []string
			line  string
		}{
			{"a remote other than origin", []string{"--remotes", "origin,upstream"}, "codebox tools: --remotes: the clone has no remote upstream"},
			{"a tool that does not exist", []string{"--tools", "read_file,nope"}, "codebox tools: --tools: names no tool nope; "},
		} {
			t.Run(d.name+"/"+c.name, func(t *testing.T) {
				dir := d.dir(t)
				before, requests := entries(t, dir), r.Requests()
				res := runIn(t, "", testEnv(), append(append([]string{"tools"}, r.args(dir)...), c.flags...)...)
				l := textLines(res.stderr)
				if res.exit != 2 || len(l) != 1 || !strings.HasPrefix(l[0], c.line) || r.Requests() != requests ||
					strings.Join(entries(t, dir), ",") != strings.Join(before, ",") {
					t.Fatalf("exit %d, stderr %q, %d requests, --dir %v; want 2, the one line %q, none, unchanged",
						res.exit, res.stderr, r.Requests()-requests, entries(t, dir), c.line)
				}
			})
		}
	}
	t.Run("a held clone", func(t *testing.T) {
		res := runIn(t, "", testEnv(), append(append([]string{"tools"}, r.args(held)...), "--tools", "read_file,nope")...)
		if l := textLines(res.stderr); res.exit != 2 || len(l) != 1 || !strings.HasPrefix(l[0], "codebox tools: --tools: names no tool nope; ") {
			t.Fatalf("exit %d, stderr %q; want 2 and the one refusal line, not the already-holds line", res.exit, res.stderr)
		}
	})
	res := runIn(t, "", testEnv(), append(append([]string{"tools"}, r.args(filepath.Join(t.TempDir(), "repo"))...), "--remotes", "origin")...)
	if res.exit != 0 {
		t.Fatalf("--remotes origin: exit %d, stderr %s", res.exit, res.stderr)
	}
}

func TestASignalStopsAClone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX signals")
	}
	g := testutil.GitServer(t, testutil.GitServerOptions{Hang: true})
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, g.CAPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "missing")
	for _, mode := range []string{"serve", "mcp"} {
		t.Run(mode, func(t *testing.T) {
			args := []string{mode, "--clone-url", g.URL, "--dir", filepath.Join(missing, "repo"), "--git-ca-file", ca}
			if mode == "serve" {
				args = append(args, "--listen", "127.0.0.1:0")
			}
			cmd := exec.Command(binary(t), args...)
			cmd.Env = testEnv()
			stderr := &syncBuffer{}
			cmd.Stderr = stderr
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = stdin.Close() })
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() { _ = cmd.Wait(); close(done) }()
			t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
			if !testutil.Within(20*time.Second, func() bool { return strings.Contains(stderr.String(), "codebox: cloning ") }) {
				t.Fatalf("the clone did not start; stderr %s", stderr)
			}
			if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatalf("SIGTERM did not stop the clone; stderr %s", stderr)
			}
			if code := cmd.ProcessState.ExitCode(); code != 143 {
				t.Fatalf("exit %d, want 143; stderr %s", code, stderr)
			}
			if _, err := os.Stat(missing); err == nil {
				t.Fatalf("%s was left behind", missing)
			}
		})
	}
}
