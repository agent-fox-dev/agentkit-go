package gittools

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	fdiff "github.com/go-git/go-git/v5/plumbing/format/diff"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/utils/diff"
	"github.com/go-git/go-git/v5/utils/merkletrie"
	dmp "github.com/sergi/go-diff/diffmatchpatch"

	"github.com/agent-fox-dev/agentkit-go/tools"
)

// contextLines is the context of every unified diff, as git's default.
const contextLines = 3

// A fileDiff is one changed file of a diff: its path, its old path for a
// rename, its status (A, M, D or R) and its unified patch.
type fileDiff struct {
	Path    string `json:"path"`
	OldPath string `json:"old_path"`
	Status  string `json:"status"`
	Patch   string `json:"patch"`
}

// The two sides git_diff takes besides a ref.
const (
	sideWorktree = "worktree"
	sideIndex    = "index"
)

// diffSides is the diff from the side from to the side to, each "worktree",
// "index" or a ref, one entry per changed file sorted by path.
func (r *Repo) diffSides(ctx context.Context, from, to string) ([]fileDiff, error) {
	fromCommit, err := r.sideCommit(from)
	if err != nil {
		return nil, err
	}
	toCommit, err := r.sideCommit(to)
	if err != nil {
		return nil, err
	}
	if fromCommit != nil && toCommit != nil {
		a, err := fromCommit.Tree()
		if err != nil {
			return nil, err
		}
		b, err := toCommit.Tree()
		if err != nil {
			return nil, err
		}
		return treeDiff(ctx, a, b)
	}
	a, err := r.sideFiles(from, fromCommit)
	if err != nil {
		return nil, err
	}
	b, err := r.sideFiles(to, toCommit)
	if err != nil {
		return nil, err
	}
	return filesDiff(ctx, a, b)
}

// sideCommit is the commit a side names, or nil for the worktree and the
// index.
func (r *Repo) sideCommit(side string) (*object.Commit, error) {
	if side == sideWorktree || side == sideIndex {
		return nil, nil
	}
	return r.resolve(side)
}

// treeDiff is the diff between two trees, with renames detected, sorted by
// path.
func treeDiff(ctx context.Context, a, b *object.Tree) ([]fileDiff, error) {
	changes, err := object.DiffTreeWithOptions(ctx, a, b, &object.DiffTreeOptions{DetectRenames: true})
	if err != nil {
		return nil, err
	}
	out := make([]fileDiff, 0, len(changes))
	for _, c := range changes {
		action, err := c.Action()
		if err != nil {
			return nil, err
		}
		p, err := c.PatchContext(ctx)
		if err != nil {
			return nil, err
		}
		fd := fileDiff{Path: c.To.Name, Status: "M"}
		switch {
		case action == merkletrie.Insert:
			fd.Status = "A"
		case action == merkletrie.Delete:
			fd.Path, fd.Status = c.From.Name, "D"
		case c.From.Name != c.To.Name:
			fd.OldPath, fd.Status = c.From.Name, "R"
		}
		for _, fp := range p.FilePatches() {
			if fd.Patch, err = encodePatch(fp); err != nil {
				return nil, err
			}
		}
		out = append(out, fd)
	}
	slices.SortFunc(out, func(x, y fileDiff) int { return strings.Compare(x.Path, y.Path) })
	return out, nil
}

// A sideFile is one file of a side that is not a commit: the index or the
// working tree.
type sideFile struct {
	path string
	hash plumbing.Hash
	mode filemode.FileMode
	read func() ([]byte, error)
}

func (f *sideFile) Hash() plumbing.Hash     { return f.hash }
func (f *sideFile) Mode() filemode.FileMode { return f.mode }
func (f *sideFile) Path() string            { return f.path }

// sideFiles are the files of a side by path: a commit's tree, the index, or
// the working tree's tracked files as they are on disk (a tracked file
// missing from disk is absent; untracked files are not part of it).
func (r *Repo) sideFiles(side string, c *object.Commit) (map[string]*sideFile, error) {
	out := map[string]*sideFile{}
	if c != nil {
		tree, err := c.Tree()
		if err != nil {
			return nil, err
		}
		err = tree.Files().ForEach(func(f *object.File) error {
			out[f.Name] = &sideFile{path: f.Name, hash: f.Hash, mode: f.Mode, read: func() ([]byte, error) {
				s, err := f.Contents()
				return []byte(s), err
			}}
			return nil
		})
		return out, err
	}
	idx, err := r.git.Storer.Index()
	if err != nil {
		return nil, err
	}
	for _, e := range idx.Entries {
		if _, seen := out[e.Name]; seen {
			continue // a conflicted path has one entry per stage
		}
		if side == sideIndex {
			out[e.Name] = &sideFile{path: e.Name, hash: e.Hash, mode: e.Mode, read: r.blob(e.Hash)}
			continue
		}
		f, err := r.diskFile(e.Name)
		if err != nil {
			return nil, err
		}
		if f != nil {
			out[e.Name] = f
		}
	}
	return out, nil
}

// blob reads the blob h.
func (r *Repo) blob(h plumbing.Hash) func() ([]byte, error) {
	return func() ([]byte, error) {
		b, err := r.git.BlobObject(h)
		if err != nil {
			return nil, err
		}
		rd, err := b.Reader()
		if err != nil {
			return nil, err
		}
		defer rd.Close()
		var buf bytes.Buffer
		_, err = buf.ReadFrom(rd)
		return buf.Bytes(), err
	}
}

// diskFile is the working-tree file rel as git would store it, or nil when
// it is not on disk.
func (r *Repo) diskFile(rel string) (*sideFile, error) {
	if r.beyondSymlink(rel) {
		return nil, nil
	}
	p := filepath.Join(r.dir, filepath.FromSlash(rel))
	fi, err := os.Lstat(p)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var content []byte
	mode := filemode.Regular
	switch {
	case fi.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(p)
		if err != nil {
			return nil, err
		}
		content, mode = []byte(filepath.ToSlash(target)), filemode.Symlink
	case fi.IsDir():
		return nil, nil // a tracked file replaced by a directory is gone
	default:
		if content, err = os.ReadFile(p); err != nil {
			return nil, err
		}
		if fi.Mode()&0o111 != 0 {
			mode = filemode.Executable
		}
	}
	read := func() ([]byte, error) { return os.ReadFile(p) }
	if mode == filemode.Symlink {
		target := content
		read = func() ([]byte, error) { return target, nil }
	}
	// Only the hash is kept: a regular file is read again when its patch
	// is made, so a diff never holds every file of the tree at once.
	return &sideFile{
		path: rel,
		hash: plumbing.ComputeHash(plumbing.BlobObject, content),
		mode: mode,
		read: read,
	}, nil
}

// filesDiff is the diff between two sides given as files, sorted by path.
// A path is changed when its blob or its mode differs; there is no rename
// detection.
func filesDiff(ctx context.Context, a, b map[string]*sideFile) ([]fileDiff, error) {
	var paths []string
	for p := range a {
		paths = append(paths, p)
	}
	for p := range b {
		if _, ok := a[p]; !ok {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)
	out := make([]fileDiff, 0, len(paths))
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		from, to := a[p], b[p]
		status := "M"
		switch {
		case from == nil:
			status = "A"
		case to == nil:
			status = "D"
		case from.hash == to.hash && from.mode == to.mode:
			continue
		}
		fp, err := newLinePatch(from, to)
		if err != nil {
			return nil, err
		}
		patch, err := encodePatch(fp)
		if err != nil {
			return nil, err
		}
		out = append(out, fileDiff{Path: p, Status: status, Patch: patch})
	}
	return out, nil
}

// A linePatch is the line diff of one file between two sides, which go-git
// builds only between two trees.
type linePatch struct {
	from, to fdiff.File
	chunks   []fdiff.Chunk
	binary   bool
}

func (p *linePatch) IsBinary() bool               { return p.binary }
func (p *linePatch) Files() (from, to fdiff.File) { return p.from, p.to }
func (p *linePatch) Chunks() []fdiff.Chunk        { return p.chunks }

type chunk struct {
	content string
	op      fdiff.Operation
}

func (c *chunk) Content() string       { return c.content }
func (c *chunk) Type() fdiff.Operation { return c.op }

// newLinePatch diffs the contents of from and to, either of which may be
// nil, line by line, as go-git diffs two trees.
func newLinePatch(from, to *sideFile) (*linePatch, error) {
	fp := &linePatch{}
	var a, b []byte
	var err error
	if from != nil {
		fp.from = from
		if a, err = from.read(); err != nil {
			return nil, err
		}
	}
	if to != nil {
		fp.to = to
		if b, err = to.read(); err != nil {
			return nil, err
		}
	}
	if isBinary(a) || isBinary(b) {
		fp.binary = true
		return fp, nil
	}
	for _, d := range diff.Do(string(a), string(b)) {
		op := fdiff.Equal
		switch d.Type {
		case dmp.DiffDelete:
			op = fdiff.Delete
		case dmp.DiffInsert:
			op = fdiff.Add
		}
		fp.chunks = append(fp.chunks, &chunk{content: d.Text, op: op})
	}
	return fp, nil
}

// isBinary reports whether content looks binary as git decides it: a NUL
// byte in its first 8000 bytes.
func isBinary(content []byte) bool {
	return bytes.IndexByte(content[:min(len(content), 8000)], 0) >= 0
}

// onePatch is a patch of one file, for the encoder.
type onePatch struct{ fp fdiff.FilePatch }

func (p onePatch) FilePatches() []fdiff.FilePatch { return []fdiff.FilePatch{p.fp} }
func (p onePatch) Message() string                { return "" }

// encodePatch is fp as a unified diff.
func encodePatch(fp fdiff.FilePatch) (string, error) {
	var buf bytes.Buffer
	if err := fdiff.NewUnifiedEncoder(&buf, contextLines).Encode(onePatch{fp}); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// truncate keeps whole patches, in order, while their total stays within
// tools.DefaultByteLimit, and empties every patch from the first that does
// not fit. It answers the text of the kept patches, ended by a line saying
// where the diff was cut when it was, and whether it was.
func truncate(files []fileDiff) (string, bool) {
	var b strings.Builder
	cut := false
	for i := range files {
		if cut || b.Len()+len(files[i].Patch) > tools.DefaultByteLimit {
			cut = true
			files[i].Patch = ""
			continue
		}
		b.WriteString(files[i].Patch)
	}
	if !cut {
		return b.String(), false
	}
	text := b.String()
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	return text + fmt.Sprintf("[diff truncated at %d bytes]", tools.DefaultByteLimit), true
}
