package gittools

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"

	"github.com/agent-fox-dev/agentkit-go/core"
)

// offline is a remote URL New accepts and nothing contacts.
const offline = "https://example.invalid/repo.git"

func TestProtected_DefaultsAndOverrides(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(f *fixture, c plumbing.Hash)
		opts  Options
		want  []string
	}{
		{"the remote's default branch", func(f *fixture, c plumbing.Hash) {
			f.addRemote("origin", offline)
			f.setRef("refs/remotes/origin/trunk", c)
			f.remoteHEAD("origin", "trunk")
			f.branch("fix/x", c)
			f.checkout("fix/x")
		}, Options{}, []string{"trunk"}},
		{"the branch HEAD is on when the remote has no HEAD", func(f *fixture, c plumbing.Hash) {
			f.addRemote("origin", offline)
			f.setRef("refs/remotes/origin/main", c)
			f.branch("dev", c)
			f.checkout("dev")
		}, Options{}, []string{"dev"}},
		{"none with no remote and HEAD detached", func(f *fixture, c plumbing.Hash) {
			f.detach(c)
		}, Options{}, []string{}},
		{"the branch HEAD is on when no remote is allowed", func(f *fixture, c plumbing.Hash) {
			f.addRemote("origin", offline)
			f.setRef("refs/remotes/origin/main", c)
			f.remoteHEAD("origin", "main")
			f.branch("dev", c)
			f.checkout("dev")
		}, Options{Remotes: []string{}}, []string{"dev"}},
		{"the first allowed remote's default branch", func(f *fixture, c plumbing.Hash) {
			f.addRemote("origin", offline)
			f.addRemote("upstream", "https://upstream.invalid/repo.git")
			f.setRef("refs/remotes/origin/main", c)
			f.remoteHEAD("origin", "main")
			f.setRef("refs/remotes/upstream/dev", c)
			f.remoteHEAD("upstream", "dev")
			f.branch("fix/x", c)
			f.checkout("fix/x")
		}, Options{Remotes: []string{"upstream"}}, []string{"dev"}},
		{"patterns as given", nil, Options{Protect: []string{"release/*"}}, []string{"release/*"}},
		{"none when the patterns are empty", nil, Options{Protect: []string{}}, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			c := f.commit("c1", map[string]string{"a.txt": "1"})
			if tc.setup != nil {
				tc.setup(f, c)
			}
			if got := f.open(tc.opts).Protected(); !slices.Equal(got, tc.want) {
				t.Errorf("Protected() = %q, want %q", got, tc.want)
			}
		})
	}
}

// commitOn stages a change on branch, checked out, and calls git_commit.
func commitOn(t *testing.T, f *fixture, r *Repo, branch string) core.ToolResult {
	t.Helper()
	f.checkout(branch)
	f.write("a.txt", "change on "+branch)
	f.stage("a.txt")
	return call(t, r, "git_commit", map[string]any{"message": "m"})
}

func TestProtected_MatchesPatterns(t *testing.T) {
	for _, tc := range []struct {
		branch    string
		protected bool
	}{
		{"main", true}, {"release/1.0", true}, {"fix/x", false},
		{"releases", false}, {"mainline", false}, {"release/a/b", false},
	} {
		t.Run(tc.branch, func(t *testing.T) {
			f := newFixture(t)
			c := f.commit("c1", map[string]string{"a.txt": "1"})
			f.branch(tc.branch, c)
			opts := testOptions()
			opts.Protect = []string{"main", "release/*"}
			res := commitOn(t, f, f.open(opts), tc.branch)
			if tc.protected != (res.Error == "protected_branch") || !tc.protected && !res.OK {
				t.Errorf("git_commit on %s = %+v, protected %v", tc.branch, res, tc.protected)
			}
		})
	}
	f := newFixture(t)
	f.commit("c1", map[string]string{"a.txt": "1"})
	ok(t, commitOn(t, f, f.open(testOptions()), "main"))
}

// protectFixture has main at C1, the branch b at C1 (unless it is main),
// ahead at C2 (a child of C1) and side at C1, with main checked out.
func protectFixture(t *testing.T, b string) (*fixture, plumbing.Hash, plumbing.Hash) {
	t.Helper()
	f := newFixture(t)
	c1 := f.commit("c1", map[string]string{"a.txt": "1"})
	f.branch("ahead", c1)
	f.branch("side", c1)
	if b != "main" {
		f.branch(b, c1)
	}
	f.checkout("ahead")
	c2 := f.commit("c2", map[string]string{"a.txt": "2"})
	f.checkout("main")
	return f, c1, c2
}

// localWrite is a write a protected branch b refuses: setup prepares f
// and completes opts, and answers the call to make and the server it may
// reach.
type localWrite struct {
	name  string
	setup func(t *testing.T, f *fixture, b string, opts *Options, c2 plumbing.Hash) (string, map[string]any, *gitServer)
}

var localWrites = []localWrite{
	{"commit", func(t *testing.T, f *fixture, b string, _ *Options, _ plumbing.Hash) (string, map[string]any, *gitServer) {
		f.checkout(b)
		f.write("a.txt", "change on "+b)
		f.stage("a.txt")
		return "git_commit", map[string]any{"message": "m"}, nil
	}},
	{"merge", func(t *testing.T, f *fixture, b string, _ *Options, _ plumbing.Hash) (string, map[string]any, *gitServer) {
		f.checkout(b)
		return "git_merge", map[string]any{"ref": "ahead"}, nil
	}},
	{"reset", func(t *testing.T, f *fixture, b string, _ *Options, c2 plumbing.Hash) (string, map[string]any, *gitServer) {
		f.branch(b, c2)
		f.checkout(b)
		return "git_reset", map[string]any{"ref": "HEAD~1"}, nil
	}},
	{"pull", func(t *testing.T, f *fixture, b string, opts *Options, _ plumbing.Hash) (string, map[string]any, *gitServer) {
		s := serve(t, f, "origin", serverOptions{})
		s.commit(b, map[string]string{"s.txt": "server"})
		f.checkout(b)
		opts.CABundle = s.CAPEM
		return "git_pull", nil, s
	}},
	{"delete", func(t *testing.T, f *fixture, b string, _ *Options, _ plumbing.Hash) (string, map[string]any, *gitServer) {
		f.checkout("side")
		return "git_branch", map[string]any{"action": "delete", "name": b}, nil
	}},
}

func TestProtected_RefusesLocalWrites(t *testing.T) {
	for _, tc := range []struct {
		branch, pattern string
		protected       bool
	}{
		{"main", "main", true},
		{"release/1.0", "release/*", true},
		{"fix/x", "main", false},
	} {
		for _, w := range localWrites {
			t.Run(w.name+" "+tc.branch, func(t *testing.T) {
				f, _, c2 := protectFixture(t, tc.branch)
				var changes []RefChange
				opts := testOptions()
				opts.Protect = []string{tc.pattern}
				opts.OnRefChange = func(c RefChange) { changes = append(changes, c) }
				tool, in, s := w.setup(t, f, tc.branch, &opts, c2)
				r := f.open(opts)
				refs := f.refs()
				status := data[statusData](t, ok(t, call(t, r, "git_status", nil)))
				content := f.read("a.txt")
				res := call(t, r, tool, in)
				if !tc.protected {
					ok(t, res)
					return
				}
				if res.OK || res.Error != "protected_branch" || !strings.Contains(res.Detail, tc.branch) || !strings.Contains(res.Detail, tc.pattern) {
					t.Fatalf("%+v, want protected_branch naming %s and %s", res, tc.branch, tc.pattern)
				}
				after := data[statusData](t, ok(t, call(t, r, "git_status", nil)))
				if now := f.refs(); !maps.Equal(now, refs) || len(changes) != 0 {
					t.Errorf("refs %v (were %v), ref changes %+v", now, refs, changes)
				}
				if !slices.Equal(after.Files, status.Files) || f.read("a.txt") != content {
					t.Errorf("status %+v (was %+v), a.txt %q (was %q)", after.Files, status.Files, f.read("a.txt"), content)
				}
				if s != nil && s.count() != 0 {
					t.Errorf("%d requests reached the server", s.count())
				}
			})
		}
	}
	t.Run("an up-to-date merge and a hard reset to HEAD", func(t *testing.T) {
		f, c1, _ := protectFixture(t, "main")
		f.branch("old", c1)
		opts := testOptions()
		opts.Protect = []string{"main"}
		r := f.open(opts)
		ok(t, call(t, r, "git_merge", map[string]any{"ref": "old"}))
		f.write("a.txt", "edit")
		ok(t, call(t, r, "git_reset", map[string]any{"mode": "hard"}))
		if f.ref("refs/heads/main") != c1.String() || f.read("a.txt") != "1" {
			t.Errorf("main %s, a.txt %q", f.ref("refs/heads/main"), f.read("a.txt"))
		}
	})
}

func TestProtected_RefusesPushes(t *testing.T) {
	setup := func(t *testing.T, pattern string) (*fixture, *gitServer, Options) {
		f := newFixture(t)
		c1 := f.commit("c1", map[string]string{"a.txt": "1"})
		f.branch("release/1.0", c1)
		s := serve(t, f, "origin", serverOptions{})
		c2 := f.commit("c2", map[string]string{"a.txt": "2"})
		f.branch("release/1.0", c2)
		f.branch("fix/x", c2)
		opts := remoteOptions(s)
		opts.Protect = []string{pattern}
		return f, s, opts
	}
	for _, tc := range []struct {
		name string
		in   map[string]any
	}{
		{"main", map[string]any{"ref": "main"}},
		{"main forced", map[string]any{"ref": "main", "force": true}},
		{"the current branch", nil},
	} {
		in := tc.in
		t.Run(tc.name, func(t *testing.T) {
			f, s, opts := setup(t, "main")
			before := s.ref("refs/heads/main")
			res := call(t, f.open(opts), "git_push", in)
			if res.OK || res.Error != "protected_branch" || !strings.Contains(res.Detail, "main") {
				t.Errorf("%+v, want protected_branch naming main", res)
			}
			if s.count() != 0 || s.ref("refs/heads/main") != before {
				t.Errorf("%d requests reached the server; its main %s, was %s", s.count(), s.ref("refs/heads/main"), before)
			}
		})
	}
	t.Run("a pattern", func(t *testing.T) {
		f, s, opts := setup(t, "release/*")
		res := call(t, f.open(opts), "git_push", map[string]any{"ref": "release/1.0"})
		if res.Error != "protected_branch" || !strings.Contains(res.Detail, "release/1.0") || !strings.Contains(res.Detail, "release/*") || s.count() != 0 {
			t.Errorf("%+v, %d requests", res, s.count())
		}
	})
	t.Run("an unprotected branch", func(t *testing.T) {
		f, s, opts := setup(t, "main")
		ok(t, call(t, f.open(opts), "git_push", map[string]any{"ref": "fix/x"}))
		if s.ref("refs/heads/fix/x") != f.ref("refs/heads/fix/x") {
			t.Errorf("fix/x did not reach the server")
		}
	})
}

func TestProtected_AllowsReadsCheckoutAndBranching(t *testing.T) {
	f, c1, _ := protectFixture(t, "fix/x")
	f.checkout("fix/x")
	opts := testOptions()
	opts.Protect = []string{"main"}
	r := f.open(opts)
	ok(t, call(t, r, "git_checkout", map[string]any{"target": "main"}))
	ok(t, call(t, r, "git_checkout", map[string]any{"target": "fix/x"}))
	ok(t, call(t, r, "git_log", map[string]any{"ref": "main"}))
	ok(t, call(t, r, "git_diff", map[string]any{"from": "main"}))
	ok(t, call(t, r, "git_branch", map[string]any{"action": "create", "name": "y", "from": "main"}))
	if f.ref("refs/heads/y") != c1.String() {
		t.Errorf("y = %s, want main's %s", f.ref("refs/heads/y"), c1)
	}
}

func TestProtected_IsFixedAtNew(t *testing.T) {
	f := newFixture(t)
	c := f.commit("c1", map[string]string{"a.txt": "1"})
	f.addRemote("origin", offline)
	f.setRef("refs/remotes/origin/main", c)
	f.setRef("refs/remotes/origin/dev", c)
	f.remoteHEAD("origin", "main")
	f.branch("dev", c)
	r := f.open(Options{})
	f.remoteHEAD("origin", "dev")
	if got := r.Protected(); !slices.Equal(got, []string{"main"}) {
		t.Errorf("Protected() = %q after origin/HEAD moved, want [main]", got)
	}
	if res := commitOn(t, f, r, "main"); res.Error != "protected_branch" {
		t.Errorf("git_commit on main = %+v, want protected_branch", res)
	}
	ok(t, commitOn(t, f, r, "dev"))
}
