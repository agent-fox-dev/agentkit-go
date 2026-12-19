package gittools

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/go-git/go-git/v5"

	"github.com/agent-fox-dev/agentkit-go/tools"
)

// Options are the embedder's choices for a Repo. Every field is a value: the
// library reads no file, flag or environment variable.
type Options struct {
	// Remotes names the remotes the tools may fetch from and push to. Nil
	// means origin when the repository has it and no remote otherwise; a
	// non-nil list, empty included, is used as given.
	Remotes []string
	// Protect lists glob patterns (path.Match) of branch names no tool may
	// commit to, move, delete or push to. Nil means the default: the branch
	// the first allowed remote's HEAD points at, else the branch checked out
	// when New ran. A non-nil empty slice protects nothing.
	Protect []string
	// Token is sent as the password of HTTP basic auth, with the user name
	// x-access-token, on every fetch, pull and push. Empty sends none.
	Token string
	// CABundle is PEM certificates trusted, beside the system's, by every
	// fetch, pull and push.
	CABundle []byte
	// AuthorName and AuthorEmail are the author and committer of every
	// commit, and the tagger of every annotated tag. Each defaults on its own
	// to codebox and codebox@localhost.
	AuthorName  string
	AuthorEmail string
	// ReadOnly serves only the five tools that read.
	ReadOnly bool
	// Index, when set, is told (Invalidate("")) after every call that
	// changed files in the working tree. It is called while the Repo's lock
	// is held, so it must not call a tool of the same Repo.
	Index tools.Index
	// OnRefChange, when set, is called once after every write that moved,
	// created or deleted a ref, a write that failed after it had moved one
	// included. It is called while the Repo's lock is held, so it must not
	// call a tool of the same Repo.
	OnRefChange func(RefChange)
}

// A RefChange is one ref a git tool moved, created or deleted.
type RefChange struct {
	Tool string // the tool that made the change, such as git_commit
	// Op is commit, branch_create, branch_delete, tag_create, tag_delete,
	// checkout, merge, reset, pull or push.
	Op     string
	Ref    string // the full ref name, or HEAD
	Old    string // the SHA before; "" for a created ref
	New    string // the SHA after; "" for a deleted ref
	Remote string // the remote, for a push
	Forced bool   // whether a push was forced
}

// A Repo is the git tools over one repository. Its tools run one call at a
// time: go-git does not make concurrent writes to one worktree safe.
type Repo struct {
	dir       string
	opts      Options
	git       *git.Repository // nil when dir is not a repository's root
	remotes   []string
	urls      map[string]string // each allowed remote's URL, read in New
	protected []string

	mu sync.Mutex
}

// New opens the repository whose root is dir: the directory holding its .git,
// never a directory inside it. A dir that is not a repository's root is not an
// error: New returns a Repo whose every tool answers not_a_repository and
// changes nothing. New refuses a name in Options.Remotes the repository does
// not have (ErrUnknownRemote) and an allowed remote whose first URL does not
// use https:// (ErrUnsupportedRemote). It makes no network call.
func New(dir string, opts Options) (*Repo, error) {
	r := &Repo{dir: dir, opts: opts, remotes: []string{}, urls: map[string]string{}, protected: []string{}}
	for _, p := range opts.Protect {
		if _, err := path.Match(p, ""); err != nil {
			return nil, fmt.Errorf("gittools: protect pattern %q: %w", p, err)
		}
	}
	g, err := git.PlainOpen(dir)
	if errors.Is(err, git.ErrRepositoryNotExists) {
		return r, nil
	}
	if err != nil {
		return nil, fmt.Errorf("gittools: open %s: %w", dir, err)
	}
	r.git = g
	if r.remotes, r.urls, err = allowedRemotes(g, opts.Remotes); err != nil {
		return nil, err
	}
	r.protected = protectedPatterns(g, opts.Protect, r.remotes)
	return r, nil
}

// allowedRemotes checks the remotes the tools may use: want as given, or,
// when it is nil, origin when the repository has it. It returns their names
// and each one's URL, which every later fetch, pull and push uses: a URL
// changed in the configuration after New is never contacted.
func allowedRemotes(g *git.Repository, want []string) ([]string, map[string]string, error) {
	names := slices.Clone(want)
	byName := map[string]string{}
	if want == nil {
		names = []string{}
		if _, err := g.Remote("origin"); err == nil {
			names = []string{"origin"}
		}
	}
	for _, name := range names {
		rem, err := g.Remote(name)
		if errors.Is(err, git.ErrRemoteNotFound) {
			return nil, nil, fmt.Errorf("%w %q", ErrUnknownRemote, name)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("gittools: remote %q: %w", name, err)
		}
		// The URL is left out of the error: it may carry a credential.
		urls := rem.Config().URLs
		if len(urls) == 0 || !strings.HasPrefix(urls[0], "https://") {
			return nil, nil, fmt.Errorf("%w: remote %q", ErrUnsupportedRemote, name)
		}
		byName[name] = urls[0]
	}
	return names, byName, nil
}

// Remotes returns the names of the remotes the tools may use, in the order
// they were allowed. The first is the default of git_fetch and git_push.
func (r *Repo) Remotes() []string { return slices.Clone(r.remotes) }

// Protected returns the patterns of the protected branches, fixed when New
// ran.
func (r *Repo) Protected() []string { return slices.Clone(r.protected) }
