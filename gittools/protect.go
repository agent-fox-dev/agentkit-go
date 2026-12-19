package gittools

import (
	"path"
	"slices"
	"strings"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
)

// protectedPatterns is the protected set New fixes for a Repo's lifetime:
// protect as given when it is not nil; otherwise the branch the first
// allowed remote's HEAD points to, else the branch HEAD is on, else none.
func protectedPatterns(g *git.Repository, protect, remotes []string) []string {
	if protect != nil {
		return slices.Clone(protect)
	}
	if len(remotes) > 0 {
		ref, err := g.Reference(plumbing.NewRemoteHEADReferenceName(remotes[0]), false)
		prefix := "refs/remotes/" + remotes[0] + "/"
		if err == nil && ref.Type() == plumbing.SymbolicReference && strings.HasPrefix(ref.Target().String(), prefix) {
			return []string{strings.TrimPrefix(ref.Target().String(), prefix)}
		}
	}
	head, err := g.Reference(plumbing.HEAD, false)
	if err == nil && head.Type() == plumbing.SymbolicReference && head.Target().IsBranch() {
		return []string{head.Target().Short()}
	}
	return []string{}
}

// refuseProtected is protected_branch when branch matches a protected
// pattern; a detached HEAD ("") is never protected.
func (r *Repo) refuseProtected(branch string) error {
	if branch == "" {
		return nil
	}
	for _, p := range r.protected {
		if ok, err := path.Match(p, branch); ok || err != nil {
			return refuse("protected_branch", "branch %s is protected (pattern %q)", branch, p)
		}
	}
	return nil
}
