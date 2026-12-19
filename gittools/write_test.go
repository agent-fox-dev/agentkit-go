package gittools

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
)

// statusOf is git_status's entry for path, or the zero entry when it is
// unchanged.
func statusOf(t *testing.T, r *Repo, path string) statusFile {
	t.Helper()
	for _, f := range data[statusData](t, ok(t, call(t, r, "git_status", nil))).Files {
		if f.Path == path {
			return f
		}
	}
	return statusFile{}
}

func TestAdd_StagesPaths(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   map[string]any
		want []string
	}{
		{"a modified path", map[string]any{"paths": []string{"a.txt"}}, []string{"a.txt"}},
		{"a deleted path", map[string]any{"paths": []string{"b.txt"}}, []string{"b.txt"}},
		{"all", map[string]any{"all": true}, []string{"a.txt", "b.txt", "c.txt"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.commit("c1", map[string]string{".gitignore": "build/\n", "a.txt": "a\n", "b.txt": "b\n"})
			f.write("a.txt", "a2\n")
			f.remove("b.txt")
			f.write("c.txt", "c\n")
			f.write("build/x", "x\n")
			r := f.open(testOptions())
			d := data[struct {
				Staged []string `json:"staged"`
			}](t, ok(t, call(t, r, "git_add", tc.in)))
			if !slices.Equal(d.Staged, tc.want) {
				t.Fatalf("staged = %v, want %v", d.Staged, tc.want)
			}
			codes := map[string]string{"a.txt": "M", "b.txt": "D", "c.txt": "A"}
			for p := range codes {
				got := statusOf(t, r, p)
				switch {
				case slices.Contains(tc.want, p) && (got.Staged != codes[p] || got.Worktree != " "):
					t.Errorf("%s status = %+v, want %s staged and a clean worktree", p, got, codes[p])
				case !slices.Contains(tc.want, p) && got.Staged != " " && got.Staged != "?":
					t.Errorf("%s, not named, was staged: %+v", p, got)
				}
			}
			idx, err := f.repo.Storer.Index()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := idx.Entry("build/x"); err == nil {
				t.Errorf("the ignored build/x was staged")
			}
		})
	}
}

// restoreFixture has a.txt committed as v1, staged as v2 and edited to v3.
func restoreFixture(t *testing.T) (*fixture, *Repo) {
	t.Helper()
	f := newFixture(t)
	f.commit("c1", map[string]string{"a.txt": "v1"})
	f.write("a.txt", "v2")
	f.stage("a.txt")
	f.write("a.txt", "v3")
	return f, f.open(testOptions())
}

func TestRestore_UnstagesOrDiscards(t *testing.T) {
	f, r := restoreFixture(t)
	d := data[struct {
		Restored []string `json:"restored"`
	}](t, ok(t, call(t, r, "git_restore", map[string]any{"paths": []string{"a.txt"}, "staged": true})))
	if !slices.Equal(d.Restored, []string{"a.txt"}) {
		t.Errorf("restored = %v", d.Restored)
	}
	if got := statusOf(t, r, "a.txt"); got != (statusFile{"a.txt", " ", "M"}) || f.read("a.txt") != "v3" {
		t.Errorf("unstaged: status %+v, content %q; want ' M' and v3", got, f.read("a.txt"))
	}

	f, r = restoreFixture(t)
	ok(t, call(t, r, "git_restore", map[string]any{"paths": []string{"a.txt"}}))
	if got := statusOf(t, r, "a.txt"); got != (statusFile{"a.txt", "M", " "}) || f.read("a.txt") != "v2" {
		t.Errorf("discarded: status %+v, content %q; want 'M ' and v2", got, f.read("a.txt"))
	}
}

type commitData struct {
	SHA     string   `json:"sha"`
	Branch  string   `json:"branch"`
	Parents []string `json:"parents"`
}

func TestCommit_UsesTheOperatorsAuthor(t *testing.T) {
	for _, tc := range []struct {
		name, authorName, authorEmail string
		wantName, wantEmail           string
	}{
		{"both", "Ann", "ann@x", "Ann", "ann@x"},
		{"neither", "", "", "codebox", "codebox@localhost"},
		{"a name alone", "Ann", "", "Ann", "codebox@localhost"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			c1 := f.commit("c1", map[string]string{"a.txt": "a\n"})
			f.write("a.txt", "b\n")
			f.stage("a.txt")
			opts := testOptions()
			opts.AuthorName, opts.AuthorEmail = tc.authorName, tc.authorEmail
			r := f.open(opts)
			before := time.Now().Truncate(time.Second)
			res := ok(t, call(t, r, "git_commit", map[string]any{"message": "m\n\nbody"}))
			after := time.Now()
			d := data[commitData](t, res)
			if f.ref("refs/heads/main") != d.SHA || d.Branch != "main" || !slices.Equal(d.Parents, []string{c1.String()}) {
				t.Fatalf("commit = %+v, main at %s", d, f.ref("refs/heads/main"))
			}
			c, err := f.repo.CommitObject(plumbing.NewHash(d.SHA))
			if err != nil {
				t.Fatal(err)
			}
			for _, sig := range []struct {
				name, email string
				when        time.Time
			}{{c.Author.Name, c.Author.Email, c.Author.When}, {c.Committer.Name, c.Committer.Email, c.Committer.When}} {
				if sig.name != tc.wantName || sig.email != tc.wantEmail {
					t.Errorf("signature %s <%s>, want %s <%s>", sig.name, sig.email, tc.wantName, tc.wantEmail)
				}
				if sig.when.Before(before) || sig.when.After(after) {
					t.Errorf("signature time %v not between %v and %v", sig.when, before, after)
				}
			}
			if c.Message != "m\n\nbody" || res.Text != "[main "+d.SHA[:8]+"] m" {
				t.Errorf("message %q, Text %q", c.Message, res.Text)
			}
		})
	}

	t.Run("detached", func(t *testing.T) {
		f := newFixture(t)
		c1 := f.commit("c1", map[string]string{"a.txt": "a\n"})
		f.commit("c2", map[string]string{"a.txt": "b\n"})
		f.detach(c1)
		f.write("a.txt", "c\n")
		f.stage("a.txt")
		r := f.open(testOptions())
		branches := f.refs()
		res := ok(t, call(t, r, "git_commit", map[string]any{"message": "m"}))
		d := data[commitData](t, res)
		if f.head() != d.SHA || d.Branch != "" || !slices.Equal(d.Parents, []string{c1.String()}) {
			t.Errorf("commit = %+v, HEAD %s", d, f.head())
		}
		if res.Text != "[detached HEAD "+d.SHA[:8]+"] m" {
			t.Errorf("Text = %q", res.Text)
		}
		now := f.refs()
		delete(branches, "HEAD")
		delete(now, "HEAD")
		if !maps.Equal(now, branches) {
			t.Errorf("a ref other than HEAD moved: %v, was %v", now, branches)
		}
	})
}

func TestCommit_RefusesAnEmptyIndex(t *testing.T) {
	for _, edit := range []bool{false, true} {
		f := newFixture(t)
		f.commit("c1", map[string]string{"a.txt": "a\n"})
		if edit {
			f.write("a.txt", "b\n")
		}
		r := f.open(testOptions())
		head := f.head()
		res := call(t, r, "git_commit", map[string]any{"message": "m"})
		if res.OK || res.Error != "nothing_to_commit" || f.head() != head {
			t.Errorf("unstaged edit %v: %+v, HEAD moved %v", edit, res, f.head() != head)
		}
		if edit {
			ok(t, call(t, r, "git_add", map[string]any{"paths": []string{"a.txt"}}))
			ok(t, call(t, r, "git_commit", map[string]any{"message": "m"}))
		}
	}
}

type branchEntry struct {
	Name    string `json:"name"`
	Head    string `json:"head"`
	Current bool   `json:"current"`
}

func TestBranch_ListsCreatesAndDeletes(t *testing.T) {
	f := newFixture(t)
	c1 := f.commit("c1", map[string]string{"a.txt": "1\n"}).String()
	c2 := f.commit("c2", map[string]string{"a.txt": "2\n"}).String()
	r := f.open(testOptions())
	type one struct {
		Branch string `json:"branch"`
		Head   string `json:"head"`
	}
	if d := data[one](t, ok(t, call(t, r, "git_branch", map[string]any{"action": "create", "name": "fix/x"}))); d != (one{"fix/x", c2}) {
		t.Errorf("create fix/x = %+v", d)
	}
	if b := data[statusData](t, ok(t, call(t, r, "git_status", nil))).Branch; b != "main" {
		t.Errorf("HEAD moved to %s", b)
	}
	if d := data[one](t, ok(t, call(t, r, "git_branch", map[string]any{"action": "create", "name": "old", "from": c1}))); d != (one{"old", c1}) {
		t.Errorf("create old = %+v", d)
	}
	list := data[struct {
		Branches []branchEntry `json:"branches"`
	}](t, ok(t, call(t, r, "git_branch", nil))).Branches
	if want := []branchEntry{{"fix/x", c2, false}, {"main", c2, true}, {"old", c1, false}}; !slices.Equal(list, want) {
		t.Errorf("list = %+v, want %+v", list, want)
	}
	if d := data[one](t, ok(t, call(t, r, "git_branch", map[string]any{"action": "delete", "name": "old"}))); d != (one{"old", c1}) || f.ref("refs/heads/old") != "" {
		t.Errorf("delete old = %+v, ref %q", d, f.ref("refs/heads/old"))
	}
}

type tagEntry struct {
	Name      string `json:"name"`
	Target    string `json:"target"`
	Annotated bool   `json:"annotated"`
}

func TestTag_ListsCreatesAndDeletes(t *testing.T) {
	f := newFixture(t)
	c1 := f.commit("c1", map[string]string{"a.txt": "1\n"}).String()
	c2 := f.commit("c2", map[string]string{"a.txt": "2\n"}).String()
	opts := testOptions()
	opts.AuthorName, opts.AuthorEmail = "Ann", "ann@x"
	r := f.open(opts)
	type one struct {
		Tag    string `json:"tag"`
		Target string `json:"target"`
	}
	if d := data[one](t, ok(t, call(t, r, "git_tag", map[string]any{"action": "create", "name": "v1"}))); d != (one{"v1", c2}) || f.ref("refs/tags/v1") != c2 {
		t.Errorf("create v1 = %+v", d)
	}
	if d := data[one](t, ok(t, call(t, r, "git_tag", map[string]any{"action": "create", "name": "v2", "ref": "HEAD~1", "message": "rel"}))); d != (one{"v2", c1}) {
		t.Errorf("create v2 = %+v", d)
	}
	ref, err := f.repo.Reference("refs/tags/v2", false)
	if err != nil {
		t.Fatal(err)
	}
	tag, err := f.repo.TagObject(ref.Hash())
	if err != nil {
		t.Fatalf("v2 is not an annotated tag: %v", err)
	}
	if strings.TrimSpace(tag.Message) != "rel" || tag.Tagger.Name != "Ann" || tag.Tagger.Email != "ann@x" || tag.Target.String() != c1 {
		t.Errorf("tag object = %q by %s <%s> at %s", tag.Message, tag.Tagger.Name, tag.Tagger.Email, tag.Target)
	}
	list := data[struct {
		Tags []tagEntry `json:"tags"`
	}](t, ok(t, call(t, r, "git_tag", nil))).Tags
	if want := []tagEntry{{"v1", c2, false}, {"v2", c1, true}}; !slices.Equal(list, want) {
		t.Errorf("list = %+v, want %+v", list, want)
	}
	ok(t, call(t, r, "git_tag", map[string]any{"action": "delete", "name": "v1"}))
	if f.ref("refs/tags/v1") != "" {
		t.Errorf("v1 still exists")
	}
}

func TestBranchAndTag_RefuseNameConflicts(t *testing.T) {
	f := newFixture(t)
	c1 := f.commit("c1", map[string]string{"a.txt": "1\n"})
	f.tag("v1", c1)
	r := f.open(testOptions())
	for _, tc := range []struct {
		tool, name, code string
		in               map[string]any
	}{
		{"git_branch", "main", "branch_exists", map[string]any{"action": "create", "name": "main"}},
		{"git_tag", "v1", "tag_exists", map[string]any{"action": "create", "name": "v1"}},
		{"git_branch", "nope", "not_found", map[string]any{"action": "delete", "name": "nope"}},
		{"git_tag", "nope", "not_found", map[string]any{"action": "delete", "name": "nope"}},
	} {
		before := f.refs()
		res := call(t, r, tc.tool, tc.in)
		if res.OK || res.Error != tc.code || !strings.Contains(res.Detail, tc.name) {
			t.Errorf("%s %v = %+v, want %s naming %s", tc.tool, tc.in, res, tc.code, tc.name)
		}
		if after := f.refs(); !maps.Equal(after, before) {
			t.Errorf("%s %v moved refs: %v, was %v", tc.tool, tc.in, after, before)
		}
	}
}

func TestBranch_RefusesToDeleteTheCurrentBranch(t *testing.T) {
	f := newFixture(t)
	c1 := f.commit("c1", map[string]string{"a.txt": "1\n"})
	f.branch("fix/x", c1)
	f.checkout("fix/x")
	r := f.open(testOptions())
	res := call(t, r, "git_branch", map[string]any{"action": "delete", "name": "fix/x"})
	if res.OK || res.Error != "current_branch" || !strings.Contains(res.Detail, "fix/x") || f.ref("refs/heads/fix/x") != c1.String() {
		t.Fatalf("delete the current branch = %+v", res)
	}
	f.pointHEAD("main")
	ok(t, call(t, r, "git_branch", map[string]any{"action": "delete", "name": "fix/x"}))
	if f.ref("refs/heads/fix/x") != "" {
		t.Errorf("fix/x still exists")
	}
}

func TestRestore_NeverWritesThroughASymlink(t *testing.T) {
	f := newFixture(t)
	f.commit("c1", map[string]string{"a.txt": "1", "b.txt": "b", "d/x.txt": "x"})
	f.remove("a.txt")
	if err := os.Symlink("b.txt", filepath.Join(f.dir, "a.txt")); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "x.txt"), []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(f.dir, "d")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(f.dir, "d")); err != nil {
		t.Fatal(err)
	}
	r := f.open(testOptions())

	if got := statusOf(t, r, "d/x.txt"); got.Worktree != "D" {
		t.Errorf("d/x.txt beyond a symlink = %+v, want deleted, not read from outside", got)
	}
	ok(t, call(t, r, "git_restore", map[string]any{"paths": []string{"a.txt"}}))
	fi, err := os.Lstat(filepath.Join(f.dir, "a.txt"))
	if err != nil || !fi.Mode().IsRegular() || f.read("a.txt") != "1" || f.read("b.txt") != "b" {
		t.Errorf("a.txt regular %v, %q; b.txt %q (want 1 and b)", err == nil && fi.Mode().IsRegular(), f.read("a.txt"), f.read("b.txt"))
	}
	res := call(t, r, "git_restore", map[string]any{"paths": []string{"d/x.txt"}})
	if res.OK || !strings.Contains(res.Detail, "d/x.txt") {
		t.Errorf("restore beyond a symlink = %+v, want a refusal naming d/x.txt", res)
	}
	if b, _ := os.ReadFile(filepath.Join(outside, "x.txt")); string(b) != "outside" {
		t.Errorf("the file outside the repository became %q", b)
	}
}
