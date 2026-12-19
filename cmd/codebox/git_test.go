package main

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"

	"github.com/agent-fox-dev/agentkit-go/codemode"
	"github.com/agent-fox-dev/agentkit-go/gittools"
)

// output is what a code_mode script printed.
func output(t *testing.T, res callResult) string {
	t.Helper()
	if !res.OK {
		t.Fatalf("the script failed: %s %s\n%s", res.Error, res.Detail, res.Text)
	}
	out, _ := res.Data["output"].(string)
	return out
}

// commitScript writes, stages and commits a file, and prints the commit's
// SHA or the error code of the commit.
const commitScript = `write_file(path="n.txt", content="n")
git_add(paths=["n.txt"])
r = git_commit(message="m")
print(r.error if is_error(r) else r["sha"])`

// saidOnce fails the test unless the lines of stderr holding marker are
// exactly want, once, or none when want is empty.
func saidOnce(t *testing.T, stderr, marker, want string) {
	t.Helper()
	said := slices.DeleteFunc(lines(stderr), func(l string) bool { return !strings.Contains(l, marker) })
	switch {
	case want == "" && len(said) != 0:
		t.Fatalf("stderr says %q", said)
	case want != "" && (len(said) != 1 || said[0] != want):
		t.Fatalf("stderr says %q, want once %q", said, want)
	}
}

func TestCommitsCarryTheOperatorsAuthor(t *testing.T) {
	for _, c := range []struct {
		name        string
		args, env   []string
		name2, mail string
	}{
		{"the flags", []string{"--author-name", "Ann", "--author-email", "ann@x"}, nil, "Ann", "ann@x"},
		{"the variables", nil, []string{"CODEBOX_AUTHOR_NAME=Bo", "CODEBOX_AUTHOR_EMAIL=bo@x"}, "Bo", "bo@x"},
		{"neither", nil, nil, "codebox", "codebox@localhost"},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newGitRepo(t, sampleFiles()).branch("fix/x", nil).checkout("fix/x")
			sha := strings.TrimSpace(output(t, scriptIn(t, authorlessEnv(c.env...), g.dir, commitScript, append([]string{"--protect", ""}, c.args...)...)))
			commit, err := g.reopen().CommitObject(plumbing.NewHash(sha))
			if err != nil {
				t.Fatalf("the script printed %q, not a commit: %v", sha, err)
			}
			for _, sig := range []struct{ who, name, mail string }{
				{"author", commit.Author.Name, commit.Author.Email},
				{"committer", commit.Committer.Name, commit.Committer.Email},
			} {
				if sig.name != c.name2 || sig.mail != c.mail {
					t.Errorf("%s = %s <%s>, want %s <%s>", sig.who, sig.name, sig.mail, c.name2, c.mail)
				}
			}
		})
	}
}

func TestAMissingAuthorIsSaidOnce(t *testing.T) {
	dir := sampleTree(t)
	line := func(id string) string {
		return "codebox: commits use the author " + id + "; set --author-name and --author-email to choose it"
	}
	for _, c := range []struct {
		name string
		args []string
		want string // "" for no line
	}{
		{"neither", nil, line("codebox <codebox@localhost>")},
		{"a name alone", []string{"--author-name", "Ann"}, line("Ann <codebox@localhost>")},
		{"an email alone", []string{"--author-email", "ann@x"}, line("codebox <ann@x>")},
		{"both empty", []string{"--author-name", "", "--author-email", ""}, line("codebox <codebox@localhost>")},
		{"both", []string{"--author-name", "Ann", "--author-email", "ann@x"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			res := runIn(t, "", authorlessEnv(), append([]string{"tools", "--dir", dir}, c.args...)...)
			if res.exit != 0 {
				t.Fatalf("exit %d, stderr %s", res.exit, res.stderr)
			}
			saidOnce(t, res.stderr, "commits use the author", c.want)
		})
	}
}

// remoteScript fetches from remote and prints the error code (or ok) and the
// detail.
func remoteScript(remote string) string {
	return `r = git_fetch(remote="` + remote + `")
print(r.error if is_error(r) else "ok")
print(r.detail if is_error(r) else "")`
}

func TestProtectAndRemotesReachTheGitTools(t *testing.T) {
	repo := func(t *testing.T) string {
		return newGitRepo(t, sampleFiles()).
			remote("origin", "https://127.0.0.1:1/r.git").
			remote("upstream", "https://127.0.0.1:2/u.git").
			remoteHEAD("origin").dir
	}
	releaseScript := commitScript + `
git_branch(action="create", name="release/1.0")
git_checkout(target="release/1.0")
write_file(path="m.txt", content="m")
git_add(paths=["m.txt"])
r = git_commit(message="m2")
print(r.error if is_error(r) else "ok")`
	for _, c := range []struct {
		name   string
		args   []string
		script string
		check  func(t *testing.T, out []string)
	}{
		{"no flags: main is protected", nil, commitScript, func(t *testing.T, out []string) {
			if out[0] != "protected_branch" {
				t.Fatalf("commit on main: %q, want protected_branch", out[0])
			}
		}},
		{`--protect "": nothing is protected`, []string{"--protect", ""}, commitScript, func(t *testing.T, out []string) {
			if len(out[0]) != 40 {
				t.Fatalf("commit on main: %q, want a SHA", out[0])
			}
		}},
		{"--protect release/*", []string{"--protect", "release/*"}, releaseScript, func(t *testing.T, out []string) {
			if len(out[0]) != 40 || out[len(out)-1] != "protected_branch" {
				t.Fatalf("commit on main then on release/1.0: %q, want a SHA then protected_branch", out)
			}
		}},
		{`--remotes "": origin is not allowed`, []string{"--remotes", ""}, remoteScript("origin"), func(t *testing.T, out []string) {
			if out[0] != "unknown_remote" {
				t.Fatalf("fetch origin: %q, want unknown_remote", out)
			}
		}},
		{"--remotes upstream: origin is not allowed", []string{"--remotes", "upstream"}, remoteScript("origin"), func(t *testing.T, out []string) {
			if out[0] != "unknown_remote" || !strings.Contains(out[1], "upstream") {
				t.Fatalf("fetch origin: %q, want unknown_remote naming upstream", out)
			}
		}},
		{"--remotes upstream: upstream is", []string{"--remotes", "upstream"}, remoteScript("upstream"), func(t *testing.T, out []string) {
			if out[0] != "unreachable" {
				t.Fatalf("fetch upstream: %q, want unreachable", out)
			}
		}},
		{"no --remotes: origin is allowed", nil, remoteScript("origin"), func(t *testing.T, out []string) {
			if out[0] != "unreachable" {
				t.Fatalf("fetch origin: %q, want unreachable", out)
			}
		}},
		{"no --remotes: upstream is not", nil, remoteScript("upstream"), func(t *testing.T, out []string) {
			if out[0] != "unknown_remote" {
				t.Fatalf("fetch upstream: %q, want unknown_remote", out)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			out := strings.Split(strings.TrimRight(output(t, script(t, repo(t), c.script, c.args...)), "\n"), "\n")
			c.check(t, out)
		})
	}
}

func TestARemoteThatCannotBeServedIsRefused(t *testing.T) {
	for _, c := range []struct {
		name   string
		repo   func(t *testing.T) string
		args   []string
		remote string
	}{
		{"a remote the repository does not have", func(t *testing.T) string { return sampleTree(t) }, []string{"--remotes", "nope"}, "nope"},
		{"origin over ssh", func(t *testing.T) string {
			return newGitRepo(t, sampleFiles()).remote("origin", "git@host.example:secret-org/r.git").dir
		}, nil, "origin"},
		{"an allowed remote over http", func(t *testing.T) string {
			return newGitRepo(t, sampleFiles()).remote("origin", "https://host.example/secret-org/o.git").remote("up", "http://host.example/secret-org/r").dir
		}, []string{"--remotes", "origin,up"}, "up"},
	} {
		t.Run(c.name, func(t *testing.T) {
			res := run(t, append([]string{"tools", "--dir", c.repo(t)}, c.args...)...)
			if res.exit != 2 || res.stdout != "" {
				t.Fatalf("exit %d, stdout %q, stderr %q", res.exit, res.stdout, res.stderr)
			}
			l := lines(res.stderr)
			if len(l) != 1 || !strings.Contains(l[0], c.remote) || strings.Contains(l[0], "secret-org") {
				t.Fatalf("stderr = %q, want one line naming %s and not its URL", res.stderr, c.remote)
			}
		})
	}
}

func TestTheProtectedBranchFallbackIsSaid(t *testing.T) {
	const prefix = "codebox: no remote default branch is known"
	protecting := func(b string) string { return prefix + "; protecting the branch checked out at start-up, " + b }
	detached := prefix + " and HEAD is detached; no branch is protected"
	withHEAD := func(t *testing.T) *gitRepo {
		return newGitRepo(t, sampleFiles()).remote("origin", "https://127.0.0.1:1/r.git").remoteHEAD("origin")
	}
	for _, c := range []struct {
		name string
		repo func(t *testing.T) string
		args []string
		want string
	}{
		{"no remote, dev checked out", func(t *testing.T) string {
			return newGitRepo(t, sampleFiles()).branch("dev", nil).checkout("dev").dir
		}, nil, protecting("dev")},
		{"origin without a HEAD, main checked out", func(t *testing.T) string {
			return newGitRepo(t, sampleFiles()).remote("origin", "https://127.0.0.1:1/r.git").dir
		}, nil, protecting("main")},
		{"HEAD detached, no remote", func(t *testing.T) string { return newGitRepo(t, sampleFiles()).detach().dir }, nil, detached},
		{"origin's HEAD, dev checked out", func(t *testing.T) string { return withHEAD(t).branch("dev", nil).checkout("dev").dir }, nil, ""},
		{"origin's HEAD, main checked out", func(t *testing.T) string { return withHEAD(t).dir }, nil, ""},
		{"no remote, --protect main", func(t *testing.T) string { return newGitRepo(t, sampleFiles()).dir }, []string{"--protect", "main"}, ""},
		{`--remotes "" with origin's HEAD, dev checked out`, func(t *testing.T) string {
			return withHEAD(t).branch("dev", nil).checkout("dev").dir
		}, []string{"--remotes", ""}, protecting("dev")},
		{"origin's HEAD detached, dev checked out", func(t *testing.T) string {
			g := withHEAD(t).branch("dev", nil).checkout("dev")
			head := filepath.Join(g.dir, ".git", "refs", "remotes", "origin", "HEAD")
			if err := os.WriteFile(head, []byte(g.commitAll("x").String()+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			return g.dir
		}, nil, protecting("dev")},
	} {
		t.Run(c.name, func(t *testing.T) {
			res := run(t, append([]string{"tools", "--dir", c.repo(t)}, c.args...)...)
			if res.exit != 0 {
				t.Fatalf("exit %d, stderr %s", res.exit, res.stderr)
			}
			saidOnce(t, res.stderr, "no remote default branch", c.want)
		})
	}
}

func TestAPlainDirectoryIsServedWithoutGit(t *testing.T) {
	dir := plainTree(t)
	desc := servedDescription(t, run(t, "tools", "--dir", dir))
	repo, err := gittools.New(dir, gittools.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(repo.Tools()); n != 16 {
		t.Fatalf("gittools serves %d tools, want 16", n)
	}
	for _, tl := range repo.Tools() {
		if !strings.Contains(desc, codemode.RenderSignature(tl)) {
			t.Errorf("code_mode does not declare %s", tl.Name)
		}
	}

	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	call := runIn(t, "", testEnv(), "call", "--dir", dir, "--request", scriptRequest(t, `print(read_file(path="a.go")["content"][:7])
print(git_status().error)
print(git_commit(message="m").error)
print(git_push().error)`))
	if call.exit != 0 {
		t.Fatalf("exit %d, stderr %s", call.exit, call.stderr)
	}
	out := output(t, parseCall(t, call.stdout))
	if !strings.Contains(out, "package") || strings.Count(out, "not_a_repository") != 3 {
		t.Fatalf("output = %q, want package and not_a_repository three times", out)
	}
	want := "codebox: " + resolved + " is not a git repository; the git tools answer not_a_repository"
	if got := slices.DeleteFunc(lines(call.stderr), func(l string) bool { return !strings.Contains(l, "not a git repository") }); len(got) != 1 || got[0] != want {
		t.Fatalf("stderr = %q, want once %q", call.stderr, want)
	}
	if strings.Contains(call.stderr, "no remote default branch") {
		t.Fatalf("stderr names a protected branch:\n%s", call.stderr)
	}

	if git := run(t, "tools", "--dir", sampleTree(t)); strings.Contains(git.stderr, "not a git repository") {
		t.Fatalf("a repository is said not to be one:\n%s", git.stderr)
	}

	// An empty .git is not a repository the git tools can open.
	empty := plainTree(t)
	if err := os.Mkdir(filepath.Join(empty, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	res := run(t, "tools", "--dir", empty)
	if !strings.Contains(res.stderr, "is not a git repository") || strings.Contains(res.stderr, "no remote default branch") {
		t.Fatalf("an empty .git: stderr %q, want the not-a-repository line and no protection line", res.stderr)
	}
}

func TestTheTokenAndTheCAReachTheRemote(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, _ := r.BasicAuth()
		mu.Lock()
		seen = append(seen, u+":"+p)
		mu.Unlock()
		http.NotFound(w, r)
	}))
	defer srv.Close()
	dir := newGitRepo(t, sampleFiles()).remote("origin", srv.URL+"/r.git").dir
	tmp := t.TempDir()
	token, ca := filepath.Join(tmp, "token"), filepath.Join(tmp, "ca.pem")
	if err := os.WriteFile(token, []byte("s3cret-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	fetch := `r = git_fetch()
print(r.error, r.detail)`

	res := runIn(t, "", testEnv(), "call", "--dir", dir, "--git-token-file", token, "--git-ca-file", ca, "--request", scriptRequest(t, fetch))
	if res.exit != 0 {
		t.Fatalf("exit %d, stderr %s", res.exit, res.stderr)
	}
	mu.Lock()
	got := slices.Clone(seen)
	seen = nil
	mu.Unlock()
	if !slices.Contains(got, "x-access-token:s3cret-token") {
		t.Fatalf("the remote saw the credentials %q, want x-access-token:s3cret-token", got)
	}
	if strings.Contains(res.stdout, "s3cret-token") {
		t.Fatalf("the result carries the token:\n%s", res.stdout)
	}

	untrusted := runIn(t, "", testEnv(), "call", "--dir", dir, "--git-token-file", token, "--request", scriptRequest(t, fetch))
	if untrusted.exit != 0 {
		t.Fatalf("exit %d, stderr %s", untrusted.exit, untrusted.stderr)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 0 {
		t.Fatalf("the remote saw a request without the CA: %q", seen)
	}
	if out := output(t, parseCall(t, untrusted.stdout)); !strings.HasPrefix(out, "unreachable") {
		t.Fatalf("output = %q, want unreachable", out)
	}
}

func TestAGitCheckoutIsSeenByTheNextSearch(t *testing.T) {
	needSearch(t)
	dir := newGitRepo(t, sampleFiles()).branch("other", map[string]string{
		"a.go": "package sample\n\n// Needle is other_marker here.\nfunc Needle() int { return 1 }\n",
	}).dir
	out := output(t, script(t, dir, `print(len(code_search(query="other_marker")["files"]))
git_checkout(target="other")
print(len(code_search(query="other_marker")["files"]))`, "--protect", ""))
	got := strings.Fields(out)
	if len(got) != 2 || got[0] != "0" || got[1] == "0" {
		t.Fatalf("output = %q, want 0 then a count above 0", out)
	}
}
