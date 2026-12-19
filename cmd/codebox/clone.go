package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/go-git/go-git/v5/storage/memory"

	"github.com/agent-fox-dev/agentkit-go/gittools"
	"github.com/agent-fox-dev/agentkit-go/tools"
)

// cloneStart decides, before anything is built, whether open clones: not
// without --clone-url; not when --dir already holds a clone of it, which is
// said on stderr and served as it is. A --dir that holds anything else is
// refused.
func (s settings) cloneStart(stderr io.Writer) (bool, error) {
	if s.cloneURL == "" {
		return false, nil
	}
	if holdsClone(s.dir, s.cloneURL) {
		fmt.Fprintf(stderr, "codebox: %s already holds a clone of %s; serving it as it is\n", s.dir, s.cloneURL)
		return false, nil
	}
	return true, s.refuseOccupied()
}

// preCloneGit is the git tools as the clone will serve them, built over a
// fresh empty directory so that the selection can be refused before the
// clone: their names do not depend on the repository. --remotes is checked
// against origin, the one remote a clone has.
func (s settings) preCloneGit() (*gittools.Repo, error) {
	for _, r := range s.remotes {
		if r != "origin" {
			return nil, &refusal{fmt.Sprintf("codebox %s: %v", s.mode, fmt.Errorf("%w %q", gittools.ErrUnknownRemote, r))}
		}
	}
	empty, err := os.MkdirTemp("", "codebox-tools-")
	if err != nil {
		return nil, fmt.Errorf("codebox: the git tools: %v", err)
	}
	defer func() { _ = os.RemoveAll(empty) }()
	shadow := s
	shadow.dir, shadow.remotes = empty, nil
	return shadow.openGit(nil)
}

// cloneAndOpen creates a missing --dir, clones into it, and opens the git
// tools over the clone.
func (s settings) cloneAndOpen(index tools.Index, stderr io.Writer) (*gittools.Repo, error) {
	created, err := makeDir(s.dir)
	if err != nil {
		removeCreated(created)
		return nil, fmt.Errorf("codebox: creating %s: %v", s.dir, unwrapPath(err))
	}
	if err := s.clone(stderr, created); err != nil {
		return nil, err
	}
	return s.openGit(index)
}

// lostFound is the directory an ext4 volume carries at its root; a --dir
// holding only it counts as empty, since a fresh volume mounted there is.
const lostFound = "lost+found"

// cloneURLProblem says why u cannot be cloned, or "". Only https:// is
// served, and the token belongs in --git-token-file, not in a URL a log may
// print, so a URL with user information is refused. The answer never
// repeats the URL.
func cloneURLProblem(u string) string {
	if !strings.HasPrefix(u, "https://") {
		return "must be an https:// URL"
	}
	p, err := url.Parse(u)
	switch {
	case err != nil:
		return "is not a URL"
	case p.User != nil:
		return "must not carry a user name or password; give the token in --git-token-file"
	case p.Host == "":
		return "names no host"
	}
	return ""
}

// holdsClone reports whether dir is already a clone of u: it has a .git entry
// and the first URL of its remote origin is u, as a restarted container finds
// the volume it cloned into.
func holdsClone(dir, u string) bool {
	if _, err := os.Lstat(filepath.Join(dir, ".git")); err != nil {
		return false
	}
	repo, err := git.PlainOpen(dir)
	if err != nil {
		return false
	}
	rem, err := repo.Remote("origin")
	if err != nil {
		return false
	}
	urls := rem.Config().URLs
	return len(urls) > 0 && urls[0] == u
}

// refuseOccupied refuses a --dir that holds anything but lost+found, since
// the clone would mix with it; it is left as it is.
func (s settings) refuseOccupied() error {
	es, err := os.ReadDir(s.dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return s.refuse("dir", "%s: %v", s.dir, unwrapPath(err))
	}
	for _, e := range es {
		if e.Name() != lostFound || !e.IsDir() {
			return s.refuse("dir", "%s is not empty and holds no clone of the %s repository", s.dir, s.labels["clone-url"])
		}
	}
	return nil
}

// makeDir creates dir and its missing parents, and returns the directories
// it created, outermost first.
func makeDir(dir string) ([]string, error) {
	var missing []string
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		if _, err := os.Lstat(d); err == nil {
			break
		}
		missing = append([]string{d}, missing...)
		if filepath.Dir(d) == d {
			break
		}
	}
	if len(missing) == 0 {
		return nil, nil
	}
	return missing, os.MkdirAll(dir, 0o755)
}

// removeCreated removes the directories makeDir created, innermost first,
// each only when it is empty.
func removeCreated(created []string) {
	for i := len(created) - 1; i >= 0; i-- {
		_ = os.Remove(created[i])
	}
}

// missingRef is a --ref that names no branch, tag or commit of the remote.
type missingRef string

func (m missingRef) Error() string { return "ref " + string(m) + " does not exist" }

// clone clones --clone-url into --dir, checks out --ref and says so on
// stderr. A clone that fails removes what it wrote in --dir and the
// directories created for it, and is one line naming the cause.
func (s settings) clone(stderr io.Writer, created []string) error {
	before := map[string]bool{}
	if es, err := os.ReadDir(s.dir); err == nil {
		for _, e := range es {
			before[e.Name()] = true
		}
	}
	fmt.Fprintf(stderr, "codebox: cloning %s into %s\n", s.cloneURL, s.dir)
	sha, label, err := s.cloneInto(context.Background())
	if err != nil {
		if es, rerr := os.ReadDir(s.dir); rerr == nil {
			for _, e := range es {
				if !before[e.Name()] {
					_ = os.RemoveAll(filepath.Join(s.dir, e.Name()))
				}
			}
		}
		removeCreated(created)
		return fmt.Errorf("codebox: cloning %s failed: %s", s.cloneURL, s.cloneCause(err))
	}
	fmt.Fprintf(stderr, "codebox: cloned %s at %s (%s)\n", s.cloneURL, sha, label)
	return nil
}

// cloneInto lists the remote, so that a --ref it does not have is one clear
// failure and its HEAD names the default branch; clones every branch and tag
// into --dir; checks out --ref, detached for a tag (peeled to its commit) or
// a commit; and writes refs/remotes/origin/HEAD, which go-git does not, so
// the git tools find the default branch to protect. It returns the commit
// checked out and what it is: the branch's or tag's name, or "detached".
func (s settings) cloneInto(ctx context.Context) (sha, label string, err error) {
	var auth transport.AuthMethod
	if s.token != "" {
		auth = &githttp.BasicAuth{Username: "x-access-token", Password: s.token}
	}
	rem := git.NewRemote(memory.NewStorage(), &config.RemoteConfig{Name: "origin", URLs: []string{s.cloneURL}})
	refs, err := rem.ListContext(ctx, &git.ListOptions{Auth: auth, CABundle: s.caBundle})
	if err != nil {
		return "", "", err
	}
	listed := map[plumbing.ReferenceName]bool{}
	var defaultBranch plumbing.ReferenceName
	for _, r := range refs {
		listed[r.Name()] = true
		if r.Name() == plumbing.HEAD && r.Type() == plumbing.SymbolicReference {
			defaultBranch = r.Target()
		}
	}
	branch, detached := defaultBranch, false
	switch ref := s.ref; {
	case ref == "":
		if defaultBranch == "" {
			return "", "", missingRef("HEAD")
		}
		label = defaultBranch.Short()
	case listed[plumbing.NewBranchReferenceName(ref)]:
		branch, label = plumbing.NewBranchReferenceName(ref), ref
	case listed[plumbing.NewTagReferenceName(ref)]:
		detached, label = true, ref
	case isCommitHash(ref):
		detached, label = true, "detached"
	default:
		return "", "", missingRef(ref)
	}
	repo, err := git.PlainCloneContext(ctx, s.dir, false, &git.CloneOptions{
		URL:           s.cloneURL,
		Auth:          auth,
		ReferenceName: branch,
		Tags:          git.AllTags,
		CABundle:      s.caBundle,
	})
	if err != nil {
		return "", "", err
	}
	if detached {
		h, err := s.refCommit(repo)
		if err != nil {
			return "", "", err
		}
		wt, err := repo.Worktree()
		if err != nil {
			return "", "", err
		}
		if err := wt.Checkout(&git.CheckoutOptions{Hash: h}); err != nil {
			return "", "", err
		}
	}
	if defaultBranch != "" {
		originHEAD := plumbing.NewSymbolicReference(plumbing.NewRemoteHEADReferenceName("origin"),
			plumbing.NewRemoteReferenceName("origin", defaultBranch.Short()))
		if err := repo.Storer.SetReference(originHEAD); err != nil {
			return "", "", err
		}
	}
	head, err := repo.Head()
	if err != nil {
		return "", "", err
	}
	return head.Hash().String(), label, nil
}

// refCommit is the commit --ref names in the clone: a tag's target peeled to
// its commit, or the given hash, which must name a commit the clone has.
func (s settings) refCommit(repo *git.Repository) (plumbing.Hash, error) {
	if isCommitHash(s.ref) {
		h := plumbing.NewHash(s.ref)
		if _, err := repo.CommitObject(h); err != nil {
			return plumbing.ZeroHash, missingRef(s.ref)
		}
		return h, nil
	}
	ref, err := repo.Reference(plumbing.NewTagReferenceName(s.ref), true)
	if err != nil {
		return plumbing.ZeroHash, missingRef(s.ref)
	}
	h := ref.Hash()
	if tag, err := repo.TagObject(h); err == nil {
		c, err := tag.Commit()
		if err != nil {
			return plumbing.ZeroHash, err
		}
		h = c.Hash
	}
	return h, nil
}

// isCommitHash reports whether ref is 40 hexadecimal characters.
func isCommitHash(ref string) bool {
	if len(ref) != 40 {
		return false
	}
	for _, r := range ref {
		if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
			return false
		}
	}
	return true
}

// cloneCause is a failed clone's cause, in the words of the git tools'
// error codes: unreachable, a refused credential, a missing one, a missing
// ref; else go-git's own text, without the token.
func (s settings) cloneCause(err error) string {
	var missing missingRef
	switch {
	case errors.As(err, &missing):
		return missing.Error()
	case errors.Is(err, transport.ErrAuthorizationFailed),
		errors.Is(err, transport.ErrAuthenticationRequired) && s.token != "":
		return "the credential was refused"
	case errors.Is(err, transport.ErrAuthenticationRequired):
		return "the remote needs a credential"
	case unreachable(err):
		return "the remote cannot be reached"
	}
	text := err.Error()
	if s.token != "" {
		text = strings.ReplaceAll(text, s.token, "[token]")
	}
	return text
}

// unreachable reports whether err means the remote could not be reached: a
// connection refused or failed, a name that does not resolve, a TLS
// handshake that failed, or the context ending.
func unreachable(err error) bool {
	var (
		unknownCA x509.UnknownAuthorityError
		hostname  x509.HostnameError
		invalid   x509.CertificateInvalidError
		verify    *tls.CertificateVerificationError
		record    tls.RecordHeaderError
		op        *net.OpError
		dns       *net.DNSError
	)
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, syscall.ECONNREFUSED) ||
		errors.As(err, &unknownCA) || errors.As(err, &hostname) || errors.As(err, &invalid) ||
		errors.As(err, &verify) || errors.As(err, &record) || errors.As(err, &op) || errors.As(err, &dns)
}
