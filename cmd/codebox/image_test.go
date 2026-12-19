package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"

	"github.com/agent-fox-dev/agentkit-go/internal/testutil"
)

// imageTestsVariable turns the image tests on; make test-image sets it.
const imageTestsVariable = "AGENTKIT_IMAGE_TESTS"

var (
	imageOnce sync.Once
	imageName string
	imageErr  error

	// derived are the images built from the test image, removed before it.
	derivedMu sync.Mutex
	derived   []string
)

// repoRoot is the repository's top-level directory, the image's build
// context.
func repoRoot(t testing.TB) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// testImage skips the test unless the image tests are turned on, Podman is on
// PATH, the run is not -short and the repository root's .git is a directory,
// and otherwise returns the codebox image built from the repository's
// Containerfile, once per test binary. The build keeps no layer images, which
// would otherwise leave gigabytes behind on every run.
func testImage(t *testing.T) string {
	t.Helper()
	switch {
	case os.Getenv(imageTestsVariable) != "1":
		t.Skip(imageTestsVariable + "=1 is not set (make test-image sets it)")
	case testing.Short():
		t.Skip("the image tests do not run under -short")
	}
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skip("podman is not on PATH")
	}
	root := repoRoot(t)
	if fi, err := os.Stat(filepath.Join(root, ".git")); err != nil || !fi.IsDir() {
		t.Skip("the repository root's .git is not a directory, so the build could not stamp codebox's version")
	}
	imageOnce.Do(func() {
		name := fmt.Sprintf("localhost/codebox-test:%d", os.Getpid())
		res := podmanRun(t, 40*time.Minute, "", "build", "--layers=false", "-t", name, "-f", filepath.Join(root, "containers", "codebox", "Containerfile"), root)
		if res.exit != 0 {
			imageErr = fmt.Errorf("podman build: exit %d\n%s", res.exit, tail(res.stdout+res.stderr, 40))
			return
		}
		imageName = name
	})
	if imageErr != nil {
		t.Fatal(imageErr)
	}
	return imageName
}

// buildDerived builds the Containerfile text in a directory of its own as an
// image derived from the test image, removed with it.
func buildDerived(t *testing.T, containerfile string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Containerfile"), []byte(containerfile), 0o644); err != nil {
		t.Fatal(err)
	}
	derivedMu.Lock()
	name := fmt.Sprintf("localhost/codebox-test-derived-%d:%d", len(derived), os.Getpid())
	derived = append(derived, name)
	derivedMu.Unlock()
	res := podmanRun(t, 20*time.Minute, "", "build", "--layers=false", "-t", name, dir)
	if res.exit != 0 {
		t.Fatalf("podman build of the derived image: exit %d\n%s", res.exit, tail(res.stdout+res.stderr, 40))
	}
	return name
}

// removeImages removes the derived images, then the test image.
func removeImages() {
	derivedMu.Lock()
	names := append(slices.Clone(derived), imageName)
	derivedMu.Unlock()
	for _, n := range names {
		if n != "" {
			_ = exec.Command("podman", "rmi", "-f", n).Run()
		}
	}
}

// podmanRun runs podman with args and stdin, bounded at d.
func podmanRun(t testing.TB, d time.Duration, stdin string, args ...string) result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	cmd := exec.CommandContext(ctx, "podman", args...)
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	res := result{stdout: stdout.String(), stderr: stderr.String()}
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		res.exit = ee.ExitCode()
	case err != nil:
		t.Fatalf("podman %v: %v", args, err)
	}
	return res
}

// podman runs podman with args, bounded at five minutes.
func podman(t testing.TB, args ...string) result {
	t.Helper()
	return podmanRun(t, 5*time.Minute, "", args...)
}

// tail is the last n lines of s.
func tail(s string, n int) string {
	ls := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(ls) > n {
		ls = ls[len(ls)-n:]
	}
	return strings.Join(ls, "\n")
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

// listedNames are the tool names of codebox tools' output.
func listedNames(t *testing.T, stdout string) []string {
	t.Helper()
	var defs []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(stdout), &defs); err != nil {
		t.Fatalf("codebox tools printed no definitions: %v\n%s", err, stdout)
	}
	var names []string
	for _, d := range defs {
		names = append(names, d.Name)
	}
	return names
}

func TestImageRunsCodebox(t *testing.T) {
	img := testImage(t)

	res := podman(t, "run", "--rm", img, "--version")
	if res.exit != 0 {
		t.Fatalf("--version: exit %d, stderr %s", res.exit, res.stderr)
	}
	if ls := lines(res.stdout); len(ls) != 1 || strings.TrimSpace(ls[0]) == "(devel)" {
		t.Errorf("--version printed %q, want one line naming a version", res.stdout)
	}

	res = podman(t, "run", "--rm", img, "tools")
	if res.exit != 0 {
		t.Fatalf("tools: exit %d, stderr %s", res.exit, res.stderr)
	}
	if names := listedNames(t, res.stdout); !slices.Equal(names, []string{"code_mode"}) {
		t.Errorf("tools listed %v, want code_mode alone", names)
	}

	res = podman(t, "run", "--rm", "--entrypoint", "/usr/bin/id", img, "-u")
	if res.exit != 0 || strings.TrimSpace(res.stdout) != "1001" {
		t.Errorf("id -u: exit %d, %q, want 1001", res.exit, res.stdout)
	}
}

func TestImageHoldsOnlyWhatCodeboxNeeds(t *testing.T) {
	img := testImage(t)

	res := podman(t, "run", "--rm", "--entrypoint", "/bin/sh", img, "-c",
		`find / -xdev \( -name git -o -name go -o -name gcc -o -name "cc1*" \) -print; test -e /usr/local/go && echo has-go-root; true`)
	if res.exit != 0 || strings.TrimSpace(res.stdout+res.stderr) != "" {
		t.Errorf("the image holds a build tool: exit %d\n%s%s", res.exit, res.stdout, res.stderr)
	}

	write := `touch /repo/w && touch /var/lib/codebox/index/w && echo ok`
	res = podman(t, "run", "--rm", "--user", "54321:0", "--entrypoint", "/bin/sh", img, "-c", write)
	if res.exit != 0 || strings.TrimSpace(res.stdout) != "ok" {
		t.Errorf("UID 54321 in group 0 cannot write /repo and the index: exit %d, %s%s", res.exit, res.stdout, res.stderr)
	}
	res = podman(t, "run", "--rm", "--user", "54321:54321", "--entrypoint", "/bin/sh", img, "-c", write)
	if res.exit == 0 {
		t.Errorf("UID 54321 outside group 0 wrote /repo: %s", res.stdout)
	}
}

func TestImageCanBeDerived(t *testing.T) {
	img := testImage(t)
	withMake := buildDerived(t, "FROM "+img+"\nUSER 0\nRUN microdnf install -y make && microdnf clean all\nUSER 1001\n")
	req := requestBody(t, `print(run_command(argv=["make", "--version"])["output"])`)

	res := podmanRun(t, 5*time.Minute, req, "run", "--rm", "-i", withMake, "call", "--allow", "make", "--request", "/dev/stdin")
	if res.exit != 0 {
		t.Fatalf("call in the derived image: exit %d, stderr %s", res.exit, res.stderr)
	}
	if out := output(t, parseCall(t, res.stdout)); !strings.Contains(out, "GNU Make") {
		t.Errorf("make --version printed %q, want it to name GNU Make", out)
	}

	res = podmanRun(t, 5*time.Minute, req, "run", "--rm", "-i", img, "call", "--allow", "make", "--request", "/dev/stdin")
	if got := parseCall(t, res.stdout); got.OK {
		t.Errorf("the base image ran make: %s", got.Text)
	}
}

// homeConfig is a git configuration that names another author and a global
// excludes file.
const homeConfig = "[user]\n name = Wrong\n email = wrong@x\n[core]\n excludesFile = /h/excl\n"

// ignoreScript finds the text files under the ignore rules, writes
// untracked.txt and prints git_status, then commits n.txt without an author
// flag and prints its SHA. It finds rather than lists, since list_files shows
// a directory's entries whatever the ignore rules say.
const ignoreScript = `print(find_files(pattern="*.txt")["files"])
write_file(path="untracked.txt", content="u")
print(git_status())
write_file(path="n.txt", content="n")
git_add(paths=["n.txt"])
print(git_commit(message="m")["sha"])`

func TestImageIgnoresHomeAndGitConfig(t *testing.T) {
	img := testImage(t)
	home := t.TempDir()
	for name, content := range map[string]string{
		".gitconfig":         homeConfig,
		"git/config":         homeConfig,
		"excl":               "hidden.txt\nuntracked.txt\n",
		"git/ignore":         "hidden.txt\nuntracked.txt\n",
		".config/git/ignore": "hidden.txt\nuntracked.txt\n",
	} {
		p := filepath.Join(home, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	system := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(system, []byte(homeConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	req := requestBody(t, ignoreScript)

	for _, c := range []struct {
		name string
		run  func(t *testing.T, dir string) result
	}{
		{"in the image with a HOME and an XDG_CONFIG_HOME", func(t *testing.T, dir string) result {
			return podmanRun(t, 5*time.Minute, req, "run", "--rm", "-i", "--userns=keep-id", "-v", dir+":/repo:Z",
				"-e", "HOME=/h", "-e", "XDG_CONFIG_HOME=/h", "-v", home+":/h:ro,Z", "-v", system+":/etc/gitconfig:ro,Z",
				img, "call", "--protect", "", "--request", "/dev/stdin")
		}},
		{"in the image with an empty HOME", func(t *testing.T, dir string) result {
			return podmanRun(t, 5*time.Minute, req, "run", "--rm", "-i", "--userns=keep-id", "-v", dir+":/repo:Z",
				"-e", "HOME=", "-v", system+":/etc/gitconfig:ro,Z",
				img, "call", "--protect", "", "--request", "/dev/stdin")
		}},
		{"outside the image without HOME", func(t *testing.T, dir string) result {
			var env []string
			for _, kv := range authorlessEnv() {
				if k, _, _ := strings.Cut(kv, "="); k != "HOME" && k != "XDG_CONFIG_HOME" {
					env = append(env, kv)
				}
			}
			return runIn(t, "", env, "call", "--dir", dir, "--protect", "", "--request", writeRequest(t, req))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newGitRepo(t, map[string]string{"hidden.txt": "h\n", "a.txt": "a\n"}).branch("fix/x", nil).checkout("fix/x")
			res := c.run(t, g.dir)
			if res.exit != 0 {
				t.Fatalf("exit %d, stderr %s", res.exit, res.stderr)
			}
			out := output(t, parseCall(t, res.stdout))
			ls := lines(out)
			if len(ls) != 3 {
				t.Fatalf("the script printed %q, want three lines", out)
			}
			if !strings.Contains(ls[0], `"hidden.txt"`) {
				t.Errorf("find_files printed %s, want it to find hidden.txt", ls[0])
			}
			if !strings.Contains(ls[1], "untracked.txt") {
				t.Errorf("git_status printed %s, want it to name untracked.txt", ls[1])
			}
			c, err := g.repo.CommitObject(g.ref("fix/x"))
			if err != nil {
				t.Fatal(err)
			}
			if c.Hash.String() != strings.TrimSpace(ls[2]) {
				t.Errorf("fix/x is %s, want the script's commit %s", c.Hash, ls[2])
			}
			for who, sig := range map[string]string{"author": c.Author.Name + " <" + c.Author.Email + ">",
				"committer": c.Committer.Name + " <" + c.Committer.Email + ">"} {
				if sig != "codebox <codebox@localhost>" {
					t.Errorf("the %s is %s, want codebox <codebox@localhost>", who, sig)
				}
			}
		})
	}
}

// worldReadable copies content into a file of mode 0o644, which a container
// running as any UID can read.
func worldReadable(t *testing.T, name string, content []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, content, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestImageKeepsTheDevelopersOwnership(t *testing.T) {
	img := testImage(t)
	if runtime.GOOS != "linux" {
		t.Skip("--userns=keep-id gives the developer's ownership only on a Linux host")
	}
	if res := podman(t, "info", "--format", "{{.Host.Security.Rootless}}"); strings.TrimSpace(res.stdout) != "true" {
		t.Skip("podman is not rootless, so --userns=keep-id does not map the developer's UID")
	}
	g := newGitRepo(t, map[string]string{"a.txt": "a\n"}).remote("origin", "https://127.0.0.1:1/r.git").branch("fix/x", nil).checkout("fix/x")
	start := time.Now().Add(-time.Second)
	req := requestBody(t, `write_file(path="new.txt", content="n")
git_add(paths=["new.txt"])
print(git_commit(message="m")["sha"])`)
	res := podmanRun(t, 5*time.Minute, req, "run", "--rm", "-i", "--userns=keep-id", "-v", g.dir+":/repo:Z",
		"-e", "CODEBOX_AUTHOR_NAME=Dev", "-e", "CODEBOX_AUTHOR_EMAIL=dev@x", "-e", "CODEBOX_PROTECT=",
		img, "call", "--request", "/dev/stdin")
	if res.exit != 0 {
		t.Fatalf("exit %d, stderr %s", res.exit, res.stderr)
	}
	output(t, parseCall(t, res.stdout))

	uid := os.Getuid()
	owned := func(p string) {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if owner, ok := fileOwner(fi); ok && owner != uid {
			t.Errorf("%s belongs to UID %d, want %d", p, owner, uid)
		}
	}
	owned(filepath.Join(g.dir, "new.txt"))
	err := filepath.WalkDir(filepath.Join(g.dir, ".git", "objects"), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if fi, err := d.Info(); err == nil && fi.ModTime().After(start) {
			owned(p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	c, err := g.reopen().CommitObject(g.ref("fix/x"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Author.Name != "Dev" || c.Author.Email != "dev@x" {
		t.Errorf("the commit's author is %s <%s>, want Dev <dev@x>", c.Author.Name, c.Author.Email)
	}
}

// harnessScript searches, creates and checks out fix/x, edits a.go, lists
// the clone with ls, and commits and pushes the edit, printing what each
// step returned that the test checks.
const harnessScript = `def must(x):
    if is_error(x):
        fail(x.error + ": " + x.detail)
    return x
print("found", len(must(code_search(query="needle"))["files"]))
must(git_branch(action="create", name="fix/x"))
must(git_checkout(target="fix/x"))
must(edit_file(path="a.go", edits=[{"old_string": "package sample", "new_string": "package sample // fixed"}]))
print("listed", must(run_command(argv=["ls"]))["output"].replace("\n", " "))
must(git_add(paths=["a.go"]))
print("committed", must(git_commit(message="fix: x"))["sha"])
must(git_push())`

func TestImageServesARemoteHarnessAsAnArbitraryUID(t *testing.T) {
	img := testImage(t)
	r := newCloneRemoteOn(t, "gtok", nil, testutil.GitServerOptions{Listen: "0.0.0.0:0", Hosts: []string{"host.containers.internal"}})
	token := worldReadable(t, "git-token", []byte("gtok\n"))
	ca := worldReadable(t, "git-ca.pem", r.CAPEM)
	cloneURL := "https://host.containers.internal:" + urlPort(t, r.URL) + "/repo.git"

	res := podman(t, "run", "-d", "--user", "54321:0", "--cap-drop=ALL", "--security-opt=no-new-privileges",
		"-p", "127.0.0.1::8080",
		"-v", token+":/run/secrets/git-token:ro,Z", "-v", ca+":/run/secrets/git-ca.pem:ro,Z",
		"-e", "CODEBOX_TOKEN=btok", "-e", "CODEBOX_GIT_TOKEN_FILE=/run/secrets/git-token",
		"-e", "CODEBOX_GIT_CA_FILE=/run/secrets/git-ca.pem", "-e", "CODEBOX_AUTHOR_NAME=Op", "-e", "CODEBOX_AUTHOR_EMAIL=op@x",
		img, "serve", "--listen", ":8080", "--clone-url", cloneURL, "--ref", "main", "--allow", "ls")
	if res.exit != 0 {
		t.Fatalf("podman run: exit %d, %s", res.exit, res.stderr)
	}
	id := strings.TrimSpace(res.stdout)
	t.Cleanup(func() { _ = exec.Command("podman", "rm", "-f", id).Run() })
	logs := func() string { l := podman(t, "logs", id); return l.stdout + l.stderr }

	running := func() bool {
		st := podman(t, "inspect", "-f", "{{.State.Running}}", id)
		return strings.TrimSpace(st.stdout) == "true"
	}
	testutil.Within(3*time.Minute, func() bool { return strings.Contains(logs(), servingLine) || !running() })
	if !strings.Contains(logs(), servingLine) {
		t.Fatalf("codebox did not start serving; logs:\n%s", logs())
	}
	port := podman(t, "port", id, "8080")
	addr := strings.TrimSpace(port.stdout)
	if port.exit != 0 || addr == "" {
		t.Fatalf("podman port: exit %d, %q %s", port.exit, port.stdout, port.stderr)
	}

	cs := connect(t, "http://"+addr+"/mcp", "btok")
	out := runScript(t, cs, harnessScript)
	_ = cs.Close()
	fields := map[string]string{}
	for _, l := range lines(out) {
		k, v, _ := strings.Cut(l, " ")
		fields[k] = v
	}
	if fields["found"] == "" || fields["found"] == "0" {
		t.Errorf("code_search found %q files, want at least one; output:\n%s", fields["found"], out)
	}
	if !strings.Contains(fields["listed"], "a.go") || !strings.Contains(fields["listed"], "README") {
		t.Errorf("ls listed %q, want the clone's files", fields["listed"])
	}

	if f := podman(t, "exec", id, "find", "/var/lib/codebox/index", "-name", "manifest.json"); strings.TrimSpace(f.stdout) == "" {
		t.Errorf("no manifest.json under /var/lib/codebox/index: exit %d, %s", f.exit, f.stderr)
	}
	if u := podman(t, "exec", id, "stat", "-c", "%u", "/repo/.git"); strings.TrimSpace(u.stdout) != "54321" {
		t.Errorf("/repo/.git belongs to %q, want 54321 (%s)", u.stdout, u.stderr)
	}
	podman(t, "stop", id)
	if w := podman(t, "wait", id); strings.TrimSpace(w.stdout) != "143" {
		t.Errorf("the container exited %q, want 143; logs:\n%s", w.stdout, logs())
	}

	remote, err := git.PlainOpen(r.Dir)
	if err != nil {
		t.Fatal(err)
	}
	fix, err := remote.Reference(plumbing.NewBranchReferenceName("fix/x"), true)
	if err != nil {
		t.Fatalf("the remote has no fix/x: %v; logs:\n%s", err, logs())
	}
	if fix.Hash().String() != fields["committed"] {
		t.Errorf("the remote's fix/x is %s, want the script's commit %s", fix.Hash(), fields["committed"])
	}
	if c, err := remote.CommitObject(fix.Hash()); err != nil || c.Author.Name != "Op" || c.Author.Email != "op@x" {
		t.Errorf("the remote's fix/x commit is %v (%v), want one by Op <op@x>", c, err)
	}
}
