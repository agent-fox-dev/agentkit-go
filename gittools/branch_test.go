package gittools

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/agent-fox-dev/agentkit-go/core"
	"github.com/agent-fox-dev/agentkit-go/tools"
)

// recordingIndex is a tools.Index that records every Invalidate.
type recordingIndex struct{ calls []string }

func (x *recordingIndex) Symbols(context.Context, tools.SymbolQuery) (tools.SymbolAnswer, bool, error) {
	return tools.SymbolAnswer{}, false, nil
}
func (x *recordingIndex) Tools() []core.Tool    { return nil }
func (x *recordingIndex) Close() error          { return nil }
func (x *recordingIndex) Invalidate(rel string) { x.calls = append(x.calls, rel) }

type checkoutData struct {
	Branch   string `json:"branch"`
	Head     string `json:"head"`
	Detached bool   `json:"detached"`
}

// annotate creates the annotated tag name at h, by the fixture's author.
func (f *fixture) annotate(name string, h plumbing.Hash) plumbing.Hash {
	f.t.Helper()
	ref, err := f.repo.CreateTag(name, h, &git.CreateTagOptions{
		Tagger: &object.Signature{Name: fixtureName, Email: fixtureEmail, When: t0}, Message: name})
	if err != nil {
		f.t.Fatal(err)
	}
	return ref.Hash()
}

func TestCheckout_SwitchesOrDetaches(t *testing.T) {
	f := newFixture(t)
	cm := f.commit("main", map[string]string{"a.txt": "m"})
	f.branch("fix/x", cm)
	f.checkout("fix/x")
	cf := f.commit("fix", map[string]string{"a.txt": "f"})
	f.annotate("v1", cf)
	f.checkout("main")
	r := f.open(testOptions())

	d := data[checkoutData](t, ok(t, call(t, r, "git_checkout", map[string]any{"target": "fix/x"})))
	if d != (checkoutData{"fix/x", cf.String(), false}) || f.read("a.txt") != "f" {
		t.Errorf("checkout fix/x = %+v, a.txt %q", d, f.read("a.txt"))
	}
	d = data[checkoutData](t, ok(t, call(t, r, "git_checkout", map[string]any{"target": cm.String()})))
	if d != (checkoutData{"", cm.String(), true}) || f.read("a.txt") != "m" {
		t.Errorf("checkout main's SHA = %+v, a.txt %q", d, f.read("a.txt"))
	}
	d = data[checkoutData](t, ok(t, call(t, r, "git_checkout", map[string]any{"target": "v1"})))
	if d != (checkoutData{"", cf.String(), true}) || f.head() != cf.String() {
		t.Errorf("checkout the tag v1 = %+v", d)
	}
}

func TestCheckout_RefusesADirtyWorktree(t *testing.T) {
	for _, staged := range []bool{false, true} {
		f := newFixture(t)
		c1 := f.commit("c1", map[string]string{"a.txt": "1"})
		f.branch("fix/x", c1)
		f.write("a.txt", "edited")
		if staged {
			f.stage("a.txt")
		}
		r := f.open(testOptions())
		before := data[statusData](t, ok(t, call(t, r, "git_status", nil)))
		res := call(t, r, "git_checkout", map[string]any{"target": "fix/x"})
		if res.OK || res.Error != "dirty_worktree" || !strings.Contains(res.Detail, "a.txt") {
			t.Errorf("staged %v: %+v, want dirty_worktree naming a.txt", staged, res)
		}
		after := data[statusData](t, ok(t, call(t, r, "git_status", nil)))
		if after.Branch != "main" || !slices.Equal(after.Files, before.Files) || f.read("a.txt") != "edited" {
			t.Errorf("staged %v: on %s, status %+v (was %+v), a.txt %q", staged, after.Branch, after.Files, before.Files, f.read("a.txt"))
		}
	}
	f := newFixture(t)
	c1 := f.commit("c1", map[string]string{"a.txt": "1"})
	f.branch("fix/x", c1)
	f.write("u.txt", "untracked")
	ok(t, call(t, f.open(testOptions()), "git_checkout", map[string]any{"target": "fix/x"}))
	if f.read("u.txt") != "untracked" {
		t.Errorf("the untracked u.txt became %q", f.read("u.txt"))
	}
}

type mergeData struct {
	Branch      string `json:"branch"`
	Old         string `json:"old"`
	New         string `json:"new"`
	FastForward bool   `json:"fast_forward"`
}

func TestMerge_FastForwards(t *testing.T) {
	f := newFixture(t)
	c1 := f.commit("c1", map[string]string{"a.txt": "1"})
	f.branch("fix/x", c1)
	f.checkout("fix/x")
	f.commit("c2", map[string]string{"a.txt": "2"})
	c3 := f.commit("c3", map[string]string{"a.txt": "3", "b.txt": "b"})
	f.checkout("main")
	r := f.open(testOptions())

	d := data[mergeData](t, ok(t, call(t, r, "git_merge", map[string]any{"ref": "fix/x"})))
	if d != (mergeData{"main", c1.String(), c3.String(), true}) || f.ref("refs/heads/main") != c3.String() || f.read("a.txt") != "3" || f.read("b.txt") != "b" {
		t.Errorf("fast-forward = %+v, main %s", d, f.ref("refs/heads/main"))
	}
	if s := data[statusData](t, ok(t, call(t, r, "git_status", nil))); len(s.Files) != 0 {
		t.Errorf("the index or the tree is not C3's: %+v", s.Files)
	}
	for _, ref := range []string{"fix/x", c1.String()} {
		d := data[mergeData](t, ok(t, call(t, r, "git_merge", map[string]any{"ref": ref})))
		if d != (mergeData{"main", c3.String(), c3.String(), false}) || f.ref("refs/heads/main") != c3.String() || f.read("a.txt") != "3" {
			t.Errorf("merge %s when up to date = %+v", ref, d)
		}
	}
}

func TestMerge_RefusesDivergedHistory(t *testing.T) {
	f := newFixture(t)
	c1 := f.commit("c1", map[string]string{"a.txt": "1"})
	f.branch("fix/x", c1)
	c2 := f.commit("c2", map[string]string{"a.txt": "2"})
	f.checkout("fix/x")
	f.commit("c3", map[string]string{"b.txt": "3"})
	f.checkout("main")
	f.write("u.txt", "u")
	r := f.open(testOptions())
	before := data[statusData](t, ok(t, call(t, r, "git_status", nil)))
	res := call(t, r, "git_merge", map[string]any{"ref": "fix/x"})
	if res.OK || res.Error != "not_fast_forward" || !strings.Contains(res.Detail, "fix/x") || f.ref("refs/heads/main") != c2.String() {
		t.Fatalf("merge diverged = %+v, main %s", res, f.ref("refs/heads/main"))
	}
	after := data[statusData](t, ok(t, call(t, r, "git_status", nil)))
	if !slices.Equal(after.Files, before.Files) || f.read("a.txt") != "2" || f.onDisk("b.txt") {
		t.Errorf("the index or the tree changed: %+v, was %+v", after.Files, before.Files)
	}
}

func TestReset_MovesTheBranch(t *testing.T) {
	for _, tc := range []struct {
		mode    string
		status  []statusFile
		content string
	}{
		{"soft", []statusFile{{"a.txt", "M", " "}}, "2"},
		{"mixed", []statusFile{{"a.txt", " ", "M"}}, "2"},
		{"hard", []statusFile{}, "1"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			f := newFixture(t)
			c1 := f.commit("c1", map[string]string{"a.txt": "1"})
			c2 := f.commit("c2", map[string]string{"a.txt": "2", "b.txt": "b"})
			f.write("u.txt", "untracked")
			r := f.open(testOptions())
			d := data[struct {
				Branch string `json:"branch"`
				Old    string `json:"old"`
				New    string `json:"new"`
				Mode   string `json:"mode"`
			}](t, ok(t, call(t, r, "git_reset", map[string]any{"ref": c1.String(), "mode": tc.mode})))
			if d.Branch != "main" || d.Old != c2.String() || d.New != c1.String() || d.Mode != tc.mode || f.ref("refs/heads/main") != c1.String() {
				t.Errorf("reset = %+v", d)
			}
			s := data[statusData](t, ok(t, call(t, r, "git_status", nil)))
			s.Files = slices.DeleteFunc(s.Files, func(f statusFile) bool { return f.Path != "a.txt" })
			if !slices.Equal(s.Files, tc.status) || f.read("a.txt") != tc.content {
				t.Errorf("status %+v, a.txt %q; want %+v, %q", s.Files, f.read("a.txt"), tc.status, tc.content)
			}
			if !f.onDisk("u.txt") || f.onDisk("b.txt") != (tc.mode != "hard") {
				t.Errorf("untracked u.txt kept %v, b.txt (tracked only by C2) on disk %v", f.onDisk("u.txt"), f.onDisk("b.txt"))
			}
		})
	}
}

// moveFixture has main at C1 (a.txt "1"), fix/x at C2 (a.txt "2", a child
// of C1) and same at C1, with main checked out.
func moveFixture(t *testing.T) (*fixture, plumbing.Hash, plumbing.Hash) {
	t.Helper()
	f := newFixture(t)
	c1 := f.commit("c1", map[string]string{"a.txt": "1"})
	f.branch("fix/x", c1)
	f.branch("same", c1)
	f.checkout("fix/x")
	c2 := f.commit("c2", map[string]string{"a.txt": "2"})
	f.checkout("main")
	return f, c1, c2
}

func TestWrites_InvalidateTheSearchIndex(t *testing.T) {
	edit := func(f *fixture) { f.write("a.txt", "edited") }
	stage := func(f *fixture) { f.write("a.txt", "edited"); f.stage("a.txt") }
	for _, tc := range []struct {
		name  string
		setup func(*fixture)
		tool  string
		in    map[string]any
		want  int
	}{
		{"restore", edit, "git_restore", map[string]any{"paths": []string{"a.txt"}}, 1},
		{"restore staged", stage, "git_restore", map[string]any{"paths": []string{"a.txt"}, "staged": true}, 0},
		{"checkout another commit", nil, "git_checkout", map[string]any{"target": "fix/x"}, 1},
		{"checkout the same commit", nil, "git_checkout", map[string]any{"target": "same"}, 0},
		{"merge fast-forward", nil, "git_merge", map[string]any{"ref": "fix/x"}, 1},
		{"merge up to date", nil, "git_merge", map[string]any{"ref": "same"}, 0},
		{"reset hard", edit, "git_reset", map[string]any{"mode": "hard"}, 1},
		{"reset mixed", stage, "git_reset", map[string]any{"mode": "mixed"}, 0},
		{"reset soft", nil, "git_reset", map[string]any{"mode": "soft"}, 0},
		{"add", edit, "git_add", map[string]any{"paths": []string{"a.txt"}}, 0},
		{"commit", stage, "git_commit", map[string]any{"message": "m"}, 0},
		{"branch create", nil, "git_branch", map[string]any{"action": "create", "name": "y"}, 0},
		{"tag create", nil, "git_tag", map[string]any{"action": "create", "name": "t"}, 0},
		{"status", nil, "git_status", nil, 0},
		{"checkout refused", edit, "git_checkout", map[string]any{"target": "fix/x"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _, _ := moveFixture(t)
			if tc.setup != nil {
				tc.setup(f)
			}
			idx := &recordingIndex{}
			opts := testOptions()
			opts.Index = idx
			res := call(t, f.open(opts), tc.tool, tc.in)
			if refused := strings.HasSuffix(tc.name, "refused"); res.OK == refused {
				t.Fatalf("%s: %+v, want OK %v", tc.tool, res, !refused)
			}
			if len(idx.calls) != tc.want || slices.ContainsFunc(idx.calls, func(s string) bool { return s != "" }) {
				t.Errorf("Invalidate calls = %q, want %d with \"\"", idx.calls, tc.want)
			}
		})
	}
}

// recorded is a Repo over f whose ref changes are appended to the slice
// returned.
func recorded(f *fixture) (*Repo, *[]RefChange) {
	var got []RefChange
	opts := testOptions()
	opts.OnRefChange = func(c RefChange) { got = append(got, c) }
	return f.open(opts), &got
}

func TestWrites_ReportRefChanges(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, f *fixture, r *Repo, c1, c2 plumbing.Hash) []RefChange
	}{
		{"branch delete", func(t *testing.T, f *fixture, r *Repo, c1, c2 plumbing.Hash) []RefChange {
			ok(t, call(t, r, "git_branch", map[string]any{"action": "delete", "name": "same"}))
			return []RefChange{{Tool: "git_branch", Op: "branch_delete", Ref: "refs/heads/same", Old: c1.String()}}
		}},
		{"merge", func(t *testing.T, f *fixture, r *Repo, c1, c2 plumbing.Hash) []RefChange {
			ok(t, call(t, r, "git_merge", map[string]any{"ref": "fix/x"}))
			return []RefChange{{Tool: "git_merge", Op: "merge", Ref: "refs/heads/main", Old: c1.String(), New: c2.String()}}
		}},
		{"reset", func(t *testing.T, f *fixture, r *Repo, c1, c2 plumbing.Hash) []RefChange {
			f.branch("main", c2)
			ok(t, call(t, r, "git_reset", map[string]any{"ref": c1.String()}))
			return []RefChange{{Tool: "git_reset", Op: "reset", Ref: "refs/heads/main", Old: c2.String(), New: c1.String()}}
		}},
		{"commit", func(t *testing.T, f *fixture, r *Repo, c1, c2 plumbing.Hash) []RefChange {
			f.write("a.txt", "new")
			f.stage("a.txt")
			sha := data[commitData](t, ok(t, call(t, r, "git_commit", map[string]any{"message": "m"}))).SHA
			return []RefChange{{Tool: "git_commit", Op: "commit", Ref: "refs/heads/main", Old: c1.String(), New: sha}}
		}},
		{"branch create", func(t *testing.T, f *fixture, r *Repo, c1, c2 plumbing.Hash) []RefChange {
			ok(t, call(t, r, "git_branch", map[string]any{"action": "create", "name": "y"}))
			return []RefChange{{Tool: "git_branch", Op: "branch_create", Ref: "refs/heads/y", New: c1.String()}}
		}},
		{"checkout", func(t *testing.T, f *fixture, r *Repo, c1, c2 plumbing.Hash) []RefChange {
			ok(t, call(t, r, "git_checkout", map[string]any{"target": "fix/x"}))
			return []RefChange{{Tool: "git_checkout", Op: "checkout", Ref: "HEAD", Old: c1.String(), New: c2.String()}}
		}},
		{"checkout of another branch at the same commit", func(t *testing.T, f *fixture, r *Repo, c1, c2 plumbing.Hash) []RefChange {
			ok(t, call(t, r, "git_checkout", map[string]any{"target": "same"}))
			return []RefChange{{Tool: "git_checkout", Op: "checkout", Ref: "HEAD", Old: c1.String(), New: c1.String()}}
		}},
		{"tag create and delete", func(t *testing.T, f *fixture, r *Repo, c1, c2 plumbing.Hash) []RefChange {
			ok(t, call(t, r, "git_tag", map[string]any{"action": "create", "name": "v2", "message": "rel"}))
			obj := f.ref("refs/tags/v2")
			if raw, err := f.repo.Reference("refs/tags/v2", false); err == nil {
				obj = raw.Hash().String()
			}
			ok(t, call(t, r, "git_tag", map[string]any{"action": "delete", "name": "v2"}))
			return []RefChange{
				{Tool: "git_tag", Op: "tag_create", Ref: "refs/tags/v2", New: obj},
				{Tool: "git_tag", Op: "tag_delete", Ref: "refs/tags/v2", Old: obj},
			}
		}},
		{"commit on a detached HEAD", func(t *testing.T, f *fixture, r *Repo, c1, c2 plumbing.Hash) []RefChange {
			f.detach(c1)
			f.write("a.txt", "new")
			f.stage("a.txt")
			sha := data[commitData](t, ok(t, call(t, r, "git_commit", map[string]any{"message": "m"}))).SHA
			return []RefChange{{Tool: "git_commit", Op: "commit", Ref: "HEAD", Old: c1.String(), New: sha}}
		}},
		{"reset on a detached HEAD", func(t *testing.T, f *fixture, r *Repo, c1, c2 plumbing.Hash) []RefChange {
			f.detach(c2)
			ok(t, call(t, r, "git_reset", map[string]any{"ref": c1.String()}))
			return []RefChange{{Tool: "git_reset", Op: "reset", Ref: "HEAD", Old: c2.String(), New: c1.String()}}
		}},
		{"a hard reset to HEAD reports nothing", func(t *testing.T, f *fixture, r *Repo, c1, c2 plumbing.Hash) []RefChange {
			f.write("a.txt", "edited")
			ok(t, call(t, r, "git_reset", map[string]any{"mode": "hard"}))
			return nil
		}},
		{"a merge of an ancestor reports nothing", func(t *testing.T, f *fixture, r *Repo, c1, c2 plumbing.Hash) []RefChange {
			ok(t, call(t, r, "git_merge", map[string]any{"ref": "same"}))
			return nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, c1, c2 := moveFixture(t)
			r, got := recorded(f)
			want := tc.run(t, f, r, c1, c2)
			if !slices.Equal(*got, want) {
				t.Errorf("ref changes = %+v, want %+v", *got, want)
			}
		})
	}
}

func TestRefusedWrites_ReportNothing(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(f *fixture)
		tool  string
		in    map[string]any
	}{
		{"commit with nothing staged", nil, "git_commit", map[string]any{"message": "m"}},
		{"merge diverged", func(f *fixture) {
			f.commit("c3", map[string]string{"b.txt": "3"})
		}, "git_merge", map[string]any{"ref": "fix/x"}},
		{"checkout dirty", func(f *fixture) { f.write("a.txt", "edited") }, "git_checkout", map[string]any{"target": "fix/x"}},
		{"delete the current branch", nil, "git_branch", map[string]any{"action": "delete", "name": "main"}},
		{"create an existing tag", func(f *fixture) { f.tag("v1", plumbing.NewHash(f.head())) }, "git_tag", map[string]any{"action": "create", "name": "v1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _, _ := moveFixture(t)
			if tc.setup != nil {
				tc.setup(f)
			}
			r, got := recorded(f)
			before := f.refs()
			if res := call(t, r, tc.tool, tc.in); res.OK {
				t.Fatalf("%s succeeded", tc.tool)
			}
			if after := f.refs(); !maps.Equal(after, before) || len(*got) != 0 {
				t.Errorf("refs %v (was %v), ref changes %+v", after, before, *got)
			}
		})
	}
}

// readOnly makes rel and the checkout's root unwritable until the test ends,
// so no write to rel can succeed; the test skips as root, which writes
// anyway.
func (f *fixture) readOnly(rel string) {
	f.t.Helper()
	if os.Geteuid() == 0 {
		f.t.Skip("root writes a read-only file")
	}
	p := filepath.Join(f.dir, filepath.FromSlash(rel))
	for _, x := range []struct {
		path string
		mode os.FileMode
	}{{p, 0o444}, {f.dir, 0o555}} {
		if err := os.Chmod(x.path, x.mode); err != nil {
			f.t.Fatal(err)
		}
	}
	f.t.Cleanup(func() {
		_ = os.Chmod(f.dir, 0o755)
		_ = os.Chmod(p, 0o644)
	})
}

func TestWrites_ReportAMoveThatFailedHalfway(t *testing.T) {
	for _, tc := range []struct {
		tool string
		in   map[string]any
	}{
		{"git_reset", map[string]any{"ref": "fix/x", "mode": "hard"}},
		{"git_checkout", map[string]any{"target": "fix/x"}},
		{"git_merge", map[string]any{"ref": "fix/x"}},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			f, c1, _ := moveFixture(t)
			f.readOnly("a.txt")
			idx := &recordingIndex{}
			opts := testOptions()
			opts.Index = idx
			var changes []RefChange
			opts.OnRefChange = func(c RefChange) { changes = append(changes, c) }
			r := f.open(opts)
			res := call(t, r, tc.tool, tc.in)
			if res.OK {
				t.Fatalf("%s wrote a read-only file: %+v", tc.tool, res)
			}
			now := f.head()
			if now == c1.String() {
				if len(changes) != 0 {
					t.Errorf("HEAD did not move, yet ref changes %+v", changes)
				}
				return
			}
			if len(changes) != 1 || changes[0].Tool != tc.tool || changes[0].Old != c1.String() || changes[0].New != now {
				t.Errorf("HEAD moved %s -> %s before the failure; ref changes %+v", c1, now, changes)
			}
			if len(idx.calls) != 1 {
				t.Errorf("Invalidate calls = %q, want one", idx.calls)
			}
		})
	}
}

func TestMoves_RefuseToOverwriteAnUntrackedFile(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, f *fixture) core.ToolResult
	}{
		{"checkout", func(t *testing.T, f *fixture) core.ToolResult {
			return call(t, f.open(testOptions()), "git_checkout", map[string]any{"target": "fix/x"})
		}},
		{"merge", func(t *testing.T, f *fixture) core.ToolResult {
			return call(t, f.open(testOptions()), "git_merge", map[string]any{"ref": "fix/x"})
		}},
		{"pull", func(t *testing.T, f *fixture) core.ToolResult {
			s := serve(t, f, "origin", serverOptions{})
			s.commit("main", map[string]string{"new.txt": "from the server"})
			opts := testOptions()
			opts.CABundle = s.CAPEM
			return call(t, f.open(opts), "git_pull", nil)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			c1 := f.commit("c1", map[string]string{"a.txt": "1"})
			f.branch("fix/x", c1)
			f.checkout("fix/x")
			f.commit("c2", map[string]string{"new.txt": "tracked on fix/x"})
			f.checkout("main")
			f.write("new.txt", "precious untracked work")
			res := tc.run(t, f)
			if res.OK || res.Error != "dirty_worktree" || !strings.Contains(res.Detail, "new.txt") {
				t.Errorf("%+v, want dirty_worktree naming new.txt", res)
			}
			if f.read("new.txt") != "precious untracked work" || f.ref("refs/heads/main") != c1.String() {
				t.Errorf("new.txt %q, main %s", f.read("new.txt"), f.ref("refs/heads/main"))
			}
		})
	}
}
