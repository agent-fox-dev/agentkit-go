package gittools

import (
	"errors"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/agent-fox-dev/agentkit-go/core"
)

// allTools are the sixteen git tools in the order Tools returns them.
var allTools = []string{
	"git_status", "git_diff", "git_log", "git_show", "git_blame",
	"git_add", "git_restore", "git_commit", "git_branch", "git_checkout",
	"git_merge", "git_reset", "git_tag", "git_fetch", "git_pull", "git_push",
}

func TestTools_ListsTheGitTools(t *testing.T) {
	readOnly := testOptions()
	readOnly.ReadOnly = true
	for _, tc := range []struct {
		name string
		opts Options
		want []string
	}{
		{"all", testOptions(), allTools},
		{"read only", readOnly, allTools[:5]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.commit("c1", map[string]string{"a.txt": "a\n"})
			ts := f.open(tc.opts).Tools()
			if got := toolNames(ts); !slices.Equal(got, tc.want) {
				t.Fatalf("Tools() = %v, want %v", got, tc.want)
			}
			for _, tl := range ts {
				if tl.InputSchema == nil || tl.OutputSchema == nil {
					t.Errorf("%s: a nil schema", tl.Name)
				}
				if !tl.Builtin || tl.ExecutionMode != core.Sequential {
					t.Errorf("%s: Builtin %v, ExecutionMode %v; want a sequential builtin", tl.Name, tl.Builtin, tl.ExecutionMode)
				}
				if tl.Execute == nil || tl.Description == "" {
					t.Errorf("%s: no Execute or no Description", tl.Name)
				}
			}
		})
	}
}

// minimalInput is the input each tool is called with where the call is
// refused before its arguments matter.
func minimalInput(name string) any {
	switch name {
	case "git_commit":
		return map[string]any{"message": "m"}
	case "git_branch":
		return map[string]any{"action": "list"}
	}
	return nil
}

func TestTools_OutsideARepository(t *testing.T) {
	f := newFixture(t)
	f.commit("c1", map[string]string{"sub/a.txt": "a\n"})
	plain := t.TempDir()
	if err := os.WriteFile(filepath.Join(plain, "x.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{plain, filepath.Join(f.dir, "sub")} {
		t.Run(filepath.Base(dir), func(t *testing.T) {
			before := entries(t, dir)
			r, err := New(dir, testOptions())
			if err != nil || r == nil {
				t.Fatalf("New = %v, %v; want a Repo and no error", r, err)
			}
			if got := toolNames(r.Tools()); !slices.Equal(got, allTools) {
				t.Fatalf("Tools() = %v, want the sixteen tools", got)
			}
			for _, name := range allTools {
				res := call(t, r, name, minimalInput(name))
				if res.OK || res.Error != "not_a_repository" || !strings.Contains(res.Detail, dir) {
					t.Errorf("%s = %+v, want not_a_repository naming %s", name, res, dir)
				}
			}
			if after := entries(t, dir); !slices.Equal(after, before) {
				t.Errorf("entries of %s = %v, want %v", dir, after, before)
			}
			if _, err := os.Stat(filepath.Join(dir, ".git")); !os.IsNotExist(err) {
				t.Errorf("a .git exists in %s: %v", dir, err)
			}
		})
	}
}

func TestNew_AllowedRemotes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		remotes []string // the repository's remotes
		opts    []string // Options.Remotes
		want    []string
	}{
		{"nil takes origin", []string{"origin", "upstream"}, nil, []string{"origin"}},
		{"a list as given", []string{"origin", "upstream"}, []string{"upstream"}, []string{"upstream"}},
		{"an empty list", []string{"origin", "upstream"}, []string{}, []string{}},
		{"nil without origin", nil, nil, []string{}},
		{"order kept", []string{"origin", "upstream"}, []string{"upstream", "origin"}, []string{"upstream", "origin"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.commit("c1", map[string]string{"a.txt": "a\n"})
			for _, name := range tc.remotes {
				f.addRemote(name, "https://example.com/"+name+".git")
			}
			opts := testOptions()
			opts.Remotes = tc.opts
			if got := f.open(opts).Remotes(); !slices.Equal(got, tc.want) {
				t.Fatalf("Remotes() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestNew_RefusesAnUnknownRemote(t *testing.T) {
	f := newFixture(t)
	f.commit("c1", map[string]string{"a.txt": "a\n"})
	f.addRemote("origin", "https://example.com/o/r.git")
	opts := testOptions()
	opts.Remotes = []string{"origin", "fork"}
	r, err := New(f.dir, opts)
	if r != nil {
		t.Errorf("New returned a Repo")
	}
	if !errors.Is(err, ErrUnknownRemote) || !strings.Contains(err.Error(), "fork") {
		t.Fatalf("err = %v, want ErrUnknownRemote naming fork", err)
	}
}

func TestNew_RefusesARemoteThatIsNotHTTPS(t *testing.T) {
	for _, url := range []string{
		"git@example.com:o/r.git",
		"ssh://example.com/o/r.git",
		"http://user:secret@example.com/o/r.git",
		"/srv/r.git",
	} {
		t.Run(url, func(t *testing.T) {
			f := newFixture(t)
			f.commit("c1", map[string]string{"a.txt": "a\n"})
			f.addRemote("origin", url)
			r, err := New(f.dir, Options{})
			if r != nil {
				t.Errorf("New returned a Repo")
			}
			if !errors.Is(err, ErrUnsupportedRemote) || !strings.Contains(err.Error(), "origin") {
				t.Fatalf("err = %v, want ErrUnsupportedRemote naming origin", err)
			}
			if strings.Contains(err.Error(), url) {
				t.Errorf("err = %v carries the URL", err)
			}
		})
	}
	t.Run("https opens", func(t *testing.T) {
		f := newFixture(t)
		f.commit("c1", map[string]string{"a.txt": "a\n"})
		f.addRemote("origin", "https://example.com/o/r.git")
		if r, err := New(f.dir, Options{}); r == nil || err != nil {
			t.Fatalf("New = %v, %v; want a Repo", r, err)
		}
	})
	t.Run("only allowed remotes are checked", func(t *testing.T) {
		f := newFixture(t)
		f.commit("c1", map[string]string{"a.txt": "a\n"})
		f.addRemote("origin", "https://example.com/o/r.git")
		f.addRemote("upstream", "git@host:o/r.git")
		_, err := New(f.dir, Options{Remotes: []string{"origin", "upstream"}})
		if !errors.Is(err, ErrUnsupportedRemote) || !strings.Contains(err.Error(), "upstream") {
			t.Fatalf("err = %v, want ErrUnsupportedRemote naming upstream", err)
		}
		if r, err := New(f.dir, Options{Remotes: []string{"origin"}}); r == nil || err != nil {
			t.Fatalf("New with origin alone = %v, %v; want a Repo", r, err)
		}
	})
}

func TestNew_RefusesAMalformedProtectPattern(t *testing.T) {
	f := newFixture(t)
	f.commit("c1", map[string]string{"a.txt": "1"})
	_, err := New(f.dir, Options{Protect: []string{"main", "release/["}})
	if !errors.Is(err, path.ErrBadPattern) || !strings.Contains(err.Error(), "release/[") {
		t.Errorf("New = %v, want path.ErrBadPattern naming release/[", err)
	}
}
