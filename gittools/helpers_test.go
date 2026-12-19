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
