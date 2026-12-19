package gittools

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5/plumbing"

	"github.com/agent-fox-dev/agentkit-go/core"
	"github.com/agent-fox-dev/agentkit-go/runner"
)

// token is the credential the remote tests' servers require.
const token = "the-right-secret-token"

// remoteFixture is a repository with main at one commit (a.txt "1"), served
// as origin by a server that requires token.
func remoteFixture(t *testing.T) (*fixture, *gitServer) {
	t.Helper()
	f := newFixture(t)
	f.commit("c1", map[string]string{"a.txt": "1"})
	return f, serve(t, f, "origin", serverOptions{Token: token})
}

// remoteOptions are testOptions with token and the servers' certificates
// trusted.
func remoteOptions(servers ...*gitServer) Options {
	o := testOptions()
	o.Token = token
	for _, s := range servers {
		o.CABundle = append(o.CABundle, s.CAPEM...)
	}
	return o
}

type refUpdate struct {
	Ref string `json:"ref"`
	Old string `json:"old"`
	New string `json:"new"`
}

func TestFetch_UpdatesRemoteTrackingRefs(t *testing.T) {
	f, s := remoteFixture(t)
	old := f.ref("refs/remotes/origin/main")
	newMain := s.commit("main", map[string]string{"b.txt": "b"})
	dev := s.commit("dev", map[string]string{"d.txt": "d"})
	s.tag("v9")
	var changes []RefChange
	opts := remoteOptions(s)
	opts.OnRefChange = func(c RefChange) { changes = append(changes, c) }
	r := f.open(opts)
	localMain := f.ref("refs/heads/main")

	d := data[struct {
		Remote  string      `json:"remote"`
		Updated []refUpdate `json:"updated"`
	}](t, ok(t, call(t, r, "git_fetch", nil)))
	want := []refUpdate{{"refs/remotes/origin/dev", "", dev}, {"refs/remotes/origin/main", old, newMain}}
	if d.Remote != "origin" || !slices.Equal(d.Updated, want) {
		t.Errorf("fetch = %+v, want %+v", d, want)
	}
	if f.ref("refs/heads/main") != localMain || f.ref("refs/tags/v9") != "" {
		t.Errorf("a local ref changed: main %s, v9 %q", f.ref("refs/heads/main"), f.ref("refs/tags/v9"))
	}
	again := data[struct {
		Updated []refUpdate `json:"updated"`
	}](t, ok(t, call(t, r, "git_fetch", nil)))
	if len(again.Updated) != 0 || len(changes) != 0 {
		t.Errorf("a second fetch updated %+v; ref changes %+v", again.Updated, changes)
	}

	up := serve(t, f, "upstream", serverOptions{Token: token})
	upDev := up.commit("updev", map[string]string{"u.txt": "u"})
	opts = remoteOptions(s, up)
	opts.Remotes = []string{"origin", "upstream"}
	r = f.open(opts)
	originRefs := func() map[string]string {
		out := map[string]string{}
		for k, v := range f.refs() {
			if strings.HasPrefix(k, "refs/remotes/origin/") {
				out[k] = v
			}
		}
		return out
	}
	before := originRefs()
	ok(t, call(t, r, "git_fetch", map[string]any{"remote": "upstream"}))
	if f.ref("refs/remotes/upstream/updev") != upDev || fmt.Sprint(originRefs()) != fmt.Sprint(before) {
		t.Errorf("fetch upstream: updev %q, origin refs %v (were %v)", f.ref("refs/remotes/upstream/updev"), originRefs(), before)
	}

	opts.Remotes = []string{"upstream", "origin"}
	r = f.open(opts)
	sBefore, upBefore := s.count(), up.count()
	ok(t, call(t, r, "git_fetch", nil))
	if s.count() != sBefore || up.count() == upBefore {
		t.Errorf("the default remote is the first allowed: origin %d -> %d, upstream %d -> %d", sBefore, s.count(), upBefore, up.count())
	}
}

type pullData struct {
	Branch string `json:"branch"`
	Old    string `json:"old"`
	New    string `json:"new"`
}

func TestPull_FastForwardsFromUpstream(t *testing.T) {
	f, s := remoteFixture(t)
	old := f.head()
	next := s.commit("main", map[string]string{"n.txt": "new"})
	idx := &recordingIndex{}
	var changes []RefChange
	opts := remoteOptions(s)
	opts.Index = idx
	opts.OnRefChange = func(c RefChange) { changes = append(changes, c) }
	r := f.open(opts)

	d := data[pullData](t, ok(t, call(t, r, "git_pull", nil)))
	if d != (pullData{"main", old, next}) || f.head() != next || f.read("n.txt") != "new" {
		t.Errorf("pull = %+v, HEAD %s", d, f.head())
	}
	if !slices.Equal(idx.calls, []string{""}) {
		t.Errorf("Invalidate calls = %q, want one", idx.calls)
	}
	if want := []RefChange{{Tool: "git_pull", Op: "pull", Ref: "refs/heads/main", Old: old, New: next}}; !slices.Equal(changes, want) {
		t.Errorf("ref changes = %+v, want %+v", changes, want)
	}

	// Through the tools: the fixture's own handle does not see the objects
	// the pull just wrote.
	ok(t, call(t, r, "git_branch", map[string]any{"action": "create", "name": "fix/x"}))
	ok(t, call(t, r, "git_checkout", map[string]any{"target": "fix/x"}))
	fx := s.commit("fix/x", map[string]string{"x.txt": "x"})
	d = data[pullData](t, ok(t, call(t, r, "git_pull", nil)))
	if d != (pullData{"fix/x", next, fx}) || f.ref("refs/heads/fix/x") != fx {
		t.Errorf("pull of a branch with no upstream configured = %+v", d)
	}
}

func TestPull_RefusesDivergedHistory(t *testing.T) {
	f, s := remoteFixture(t)
	s.commit("main", map[string]string{"server.txt": "s"})
	local := f.commit("local", map[string]string{"local.txt": "l"}).String()
	var changes []RefChange
	opts := remoteOptions(s)
	opts.OnRefChange = func(c RefChange) { changes = append(changes, c) }
	r := f.open(opts)
	before := data[statusData](t, ok(t, call(t, r, "git_status", nil)))
	res := call(t, r, "git_pull", nil)
	if res.OK || res.Error != "not_fast_forward" || f.ref("refs/heads/main") != local {
		t.Fatalf("pull diverged = %+v, main %s", res, f.ref("refs/heads/main"))
	}
	after := data[statusData](t, ok(t, call(t, r, "git_status", nil)))
	if !slices.Equal(after.Files, before.Files) || f.onDisk("server.txt") || f.read("local.txt") != "l" || f.read("a.txt") != "1" || len(changes) != 0 {
		t.Errorf("the tree or refs changed: %+v, ref changes %+v", after.Files, changes)
	}
}

type pushData struct {
	Remote string `json:"remote"`
	Ref    string `json:"ref"`
	Old    string `json:"old"`
	New    string `json:"new"`
	Forced bool   `json:"forced"`
}

func TestPush_UpdatesTheRemote(t *testing.T) {
	for _, tc := range []struct {
		name string
		// run prepares f and its servers and pushes; it answers the
		// result, the server the push should reach and the push it
		// should report.
		run func(t *testing.T, f *fixture, s *gitServer) (pushData, *gitServer, pushData)
	}{
		{"a new branch", func(t *testing.T, f *fixture, s *gitServer) (pushData, *gitServer, pushData) {
			c := f.commit("fix", map[string]string{"x.txt": "x"})
			f.branch("fix/x", c)
			got := push(t, f, remoteOptions(s), map[string]any{"ref": "fix/x"})
			return got, s, pushData{"origin", "refs/heads/fix/x", "", c.String(), false}
		}},
		{"a fast-forward", func(t *testing.T, f *fixture, s *gitServer) (pushData, *gitServer, pushData) {
			c1 := f.commit("fix", map[string]string{"x.txt": "x"})
			f.branch("fix/x", c1)
			push(t, f, remoteOptions(s), map[string]any{"ref": "fix/x"})
			c2 := f.commit("fix 2", map[string]string{"x.txt": "y"})
			f.branch("fix/x", c2)
			got := push(t, f, remoteOptions(s), map[string]any{"ref": "fix/x"})
			return got, s, pushData{"origin", "refs/heads/fix/x", c1.String(), c2.String(), false}
		}},
		{"a forced push of a rewritten branch", func(t *testing.T, f *fixture, s *gitServer) (pushData, *gitServer, pushData) {
			base := plumbing.NewHash(f.head())
			c1 := f.commit("fix", map[string]string{"x.txt": "x"})
			f.branch("fix/x", c1)
			push(t, f, remoteOptions(s), map[string]any{"ref": "fix/x"})
			f.detach(base)
			c2 := f.commit("rewritten", map[string]string{"x.txt": "z"})
			f.branch("fix/x", c2)
			got := push(t, f, remoteOptions(s), map[string]any{"ref": "fix/x", "force": true})
			return got, s, pushData{"origin", "refs/heads/fix/x", c1.String(), c2.String(), true}
		}},
		{"a tag", func(t *testing.T, f *fixture, s *gitServer) (pushData, *gitServer, pushData) {
			f.tag("v1", plumbing.NewHash(f.head()))
			got := push(t, f, remoteOptions(s), map[string]any{"ref": "v1"})
			return got, s, pushData{"origin", "refs/tags/v1", "", f.head(), false}
		}},
		{"the current branch by default", func(t *testing.T, f *fixture, s *gitServer) (pushData, *gitServer, pushData) {
			f.branch("fix/x", plumbing.NewHash(f.head()))
			f.checkout("fix/x")
			c := f.commit("fix", map[string]string{"x.txt": "x"})
			got := push(t, f, remoteOptions(s), nil)
			return got, s, pushData{"origin", "refs/heads/fix/x", "", c.String(), false}
		}},
		{"the first allowed remote by default", func(t *testing.T, f *fixture, s *gitServer) (pushData, *gitServer, pushData) {
			up := serve(t, f, "upstream", serverOptions{Token: token})
			f.branch("fix/x", plumbing.NewHash(f.head()))
			f.checkout("fix/x")
			c := f.commit("fix", map[string]string{"x.txt": "x"})
			opts := remoteOptions(s, up)
			opts.Remotes = []string{"upstream"}
			got := push(t, f, opts, nil)
			return got, up, pushData{"upstream", "refs/heads/fix/x", "", c.String(), false}
		}},
		{"the old SHA comes from the remote", func(t *testing.T, f *fixture, s *gitServer) (pushData, *gitServer, pushData) {
			c1 := f.commit("fix", map[string]string{"x.txt": "x"})
			f.branch("fix/x", c1)
			push(t, f, remoteOptions(s), map[string]any{"ref": "fix/x"})
			f.setRef("refs/remotes/origin/fix/x", c1)
			c9 := s.commit("fix/x", map[string]string{"x.txt": "from elsewhere"})
			c2 := f.commit("mine", map[string]string{"x.txt": "mine"})
			f.branch("fix/x", c2)
			got := push(t, f, remoteOptions(s), map[string]any{"ref": "fix/x", "force": true})
			return got, s, pushData{"origin", "refs/heads/fix/x", c9, c2.String(), true}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, s := remoteFixture(t)
			got, at, want := tc.run(t, f, s)
			if got != want || at.ref(want.Ref) != want.New {
				t.Errorf("push = %+v, want %+v; the server's %s is %s", got, want, want.Ref, at.ref(want.Ref))
			}
			wantChange := RefChange{Tool: "git_push", Op: "push", Ref: want.Ref, Old: want.Old, New: want.New, Remote: want.Remote, Forced: want.Forced}
			if !slices.Equal(lastPush, []RefChange{wantChange}) {
				t.Errorf("ref changes of the last push = %+v, want %+v", lastPush, wantChange)
			}
		})
	}
}

// lastPush are the ref changes the last call of push reported.
var lastPush []RefChange

// push runs git_push with in on a Repo over f with opts, requires it to
// succeed and records its ref changes in lastPush.
func push(t *testing.T, f *fixture, opts Options, in map[string]any) pushData {
	t.Helper()
	lastPush = nil
	opts.OnRefChange = func(c RefChange) { lastPush = append(lastPush, c) }
	return data[pushData](t, ok(t, call(t, f.open(opts), "git_push", in)))
}

func TestPush_RejectsANonFastForward(t *testing.T) {
	f, s := remoteFixture(t)
	c1 := f.commit("fix", map[string]string{"x.txt": "x"})
	f.branch("fix/x", c1)
	push(t, f, remoteOptions(s), map[string]any{"ref": "fix/x"})
	theirs := s.commit("fix/x", map[string]string{"x.txt": "theirs"})
	c2 := f.commit("mine", map[string]string{"x.txt": "mine"})
	f.branch("fix/x", c2)
	var changes []RefChange
	opts := remoteOptions(s)
	opts.OnRefChange = func(c RefChange) { changes = append(changes, c) }
	r := f.open(opts)
	res := call(t, r, "git_push", map[string]any{"ref": "fix/x"})
	if res.OK || res.Error != "rejected" || !strings.Contains(res.Detail, "non-fast-forward") || !strings.Contains(res.Detail, "refs/heads/fix/x") {
		t.Fatalf("push = %+v, want rejected naming the ref", res)
	}
	if s.ref("refs/heads/fix/x") != theirs || len(changes) != 0 {
		t.Errorf("the server's fix/x %s (want %s), ref changes %+v", s.ref("refs/heads/fix/x"), theirs, changes)
	}
	ok(t, call(t, r, "git_push", map[string]any{"ref": "fix/x", "force": true}))
	if s.ref("refs/heads/fix/x") != c2.String() {
		t.Errorf("the forced push did not land")
	}
}

func TestRemotes_RefuseANameNotAllowed(t *testing.T) {
	f, s := remoteFixture(t)
	up := serve(t, f, "upstream", serverOptions{Token: token})
	only := remoteOptions(s, up)
	only.Remotes = []string{"origin"}
	none := remoteOptions(s, up)
	none.Remotes = []string{}
	for _, tc := range []struct {
		name string
		opts Options
		tool string
		in   map[string]any
		want []string
	}{
		{"fetch upstream", only, "git_fetch", map[string]any{"remote": "upstream"}, []string{"upstream", "origin"}},
		{"push upstream", only, "git_push", map[string]any{"remote": "upstream"}, []string{"upstream", "origin"}},
		{"push a URL", only, "git_push", map[string]any{"remote": up.URL}, []string{up.URL, "origin"}},
		{"fetch with none allowed", none, "git_fetch", nil, []string{"no remote is allowed"}},
		{"pull with none allowed", none, "git_pull", nil, []string{"no remote is allowed"}},
		{"push with none allowed", none, "git_push", nil, []string{"no remote is allowed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := call(t, f.open(tc.opts), tc.tool, tc.in)
			if res.OK || res.Error != "unknown_remote" {
				t.Fatalf("%+v, want unknown_remote", res)
			}
			for _, w := range tc.want {
				if !strings.Contains(res.Detail, w) {
					t.Errorf("Detail %q lacks %q", res.Detail, w)
				}
			}
			if s.count() != 0 || up.count() != 0 {
				t.Errorf("requests reached a server: origin %d, upstream %d", s.count(), up.count())
			}
		})
	}
}

func TestRemotes_ReportCredentialErrors(t *testing.T) {
	for _, tc := range []struct {
		token, code string
	}{
		{"wrong-secret-token", "auth_failed"},
		{"no-rights-secret-token", "auth_failed"},
		{"", "auth_required"},
	} {
		for _, tool := range []string{"git_fetch", "git_pull", "git_push"} {
			t.Run(tool+" "+tc.code+" "+tc.token, func(t *testing.T) {
				f := newFixture(t)
				f.commit("c1", map[string]string{"a.txt": "1"})
				s := serve(t, f, "origin", serverOptions{Token: token, Forbidden: "no-rights-secret-token"})
				f.commit("c2", map[string]string{"a.txt": "2"})
				var changes []RefChange
				opts := remoteOptions(s)
				opts.Token = tc.token
				opts.OnRefChange = func(c RefChange) { changes = append(changes, c) }
				res := call(t, f.open(opts), tool, nil)
				if res.OK || res.Error != tc.code {
					t.Fatalf("%+v, want %s", res, tc.code)
				}
				if tc.token != "" {
					b, _ := json.Marshal(res)
					for _, where := range []string{string(b), res.Detail, res.Text, fmt.Sprint(changes)} {
						if strings.Contains(where, tc.token) {
							t.Errorf("the token appears in %q", where)
						}
					}
				}
				opts.Token = token
				ok(t, call(t, f.open(opts), tool, nil))
			})
		}
	}
	for _, tool := range []string{"git_fetch", "git_pull", "git_push"} {
		t.Run(tool+" forbidden with no token", func(t *testing.T) {
			f := newFixture(t)
			f.commit("c1", map[string]string{"a.txt": "1"})
			s := serve(t, f, "origin", serverOptions{DenyAll: true})
			opts := remoteOptions(s)
			opts.Token = ""
			if res := call(t, f.open(opts), tool, nil); res.Error != "auth_required" {
				t.Errorf("%+v, want auth_required: no token was configured", res)
			}
		})
	}
}

func TestRemotes_ReportAnUnreachableRemote(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, f *fixture) (*gitServer, Options)
		ctx   time.Duration // the call's deadline; none when 0
	}{
		{"a closed server", func(t *testing.T, f *fixture) (*gitServer, Options) {
			s := serve(t, f, "origin", serverOptions{})
			s.close()
			return s, remoteOptions(s)
		}, 0},
		{"an untrusted certificate", func(t *testing.T, f *fixture) (*gitServer, Options) {
			s := serve(t, f, "origin", serverOptions{})
			opts := remoteOptions(s)
			opts.CABundle = untrustedCA(t)
			return s, opts
		}, 0},
		{"a server that never answers", func(t *testing.T, f *fixture) (*gitServer, Options) {
			s := serve(t, f, "origin", serverOptions{Hang: true})
			return s, remoteOptions(s)
		}, 200 * time.Millisecond},
	} {
		for _, tool := range []string{"git_fetch", "git_pull", "git_push"} {
			t.Run(tc.name+" "+tool, func(t *testing.T) {
				f := newFixture(t)
				f.commit("c1", map[string]string{"a.txt": "1"})
				f.branch("fix/x", plumbing.NewHash(f.head()))
				s, opts := tc.setup(t, f)
				var in map[string]any
				if tool == "git_push" {
					in = map[string]any{"ref": "fix/x"}
				}
				ctx := context.Background()
				if tc.ctx > 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, tc.ctx)
					defer cancel()
				}
				start := time.Now()
				res := callCtx(t, ctx, f.open(opts), tool, in)
				if res.OK || res.Error != "unreachable" || !strings.Contains(res.Detail, "origin") || strings.Contains(res.Detail, s.URL) {
					t.Errorf("%+v, want unreachable naming origin and not %s", res, s.URL)
				}
				if tc.ctx > 0 && time.Since(start) > tc.ctx+time.Second {
					t.Errorf("returned after %v", time.Since(start))
				}
			})
		}
	}
}

func TestRunner_BranchCommitAndPush(t *testing.T) {
	f := newFixture(t)
	f.commit("c1", map[string]string{"a.txt": "1"})
	s := serve(t, f, "origin", serverOptions{Token: token})
	f.remoteHEAD("origin", "main")
	serverMain := s.ref("refs/heads/main")
	var ops []string
	repo, err := New(f.dir, Options{Token: token, CABundle: s.CAPEM, OnRefChange: func(c RefChange) { ops = append(ops, c.Op) }})
	if err != nil {
		t.Fatal(err)
	}
	// runner.New is agentkit.NewRunner without linking the providers.
	rn, err := runner.New(runner.Toolset{Tools: repo.Tools()})
	if err != nil {
		t.Fatal(err)
	}
	run := func(name string, in map[string]any) core.ToolResult {
		t.Helper()
		b, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		return rn.Call(context.Background(), name, b)
	}

	ok(t, run("git_branch", map[string]any{"action": "create", "name": "fix/x"}))
	ok(t, run("git_checkout", map[string]any{"target": "fix/x"}))
	f.write("a.txt", "the fix")
	ok(t, run("git_add", map[string]any{"all": true}))
	sha := data[commitData](t, ok(t, run("git_commit", map[string]any{"message": "fix the thing"}))).SHA
	ok(t, run("git_push", map[string]any{"ref": "fix/x"}))
	ok(t, run("git_checkout", map[string]any{"target": "main"}))
	f.write("b.txt", "straight onto main")
	ok(t, run("git_add", map[string]any{"paths": []string{"b.txt"}}))
	refused := run("git_commit", map[string]any{"message": "onto main"})

	if got := s.ref("refs/heads/fix/x"); got != sha {
		t.Errorf("the server's fix/x = %q, want the commit %s", got, sha)
	}
	if got := s.ref("refs/heads/main"); got != serverMain {
		t.Errorf("the server's main moved: %s, was %s", got, serverMain)
	}
	if want := []string{"branch_create", "checkout", "commit", "push", "checkout"}; !slices.Equal(ops, want) {
		t.Errorf("ref changes = %q, want %q", ops, want)
	}
	if refused.OK || refused.Error != "protected_branch" {
		t.Errorf("git_commit on main = %+v, want protected_branch", refused)
	}
}

func TestRemotes_UseTheURLsReadAtNew(t *testing.T) {
	f, s := remoteFixture(t)
	f.branch("fix/x", plumbing.NewHash(f.head()))
	r := f.open(remoteOptions(s))
	// After New, the configuration names another URL, without TLS.
	cfg, err := f.repo.Config()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Remotes["origin"].URLs = []string{"http://127.0.0.1:1/elsewhere.git"}
	if err := f.repo.SetConfig(cfg); err != nil {
		t.Fatal(err)
	}
	s.commit("main", map[string]string{"n.txt": "n"})
	for _, tc := range []struct {
		tool string
		in   map[string]any
	}{
		{"git_fetch", nil}, {"git_pull", nil}, {"git_push", map[string]any{"ref": "fix/x"}},
	} {
		before := s.count()
		ok(t, call(t, r, tc.tool, tc.in))
		if s.count() == before {
			t.Errorf("%s did not reach the server whose URL New read", tc.tool)
		}
	}
}
