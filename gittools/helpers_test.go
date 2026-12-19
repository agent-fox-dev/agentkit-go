package gittools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/agent-fox-dev/agentkit-go/core"
	"github.com/agent-fox-dev/agentkit-go/internal/testutil"
)

// t0 is the time of a fixture's first commit; each later commit is a minute
// after the one before, unless the test gives the time.
var t0 = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// fixtureAuthor is the author and committer of every commit a fixture makes.
const (
	fixtureName  = "Fixture Author"
	fixtureEmail = "fixture@example.com"
)

// testOptions are the options every test starts from outside the tests of
// protection: no branch is protected.
func testOptions() Options {
	return Options{Protect: []string{}}
}

// A fixture is a repository on disk that a test builds with go-git, with
// main as its initial branch.
type fixture struct {
	t    *testing.T
	dir  string
	repo *git.Repository
	wt   *git.Worktree
	n    int // commits made, for the clock
}

// newFixture is an empty repository in a temporary directory, in a hermetic
// git environment.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	testutil.Hermetic(t)
	dir := t.TempDir()
	r, err := git.PlainInitWithOptions(dir, &git.PlainInitOptions{
		InitOptions: git.InitOptions{DefaultBranch: plumbing.Main},
	})
	if err != nil {
		t.Fatal(err)
	}
	wt, err := r.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{t: t, dir: dir, repo: r, wt: wt}
}

// write writes content to the working-tree file rel, creating its parents.
func (f *fixture) write(rel, content string) {
	f.t.Helper()
	p := filepath.Join(f.dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// remove deletes the working-tree file rel.
func (f *fixture) remove(rel string) {
	f.t.Helper()
	if err := os.Remove(filepath.Join(f.dir, filepath.FromSlash(rel))); err != nil {
		f.t.Fatal(err)
	}
}

// stage adds each path to the index; a path missing from disk stages its
// deletion.
func (f *fixture) stage(paths ...string) {
	f.t.Helper()
	for _, p := range paths {
		if _, err := os.Stat(filepath.Join(f.dir, filepath.FromSlash(p))); os.IsNotExist(err) {
			if _, err := f.wt.Remove(p); err != nil {
				f.t.Fatal(err)
			}
			continue
		}
		if _, err := f.wt.Add(p); err != nil {
			f.t.Fatal(err)
		}
	}
}

// commit writes files (an empty string content deletes the file), stages
// every change and commits on HEAD at the fixture's next minute.
func (f *fixture) commit(msg string, files map[string]string) plumbing.Hash {
	f.t.Helper()
	f.n++
	return f.commitAt(msg, files, t0.Add(time.Duration(f.n)*time.Minute))
}

// commitAt is commit at the time when.
func (f *fixture) commitAt(msg string, files map[string]string, when time.Time) plumbing.Hash {
	f.t.Helper()
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if files[k] == deleted {
			f.remove(k)
			f.stage(k)
			continue
		}
		f.write(k, files[k])
		f.stage(k)
	}
	sig := &object.Signature{Name: fixtureName, Email: fixtureEmail, When: when}
	h, err := f.wt.Commit(msg, &git.CommitOptions{Author: sig, Committer: sig, AllowEmptyCommits: true})
	if err != nil {
		f.t.Fatal(err)
	}
	return h
}

// deleted is the content commit takes to delete a file.
const deleted = "\x00"

// addRemote adds the remote name with the one URL url.
func (f *fixture) addRemote(name, url string) {
	f.t.Helper()
	if _, err := f.repo.CreateRemote(&config.RemoteConfig{Name: name, URLs: []string{url}}); err != nil {
		f.t.Fatal(err)
	}
}

// open is New over the fixture's directory, failing the test on an error.
func (f *fixture) open(opts Options) *Repo {
	f.t.Helper()
	r, err := New(f.dir, opts)
	if err != nil {
		f.t.Fatal(err)
	}
	return r
}

// call runs the tool name of r with input marshalled as JSON.
func call(t *testing.T, r *Repo, name string, input any) core.ToolResult {
	t.Helper()
	return callCtx(t, context.Background(), r, name, input)
}

// callCtx is call with the context ctx.
func callCtx(t *testing.T, ctx context.Context, r *Repo, name string, input any) core.ToolResult {
	t.Helper()
	var raw json.RawMessage = []byte("{}")
	if input != nil {
		b, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		raw = b
	}
	for _, tl := range r.Tools() {
		if tl.Name == name {
			return tl.Execute(ctx, raw)
		}
	}
	t.Fatalf("no tool %s among %v", name, toolNames(r.Tools()))
	return core.ToolResult{}
}

// toolNames are the names of ts in order.
func toolNames(ts []core.Tool) []string {
	var out []string
	for _, tl := range ts {
		out = append(out, tl.Name)
	}
	return out
}

// entries are the names in dir, sorted.
func entries(t *testing.T, dir string) []string {
	t.Helper()
	des, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, de := range des {
		out = append(out, de.Name())
	}
	slices.Sort(out)
	return out
}

// setRef points the full ref name at h.
func (f *fixture) setRef(name string, h plumbing.Hash) {
	f.t.Helper()
	if err := f.repo.Storer.SetReference(plumbing.NewHashReference(plumbing.ReferenceName(name), h)); err != nil {
		f.t.Fatal(err)
	}
}

// branch creates or moves the local branch name to h.
func (f *fixture) branch(name string, h plumbing.Hash) {
	f.t.Helper()
	f.setRef("refs/heads/"+name, h)
}

// checkout switches HEAD, the index and the working tree to the branch
// name, discarding changes.
func (f *fixture) checkout(name string) {
	f.t.Helper()
	if err := f.wt.Checkout(&git.CheckoutOptions{Branch: plumbing.NewBranchReferenceName(name), Force: true}); err != nil {
		f.t.Fatal(err)
	}
}

// detach checks out h with HEAD detached, discarding changes.
func (f *fixture) detach(h plumbing.Hash) {
	f.t.Helper()
	if err := f.wt.Checkout(&git.CheckoutOptions{Hash: h, Force: true}); err != nil {
		f.t.Fatal(err)
	}
}

// ref is the SHA the full ref name resolves to, or "" when it does not
// exist.
func (f *fixture) ref(name string) string {
	f.t.Helper()
	r, err := f.repo.Reference(plumbing.ReferenceName(name), true)
	if err != nil {
		return ""
	}
	return r.Hash().String()
}

// head is HEAD's SHA.
func (f *fixture) head() string {
	f.t.Helper()
	return f.ref("HEAD")
}

// ok fails the test unless res is a success.
func ok(t *testing.T, res core.ToolResult) core.ToolResult {
	t.Helper()
	if !res.OK {
		t.Fatalf("result failed: %s: %s", res.Error, res.Detail)
	}
	return res
}

// data decodes res.Data, through JSON, into a T.
func data[T any](t *testing.T, res core.ToolResult) T {
	t.Helper()
	var v T
	b, err := json.Marshal(res.Data)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("decode %s: %v", b, err)
	}
	return v
}

// commitMerge commits HEAD's index with the parents parents at when.
func (f *fixture) commitMerge(msg string, when time.Time, parents ...plumbing.Hash) plumbing.Hash {
	f.t.Helper()
	sig := &object.Signature{Name: fixtureName, Email: fixtureEmail, When: when}
	h, err := f.wt.Commit(msg, &git.CommitOptions{Author: sig, Committer: sig, Parents: parents, AllowEmptyCommits: true})
	if err != nil {
		f.t.Fatal(err)
	}
	return h
}

// tag creates the lightweight tag name at h.
func (f *fixture) tag(name string, h plumbing.Hash) {
	f.t.Helper()
	f.setRef("refs/tags/"+name, h)
}

// pointHEAD makes HEAD a symbolic ref to the branch name without touching
// the index or the working tree.
func (f *fixture) pointHEAD(name string) {
	f.t.Helper()
	ref := plumbing.NewSymbolicReference(plumbing.HEAD, plumbing.NewBranchReferenceName(name))
	if err := f.repo.Storer.SetReference(ref); err != nil {
		f.t.Fatal(err)
	}
}

// refs is every ref of the repository with the SHA it resolves to.
func (f *fixture) refs() map[string]string {
	f.t.Helper()
	out := map[string]string{}
	it, err := f.repo.References()
	if err != nil {
		f.t.Fatal(err)
	}
	_ = it.ForEach(func(r *plumbing.Reference) error {
		out[r.Name().String()] = f.ref(r.Name().String())
		return nil
	})
	out["HEAD"] = f.head()
	return out
}

// read is the working-tree file rel's content.
func (f *fixture) read(rel string) string {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(f.dir, filepath.FromSlash(rel)))
	if err != nil {
		f.t.Fatal(err)
	}
	return string(b)
}

// onDisk reports whether the working tree has the file rel.
func (f *fixture) onDisk(rel string) bool {
	f.t.Helper()
	_, err := os.Lstat(filepath.Join(f.dir, filepath.FromSlash(rel)))
	return err == nil
}
