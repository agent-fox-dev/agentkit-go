package gittools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/storer"
)

// The identity of every commit and annotated tag when the embedder names
// none.
const (
	defaultAuthorName  = "codebox"
	defaultAuthorEmail = "codebox@localhost"
)

// identity is the operator's signature at the time of the call.
func (r *Repo) identity() *object.Signature {
	return &object.Signature{
		Name:  orDefault(r.opts.AuthorName, defaultAuthorName),
		Email: orDefault(r.opts.AuthorEmail, defaultAuthorEmail),
		When:  time.Now(),
	}
}

// cleanPath is p relative to the repository's root, with forward slashes,
// or invalid_arguments when it leaves the repository.
func cleanPath(p string) (string, error) {
	c := path.Clean(filepath.ToSlash(p))
	if path.IsAbs(c) || c == ".." || strings.HasPrefix(c, "../") {
		return "", refuse("invalid_arguments", "%s is outside the repository", p)
	}
	return c, nil
}

// under reports whether the file p is the path q or inside the directory q.
func under(p, q string) bool {
	return q == "." || p == q || strings.HasPrefix(p, q+"/")
}

// tracked reports whether the index has an entry for p.
func (r *Repo) tracked(p string) (bool, error) {
	idx, err := r.git.Storer.Index()
	if err != nil {
		return false, err
	}
	_, err = idx.Entry(p)
	if errors.Is(err, index.ErrEntryNotFound) {
		return false, nil
	}
	return err == nil, err
}

// onDisk reports whether the working tree has p.
func (r *Repo) onDisk(p string) bool {
	_, err := os.Lstat(filepath.Join(r.dir, filepath.FromSlash(p)))
	return err == nil
}

type addArgs struct {
	Paths []string `json:"paths"`
	All   bool     `json:"all"`
}

func (r *Repo) add(_ context.Context, in json.RawMessage) (map[string]any, string, error) {
	a, err := decode[addArgs](in)
	if err != nil {
		return nil, "", err
	}
	if !a.All && len(a.Paths) == 0 {
		return nil, "", refuse("invalid_arguments", "give paths or all")
	}
	wt, err := r.git.Worktree()
	if err != nil {
		return nil, "", err
	}
	st, err := wt.Status()
	if err != nil {
		return nil, "", err
	}
	// The status leaves ignored paths out, so staging what it lists never
	// stages one.
	var changed []string
	for p, fs := range st {
		if fs.Worktree != git.Unmodified {
			changed = append(changed, p)
		}
	}
	var staged []string
	if a.All {
		staged = changed
	} else {
		for _, given := range a.Paths {
			p, err := cleanPath(given)
			if err != nil {
				return nil, "", err
			}
			n := len(staged)
			for _, c := range changed {
				if under(c, p) {
					staged = append(staged, c)
				}
			}
			if len(staged) > n {
				continue
			}
			known, err := r.tracked(p)
			if err != nil {
				return nil, "", err
			}
			if !known && !r.onDisk(p) {
				return nil, "", refuse("not_found", "%s matches no file", given)
			}
		}
	}
	slices.Sort(staged)
	staged = slices.Compact(staged)
	for _, p := range staged {
		if err := wt.AddWithOptions(&git.AddOptions{Path: p, SkipStatus: true}); err != nil {
			return nil, "", err
		}
	}
	if staged == nil {
		staged = []string{}
	}
	return map[string]any{"staged": staged}, strings.Join(staged, "\n"), nil
}

type restoreArgs struct {
	Paths  []string `json:"paths"`
	Staged bool     `json:"staged"`
}

func (r *Repo) restore(_ context.Context, in json.RawMessage) (map[string]any, string, error) {
	a, err := decode[restoreArgs](in)
	if err != nil {
		return nil, "", err
	}
	if len(a.Paths) == 0 {
		return nil, "", refuse("invalid_arguments", "paths is required")
	}
	idx, err := r.git.Storer.Index()
	if err != nil {
		return nil, "", err
	}
	var paths []string
	for _, given := range a.Paths {
		p, err := cleanPath(given)
		if err != nil {
			return nil, "", err
		}
		n := len(paths)
		for _, e := range idx.Entries {
			if under(e.Name, p) {
				paths = append(paths, e.Name)
			}
		}
		if len(paths) == n && !a.Staged {
			return nil, "", refuse("not_found", "%s matches no tracked file", given)
		}
		if len(paths) == n {
			paths = append(paths, p) // a path HEAD has and the index lost
		}
	}
	slices.Sort(paths)
	paths = slices.Compact(paths)
	if a.Staged {
		if err := r.unstage(paths); err != nil {
			return nil, "", err
		}
	} else {
		if err := r.discard(idx, paths); err != nil {
			return nil, "", err
		}
		r.invalidate()
	}
	return map[string]any{"restored": paths}, strings.Join(paths, "\n"), nil
}

// unstage sets each path's index entry back to HEAD's.
func (r *Repo) unstage(paths []string) error {
	wt, err := r.git.Worktree()
	if err != nil {
		return err
	}
	return wt.Restore(&git.RestoreOptions{Staged: true, Files: paths})
}

// beyondSymlink reports whether a directory on the way to rel, inside the
// checkout, is a symbolic link: the file is then not in the working tree, as
// git sees it, and nothing may be read or written through the link.
func (r *Repo) beyondSymlink(rel string) bool {
	dir := r.dir
	parts := strings.Split(rel, "/")
	for _, part := range parts[:len(parts)-1] {
		dir = filepath.Join(dir, part)
		fi, err := os.Lstat(dir)
		if err != nil {
			return false // missing: nothing to follow
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return true
		}
	}
	return false
}

// discard writes each path's index entry to the working tree. A path beyond
// a symbolic link is refused before anything is written, and a link where
// the file goes is replaced, never written through.
func (r *Repo) discard(idx *index.Index, paths []string) error {
	for _, p := range paths {
		if r.beyondSymlink(p) {
			return refuse("invalid_arguments", "%s is beyond a symbolic link", p)
		}
	}
	for _, p := range paths {
		e, err := idx.Entry(p)
		if err != nil {
			return err
		}
		content, err := r.blob(e.Hash)()
		if err != nil {
			return err
		}
		dst := filepath.Join(r.dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if e.Mode == filemode.Symlink {
			_ = os.Remove(dst)
			if err := os.Symlink(filepath.FromSlash(string(content)), dst); err != nil {
				return err
			}
			continue
		}
		perm := os.FileMode(0o644)
		if e.Mode == filemode.Executable {
			perm = 0o755
		}
		if fi, err := os.Lstat(dst); err == nil && !fi.Mode().IsRegular() {
			if err := os.RemoveAll(dst); err != nil {
				return err
			}
		}
		if err := os.WriteFile(dst, content, perm); err != nil {
			return err
		}
		if err := os.Chmod(dst, perm); err != nil {
			return err
		}
	}
	return nil
}

type commitArgs struct {
	Message string `json:"message"`
}

func (r *Repo) commit(_ context.Context, in json.RawMessage) (map[string]any, string, error) {
	a, err := decode[commitArgs](in)
	if err != nil {
		return nil, "", err
	}
	if strings.TrimSpace(a.Message) == "" {
		return nil, "", refuse("invalid_arguments", "message is required")
	}
	if branch, _, _, err := r.headState(); err != nil {
		return nil, "", err
	} else if err := r.refuseProtected(branch); err != nil {
		return nil, "", err
	}
	wt, err := r.git.Worktree()
	if err != nil {
		return nil, "", err
	}
	st, err := wt.Status()
	if err != nil {
		return nil, "", err
	}
	staged := false
	for _, fs := range st {
		if fs.Staging != git.Unmodified && fs.Staging != git.Untracked {
			staged = true
			break
		}
	}
	if !staged {
		return nil, "", refuse("nothing_to_commit", "the index has no change from HEAD")
	}
	oldBranch, old, _, err := r.headState()
	if err != nil {
		return nil, "", err
	}
	sig := r.identity()
	h, err := wt.Commit(a.Message, &git.CommitOptions{Author: sig, Committer: sig})
	if err != nil {
		return nil, "", err
	}
	c, err := r.git.CommitObject(h)
	if err != nil {
		return nil, "", err
	}
	branch, _, _, err := r.headState()
	if err != nil {
		return nil, "", err
	}
	parents := make([]string, 0, len(c.ParentHashes))
	for _, p := range c.ParentHashes {
		parents = append(parents, p.String())
	}
	r.report(RefChange{Tool: "git_commit", Op: "commit", Ref: headRef(oldBranch), Old: sha(old), New: h.String()})
	where := "detached HEAD"
	if branch != "" {
		where = branch
	}
	return map[string]any{"sha": h.String(), "branch": branch, "parents": parents},
		"[" + where + " " + h.String()[:8] + "] " + subject(a.Message), nil
}

type branchArgs struct {
	Action string `json:"action"`
	Name   string `json:"name"`
	From   string `json:"from"`
}

type branchItem struct {
	Name    string `json:"name"`
	Head    string `json:"head"`
	Current bool   `json:"current"`
}

func (r *Repo) branch(_ context.Context, in json.RawMessage) (map[string]any, string, error) {
	a, err := decode[branchArgs](in)
	if err != nil {
		return nil, "", err
	}
	switch a.Action {
	case "", "list":
		return r.listBranches()
	case "create":
		return r.createBranch(a.Name, orDefault(a.From, "HEAD"))
	case "delete":
		return r.deleteBranch(a.Name)
	}
	return nil, "", refuse("invalid_arguments", "action %q is not list, create or delete", a.Action)
}

func (r *Repo) listBranches() (map[string]any, string, error) {
	current, _, _, err := r.headState()
	if err != nil {
		return nil, "", err
	}
	it, err := r.git.Branches()
	if err != nil {
		return nil, "", err
	}
	branches := []branchItem{}
	err = it.ForEach(func(ref *plumbing.Reference) error {
		name := ref.Name().Short()
		branches = append(branches, branchItem{Name: name, Head: ref.Hash().String(), Current: name == current})
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	slices.SortFunc(branches, func(a, b branchItem) int { return strings.Compare(a.Name, b.Name) })
	lines := make([]string, len(branches))
	for i, b := range branches {
		mark := "  "
		if b.Current {
			mark = "* "
		}
		lines[i] = mark + b.Name + " " + b.Head[:8]
	}
	return map[string]any{"branches": branches}, strings.Join(lines, "\n"), nil
}

// branchName is the full ref name of the branch name, or invalid_arguments.
func branchName(name string) (plumbing.ReferenceName, error) {
	if name == "" {
		return "", refuse("invalid_arguments", "name is required")
	}
	ref := plumbing.NewBranchReferenceName(name)
	if err := ref.Validate(); err != nil {
		return "", refuse("invalid_arguments", "%q is not a valid branch name", name)
	}
	return ref, nil
}

// exists reports whether the full ref name exists, and its hash.
func (r *Repo) exists(name plumbing.ReferenceName) (plumbing.Hash, bool, error) {
	ref, err := r.git.Storer.Reference(name)
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		return plumbing.ZeroHash, false, nil
	}
	if err != nil {
		return plumbing.ZeroHash, false, err
	}
	return ref.Hash(), true, nil
}

func (r *Repo) createBranch(name, from string) (map[string]any, string, error) {
	ref, err := branchName(name)
	if err != nil {
		return nil, "", err
	}
	c, err := r.resolve(from)
	if err != nil {
		return nil, "", err
	}
	if _, ok, err := r.exists(ref); err != nil {
		return nil, "", err
	} else if ok {
		return nil, "", refuse("branch_exists", "branch %s already exists", name)
	}
	if err := r.git.Storer.SetReference(plumbing.NewHashReference(ref, c.Hash)); err != nil {
		return nil, "", err
	}
	r.report(RefChange{Tool: "git_branch", Op: "branch_create", Ref: ref.String(), New: c.Hash.String()})
	return map[string]any{"branch": name, "head": c.Hash.String()},
		"created branch " + name + " at " + c.Hash.String()[:8], nil
}

func (r *Repo) deleteBranch(name string) (map[string]any, string, error) {
	ref, err := branchName(name)
	if err != nil {
		return nil, "", err
	}
	h, ok, err := r.exists(ref)
	if err != nil {
		return nil, "", err
	}
	if !ok {
		return nil, "", refuse("not_found", "branch %s does not exist", name)
	}
	if err := r.refuseProtected(name); err != nil {
		return nil, "", err
	}
	if current, _, _, err := r.headState(); err != nil {
		return nil, "", err
	} else if current == name {
		return nil, "", refuse("current_branch", "branch %s is checked out", name)
	}
	if err := r.git.Storer.RemoveReference(ref); err != nil {
		return nil, "", err
	}
	if err := r.git.DeleteBranch(name); err != nil && !errors.Is(err, git.ErrBranchNotFound) {
		return nil, "", err
	}
	r.report(RefChange{Tool: "git_branch", Op: "branch_delete", Ref: ref.String(), Old: h.String()})
	return map[string]any{"branch": name, "head": h.String()},
		"deleted branch " + name + " (was " + h.String()[:8] + ")", nil
}

type tagArgs struct {
	Action  string `json:"action"`
	Name    string `json:"name"`
	Ref     string `json:"ref"`
	Message string `json:"message"`
}

type tagItem struct {
	Name      string `json:"name"`
	Target    string `json:"target"`
	Annotated bool   `json:"annotated"`
}

func (r *Repo) tag(_ context.Context, in json.RawMessage) (map[string]any, string, error) {
	a, err := decode[tagArgs](in)
	if err != nil {
		return nil, "", err
	}
	switch a.Action {
	case "", "list":
		return r.listTags()
	case "create":
		return r.createTag(a.Name, orDefault(a.Ref, "HEAD"), a.Message)
	case "delete":
		return r.deleteTag(a.Name)
	}
	return nil, "", refuse("invalid_arguments", "action %q is not list, create or delete", a.Action)
}

// tagTarget is the commit the tag ref points at, and whether it is an
// annotated tag.
func (r *Repo) tagTarget(ref *plumbing.Reference) (plumbing.Hash, bool, error) {
	t, err := r.git.TagObject(ref.Hash())
	if errors.Is(err, plumbing.ErrObjectNotFound) {
		return ref.Hash(), false, nil
	}
	if err != nil {
		return plumbing.ZeroHash, false, err
	}
	c, err := t.Commit()
	if err != nil {
		return t.Target, true, nil // a tag of something that is not a commit
	}
	return c.Hash, true, nil
}

func (r *Repo) listTags() (map[string]any, string, error) {
	it, err := r.git.Tags()
	if err != nil {
		return nil, "", err
	}
	tags := []tagItem{}
	err = it.ForEach(func(ref *plumbing.Reference) error {
		target, annotated, err := r.tagTarget(ref)
		if err != nil {
			return err
		}
		tags = append(tags, tagItem{Name: ref.Name().Short(), Target: target.String(), Annotated: annotated})
		return nil
	})
	if err != nil && !errors.Is(err, storer.ErrStop) {
		return nil, "", err
	}
	slices.SortFunc(tags, func(a, b tagItem) int { return strings.Compare(a.Name, b.Name) })
	lines := make([]string, len(tags))
	for i, t := range tags {
		lines[i] = t.Name + " " + t.Target[:8]
	}
	return map[string]any{"tags": tags}, strings.Join(lines, "\n"), nil
}

// tagName is the full ref name of the tag name, or invalid_arguments.
func tagName(name string) (plumbing.ReferenceName, error) {
	if name == "" {
		return "", refuse("invalid_arguments", "name is required")
	}
	ref := plumbing.NewTagReferenceName(name)
	if err := ref.Validate(); err != nil {
		return "", refuse("invalid_arguments", "%q is not a valid tag name", name)
	}
	return ref, nil
}

func (r *Repo) createTag(name, at, message string) (map[string]any, string, error) {
	ref, err := tagName(name)
	if err != nil {
		return nil, "", err
	}
	c, err := r.resolve(at)
	if err != nil {
		return nil, "", err
	}
	if _, ok, err := r.exists(ref); err != nil {
		return nil, "", err
	} else if ok {
		return nil, "", refuse("tag_exists", "tag %s already exists", name)
	}
	var opts *git.CreateTagOptions
	if strings.TrimSpace(message) != "" {
		opts = &git.CreateTagOptions{Tagger: r.identity(), Message: message}
	}
	created, err := r.git.CreateTag(name, c.Hash, opts)
	if err != nil {
		return nil, "", err
	}
	// For an annotated tag the ref holds the tag object, not the commit.
	r.report(RefChange{Tool: "git_tag", Op: "tag_create", Ref: ref.String(), New: created.Hash().String()})
	return map[string]any{"tag": name, "target": c.Hash.String()},
		"created tag " + name + " at " + c.Hash.String()[:8], nil
}

func (r *Repo) deleteTag(name string) (map[string]any, string, error) {
	ref, err := tagName(name)
	if err != nil {
		return nil, "", err
	}
	tref, err := r.git.Storer.Reference(ref)
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		return nil, "", refuse("not_found", "tag %s does not exist", name)
	}
	if err != nil {
		return nil, "", err
	}
	target, _, err := r.tagTarget(tref)
	if err != nil {
		return nil, "", err
	}
	if err := r.git.DeleteTag(name); err != nil {
		return nil, "", err
	}
	r.report(RefChange{Tool: "git_tag", Op: "tag_delete", Ref: ref.String(), Old: tref.Hash().String()})
	return map[string]any{"tag": name, "target": target.String()},
		"deleted tag " + name + " (was " + target.String()[:8] + ")", nil
}
