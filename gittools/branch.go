package gittools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// report tells the embedder about one ref change, once it has happened.
func (r *Repo) report(c RefChange) {
	if r.opts.OnRefChange != nil {
		r.opts.OnRefChange(c)
	}
}

// invalidate tells the search index that files in the working tree changed.
func (r *Repo) invalidate() {
	if r.opts.Index != nil {
		r.opts.Index.Invalidate("")
	}
}

// headRef is the ref a commit or a reset moves: the branch HEAD is on, or
// HEAD itself when it is detached.
func headRef(branch string) string {
	if branch == "" {
		return "HEAD"
	}
	return plumbing.NewBranchReferenceName(branch).String()
}

// dirtyPaths are the tracked paths with a staged or unstaged change, sorted;
// untracked paths do not count.
func (r *Repo) dirtyPaths() ([]string, error) {
	wt, err := r.git.Worktree()
	if err != nil {
		return nil, err
	}
	st, err := wt.Status()
	if err != nil {
		return nil, err
	}
	var paths []string
	for p, fs := range st {
		changed := func(c git.StatusCode) bool { return c != git.Unmodified && c != git.Untracked }
		if changed(fs.Staging) || changed(fs.Worktree) {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)
	return paths, nil
}

// refuseDirty is dirty_worktree when a tracked path has a change.
func (r *Repo) refuseDirty() error {
	paths, err := r.dirtyPaths()
	if err != nil {
		return err
	}
	if len(paths) > 0 {
		return refuse("dirty_worktree", "uncommitted changes in %s", strings.Join(paths, ", "))
	}
	return nil
}

type checkoutArgs struct {
	Target string `json:"target"`
}

func (r *Repo) checkout(_ context.Context, in json.RawMessage) (map[string]any, string, error) {
	a, err := decode[checkoutArgs](in)
	if err != nil {
		return nil, "", err
	}
	if a.Target == "" {
		return nil, "", refuse("invalid_arguments", "target is required")
	}
	opts := &git.CheckoutOptions{}
	branchRef := plumbing.NewBranchReferenceName(a.Target)
	if h, ok, err := r.exists(branchRef); err != nil {
		return nil, "", err
	} else if ok && branchRef.Validate() == nil {
		opts.Branch = branchRef
		if _, err := r.git.CommitObject(h); err != nil {
			return nil, "", err
		}
	} else {
		c, err := r.resolve(a.Target)
		if err != nil {
			return nil, "", err
		}
		opts.Hash = c.Hash
	}
	if err := r.refuseDirty(); err != nil {
		return nil, "", err
	}
	oldBranch, oldHead, _, err := r.headState()
	if err != nil {
		return nil, "", err
	}
	wt, err := r.git.Worktree()
	if err != nil {
		return nil, "", err
	}
	if err := wt.Checkout(opts); err != nil {
		return nil, "", err
	}
	branch, head, detached, err := r.headState()
	if err != nil {
		return nil, "", err
	}
	if head != oldHead {
		r.invalidate()
	}
	if head != oldHead || branch != oldBranch {
		r.report(RefChange{Tool: "git_checkout", Op: "checkout", Ref: "HEAD", Old: sha(oldHead), New: sha(head)})
	}
	text := "switched to branch " + branch
	if detached {
		text = "HEAD is now at " + head.String()[:8]
	}
	return map[string]any{"branch": branch, "head": head.String(), "detached": detached}, text, nil
}

// headCommit is the commit HEAD resolves to, with the branch HEAD is on.
func (r *Repo) headCommit() (string, *object.Commit, error) {
	branch, head, _, err := r.headState()
	if err != nil {
		return "", nil, err
	}
	if head.IsZero() {
		return "", nil, refuse("unknown_ref", "HEAD has no commit yet")
	}
	c, err := r.git.CommitObject(head)
	return branch, c, err
}

type mergeArgs struct {
	Ref string `json:"ref"`
}

func (r *Repo) merge(_ context.Context, in json.RawMessage) (map[string]any, string, error) {
	a, err := decode[mergeArgs](in)
	if err != nil {
		return nil, "", err
	}
	if a.Ref == "" {
		return nil, "", refuse("invalid_arguments", "ref is required")
	}
	target, err := r.resolve(a.Ref)
	if err != nil {
		return nil, "", err
	}
	branch, head, err := r.headCommit()
	if err != nil {
		return nil, "", err
	}
	upToDate := target.Hash == head.Hash
	if !upToDate {
		if upToDate, err = target.IsAncestor(head); err != nil {
			return nil, "", err
		}
	}
	data := map[string]any{"branch": branch, "old": head.Hash.String(), "new": head.Hash.String(), "fast_forward": false}
	if upToDate {
		return data, "already up to date", nil
	}
	if err := r.refuseProtected(branch); err != nil {
		return nil, "", err
	}
	ff, err := head.IsAncestor(target)
	if err != nil {
		return nil, "", err
	}
	if !ff {
		return nil, "", refuse("not_fast_forward", "%s has diverged from HEAD; only a fast-forward is done", a.Ref)
	}
	if err := r.refuseDirty(); err != nil {
		return nil, "", err
	}
	wt, err := r.git.Worktree()
	if err != nil {
		return nil, "", err
	}
	if err := wt.Reset(&git.ResetOptions{Commit: target.Hash, Mode: git.MergeReset}); err != nil {
		return nil, "", err
	}
	r.invalidate()
	r.report(RefChange{Tool: "git_merge", Op: "merge", Ref: headRef(branch), Old: head.Hash.String(), New: target.Hash.String()})
	data["new"], data["fast_forward"] = target.Hash.String(), true
	return data, "fast-forward " + head.Hash.String()[:8] + ".." + target.Hash.String()[:8], nil
}

type resetArgs struct {
	Ref  string `json:"ref"`
	Mode string `json:"mode"`
}

// resetModes are git_reset's modes.
var resetModes = map[string]git.ResetMode{"soft": git.SoftReset, "mixed": git.MixedReset, "hard": git.HardReset}

func (r *Repo) reset(_ context.Context, in json.RawMessage) (map[string]any, string, error) {
	a, err := decode[resetArgs](in)
	if err != nil {
		return nil, "", err
	}
	modeName := orDefault(a.Mode, "mixed")
	mode, ok := resetModes[modeName]
	if !ok {
		return nil, "", refuse("invalid_arguments", "mode %q is not soft, mixed or hard", a.Mode)
	}
	target, err := r.resolve(orDefault(a.Ref, "HEAD"))
	if err != nil {
		return nil, "", err
	}
	branch, head, err := r.headCommit()
	if err != nil {
		return nil, "", err
	}
	// Resetting to the commit the branch is at moves no ref.
	if target.Hash != head.Hash {
		if err := r.refuseProtected(branch); err != nil {
			return nil, "", err
		}
	}
	wt, err := r.git.Worktree()
	if err != nil {
		return nil, "", err
	}
	if mode == git.HardReset {
		err = r.hardReset(wt, target.Hash)
	} else {
		err = wt.Reset(&git.ResetOptions{Commit: target.Hash, Mode: mode})
	}
	if err != nil {
		return nil, "", err
	}
	if mode == git.HardReset {
		r.invalidate()
	}
	if target.Hash != head.Hash {
		r.report(RefChange{Tool: "git_reset", Op: "reset", Ref: headRef(branch), Old: head.Hash.String(), New: target.Hash.String()})
	}
	return map[string]any{"branch": branch, "old": head.Hash.String(), "new": target.Hash.String(), "mode": modeName},
		"HEAD is now at " + target.Hash.String()[:8], nil
}

// hardReset moves HEAD and the index to h and makes the working tree's
// tracked files match: each file of the new index is written, and each file
// the old index tracked that the new one lacks is removed. Untracked files
// are left alone, as git leaves them; go-git's HardReset deletes them.
func (r *Repo) hardReset(wt *git.Worktree, h plumbing.Hash) error {
	before, err := r.git.Storer.Index()
	if err != nil {
		return err
	}
	oldPaths := make([]string, 0, len(before.Entries))
	for _, e := range before.Entries {
		oldPaths = append(oldPaths, e.Name)
	}
	if err := wt.Reset(&git.ResetOptions{Commit: h, Mode: git.MixedReset}); err != nil {
		return err
	}
	after, err := r.git.Storer.Index()
	if err != nil {
		return err
	}
	var changed []string
	kept := map[string]bool{}
	for _, e := range after.Entries {
		kept[e.Name] = true
		f, err := r.diskFile(e.Name)
		if err != nil {
			return err
		}
		if f == nil || f.hash != e.Hash || f.mode != e.Mode {
			changed = append(changed, e.Name)
		}
	}
	if err := r.discard(after, changed); err != nil {
		return err
	}
	for _, p := range oldPaths {
		if !kept[p] {
			if err := removeTracked(r.dir, p); err != nil {
				return err
			}
		}
	}
	return nil
}

// removeTracked deletes the working-tree file rel and the directories it
// leaves empty, up to the root.
func removeTracked(root, rel string) error {
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	for dir := filepath.Dir(p); dir != root && strings.HasPrefix(dir, root); dir = filepath.Dir(dir) {
		if os.Remove(dir) != nil {
			break // not empty, or gone
		}
	}
	return nil
}
