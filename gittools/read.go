package gittools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/storer"
)

// The bounds of git_log's max_count.
const (
	defaultLogCount = 20
	maxLogCount     = 500
)

// resolve is the commit ref names: a branch, a tag, a SHA or a revision
// expression such as HEAD~1.
func (r *Repo) resolve(ref string) (*object.Commit, error) {
	h, err := r.git.ResolveRevision(plumbing.Revision(ref))
	if err != nil {
		return nil, refuse("unknown_ref", "%q does not name a commit", ref)
	}
	c, err := r.git.CommitObject(*h)
	if err != nil {
		return nil, refuse("unknown_ref", "%q does not name a commit", ref)
	}
	return c, nil
}

// headState is where HEAD is: the branch it is on ("" when it is detached)
// and the commit it resolves to ("" before the first commit).
func (r *Repo) headState() (branch string, head plumbing.Hash, detached bool, err error) {
	raw, err := r.git.Storer.Reference(plumbing.HEAD)
	if err != nil {
		return "", plumbing.ZeroHash, false, err
	}
	if raw.Type() == plumbing.SymbolicReference {
		branch = raw.Target().Short()
	} else {
		detached = true
	}
	ref, err := r.git.Head()
	switch {
	case errors.Is(err, plumbing.ErrReferenceNotFound):
		return branch, plumbing.ZeroHash, detached, nil
	case err != nil:
		return "", plumbing.ZeroHash, false, err
	}
	return branch, ref.Hash(), detached, nil
}

// sha is h as a string, or "" for the zero hash.
func sha(h plumbing.Hash) string {
	if h.IsZero() {
		return ""
	}
	return h.String()
}

// date is t in RFC 3339.
func date(t time.Time) string { return t.Format(time.RFC3339) }

// subject is the first line of a commit message.
func subject(msg string) string {
	s, _, _ := strings.Cut(msg, "\n")
	return s
}

type statusEntry struct {
	Path     string `json:"path"`
	Staged   string `json:"staged"`
	Worktree string `json:"worktree"`
}

func (r *Repo) status(context.Context, json.RawMessage) (map[string]any, string, error) {
	wt, err := r.git.Worktree()
	if err != nil {
		return nil, "", err
	}
	st, err := wt.Status()
	if err != nil {
		return nil, "", err
	}
	files := make([]statusEntry, 0, len(st))
	for path, fs := range st {
		if fs.Staging == git.Unmodified && fs.Worktree == git.Unmodified {
			continue
		}
		files = append(files, statusEntry{Path: path, Staged: string(rune(fs.Staging)), Worktree: string(rune(fs.Worktree))})
	}
	slices.SortFunc(files, func(a, b statusEntry) int { return strings.Compare(a.Path, b.Path) })
	branch, head, detached, err := r.headState()
	if err != nil {
		return nil, "", err
	}
	lines := make([]string, len(files))
	for i, f := range files {
		lines[i] = f.Staged + f.Worktree + " " + f.Path
	}
	return map[string]any{"branch": branch, "head": sha(head), "detached": detached, "files": files},
		strings.Join(lines, "\n"), nil
}

type diffArgs struct {
	From string `json:"from"`
	To   string `json:"to"`
}

func (r *Repo) diff(ctx context.Context, in json.RawMessage) (map[string]any, string, error) {
	a, err := decode[diffArgs](in)
	if err != nil {
		return nil, "", err
	}
	from, to := orDefault(a.From, "HEAD"), orDefault(a.To, sideWorktree)
	files, err := r.diffSides(ctx, from, to)
	if err != nil {
		return nil, "", err
	}
	text, truncated := truncate(files)
	return map[string]any{"files": files, "truncated": truncated}, text, nil
}

// orDefault is s, or def when s is empty.
func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

type logArgs struct {
	Ref      string `json:"ref"`
	Path     string `json:"path"`
	MaxCount int    `json:"max_count"`
}

type logEntry struct {
	SHA     string `json:"sha"`
	Author  string `json:"author"`
	Email   string `json:"email"`
	Date    string `json:"date"`
	Subject string `json:"subject"`
}

func (r *Repo) log(ctx context.Context, in json.RawMessage) (map[string]any, string, error) {
	a, err := decode[logArgs](in)
	if err != nil {
		return nil, "", err
	}
	limit := a.MaxCount
	switch {
	case limit < 1:
		limit = defaultLogCount
	case limit > maxLogCount:
		limit = maxLogCount
	}
	from, err := r.resolve(orDefault(a.Ref, "HEAD"))
	if err != nil {
		return nil, "", err
	}
	opts := &git.LogOptions{From: from.Hash, Order: git.LogOrderCommitterTime}
	if a.Path != "" {
		p := strings.TrimSuffix(a.Path, "/")
		opts.PathFilter = func(f string) bool { return f == p || strings.HasPrefix(f, p+"/") }
	}
	it, err := r.git.Log(opts)
	if err != nil {
		return nil, "", err
	}
	defer it.Close()
	commits := make([]logEntry, 0, min(limit, 64))
	truncated := false
	err = it.ForEach(func(c *object.Commit) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(commits) == limit {
			truncated = true
			return storer.ErrStop
		}
		commits = append(commits, logEntry{
			SHA: c.Hash.String(), Author: c.Author.Name, Email: c.Author.Email,
			Date: date(c.Author.When), Subject: subject(c.Message),
		})
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	lines := make([]string, len(commits))
	for i, c := range commits {
		lines[i] = c.SHA[:8] + " " + c.Subject
	}
	return map[string]any{"commits": commits, "truncated": truncated}, strings.Join(lines, "\n"), nil
}

type showArgs struct {
	Ref  string `json:"ref"`
	Path string `json:"path"`
}

func (r *Repo) show(ctx context.Context, in json.RawMessage) (map[string]any, string, error) {
	a, err := decode[showArgs](in)
	if err != nil {
		return nil, "", err
	}
	ref := orDefault(a.Ref, "HEAD")
	c, err := r.resolve(ref)
	if err != nil {
		return nil, "", err
	}
	if a.Path != "" {
		content, err := fileAt(c, a.Path, ref)
		if err != nil {
			return nil, "", err
		}
		return map[string]any{"ref": ref, "path": a.Path, "content": content}, content, nil
	}
	tree, err := c.Tree()
	if err != nil {
		return nil, "", err
	}
	parentTree := &object.Tree{}
	parents := make([]string, 0, c.NumParents())
	for _, p := range c.ParentHashes {
		parents = append(parents, p.String())
	}
	if c.NumParents() > 0 {
		p, err := c.Parent(0)
		if err != nil {
			return nil, "", err
		}
		if parentTree, err = p.Tree(); err != nil {
			return nil, "", err
		}
	}
	files, err := treeDiff(ctx, parentTree, tree)
	if err != nil {
		return nil, "", err
	}
	patches, truncated := truncate(files)
	text := fmt.Sprintf("commit %s\nAuthor: %s <%s>\nDate: %s\n\n%s\n\n",
		c.Hash, c.Author.Name, c.Author.Email, date(c.Author.When), c.Message) + patches
	return map[string]any{
		"sha": c.Hash.String(), "author": c.Author.Name, "email": c.Author.Email,
		"date": date(c.Author.When), "message": c.Message, "parents": parents,
		"files": files, "truncated": truncated,
	}, text, nil
}

// fileAt is the content of path in c, which ref named, or not_found.
func fileAt(c *object.Commit, path, ref string) (string, error) {
	f, err := c.File(path)
	if errors.Is(err, object.ErrFileNotFound) || errors.Is(err, object.ErrDirectoryNotFound) {
		return "", refuse("not_found", "%s is not in the tree at %s", path, ref)
	}
	if err != nil {
		return "", err
	}
	return f.Contents()
}

type blameArgs struct {
	Path  string `json:"path"`
	Ref   string `json:"ref"`
	Start int    `json:"start"`
	End   int    `json:"end"`
}

type blameEntry struct {
	Line   int    `json:"line"`
	SHA    string `json:"sha"`
	Author string `json:"author"`
	Date   string `json:"date"`
	Text   string `json:"text"`
}

func (r *Repo) blame(_ context.Context, in json.RawMessage) (map[string]any, string, error) {
	a, err := decode[blameArgs](in)
	if err != nil {
		return nil, "", err
	}
	ref := orDefault(a.Ref, "HEAD")
	c, err := r.resolve(ref)
	if err != nil {
		return nil, "", err
	}
	if a.Path == "" {
		return nil, "", refuse("invalid_arguments", "path is required")
	}
	if _, err := fileAt(c, a.Path, ref); err != nil {
		return nil, "", err
	}
	res, err := git.Blame(c, a.Path)
	if err != nil {
		return nil, "", err
	}
	start, end := max(a.Start, 1), a.End
	if end < 1 || end > len(res.Lines) {
		end = len(res.Lines)
	}
	lines := make([]blameEntry, 0, max(end-start+1, 0))
	text := make([]string, 0, cap(lines))
	for n := start; n <= end; n++ {
		l := res.Lines[n-1]
		lines = append(lines, blameEntry{Line: n, SHA: l.Hash.String(), Author: l.AuthorName, Date: date(l.Date), Text: l.Text})
		text = append(text, fmt.Sprintf("%s %d\t%s", l.Hash.String()[:8], n, l.Text))
	}
	return map[string]any{"path": a.Path, "ref": ref, "lines": lines}, strings.Join(text, "\n"), nil
}
