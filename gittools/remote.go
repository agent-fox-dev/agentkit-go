package gittools

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strings"
	"syscall"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
)

// remoteFor is the allowed remote a call names, or the first allowed remote
// when it names none. Nothing is contacted before it answers.
func (r *Repo) remoteFor(arg string) (string, error) {
	if len(r.remotes) == 0 {
		if arg != "" {
			return "", refuse("unknown_remote", "%q is not an allowed remote: no remote is allowed", arg)
		}
		return "", refuse("unknown_remote", "no remote is allowed")
	}
	if arg == "" {
		return r.remotes[0], nil
	}
	if !slices.Contains(r.remotes, arg) {
		return "", refuse("unknown_remote", "%q is not an allowed remote; allowed: %s", arg, strings.Join(r.remotes, ", "))
	}
	return arg, nil
}

// auth is the credential every remote call sends: the operator's token as
// basic auth, or none.
func (r *Repo) auth() transport.AuthMethod {
	if r.opts.Token == "" {
		return nil
	}
	return &githttp.BasicAuth{Username: "x-access-token", Password: r.opts.Token}
}

// remoteError is the result of a remote call that failed: a credential the
// remote refused, a remote that could not be reached, or go-git's error.
func (r *Repo) remoteError(ctx context.Context, name string, err error) error {
	switch {
	case (errors.Is(err, transport.ErrAuthenticationRequired) || errors.Is(err, transport.ErrAuthorizationFailed)) && r.opts.Token == "":
		return refuse("auth_required", "remote %s requires a credential and no token is configured", name)
	case errors.Is(err, transport.ErrAuthenticationRequired):
		return refuse("auth_failed", "remote %s refused the configured token", name)
	case errors.Is(err, transport.ErrAuthorizationFailed):
		return refuse("auth_failed", "remote %s denied the configured token access", name)
	case ctx.Err() != nil:
		return refuse("unreachable", "remote %s did not answer before the call ended", name)
	}
	if reason := unreachable(err); reason != "" {
		return refuse("unreachable", "remote %s cannot be reached: %s", name, reason)
	}
	return err
}

// unreachable says why err means the remote could not be reached, or "".
func unreachable(err error) string {
	var (
		unknownCA x509.UnknownAuthorityError
		hostname  x509.HostnameError
		invalid   x509.CertificateInvalidError
		verify    *tls.CertificateVerificationError
		record    tls.RecordHeaderError
		op        *net.OpError
		dns       *net.DNSError
	)
	switch {
	case errors.As(err, &unknownCA), errors.As(err, &hostname), errors.As(err, &invalid), errors.As(err, &verify), errors.As(err, &record):
		return "the TLS handshake failed: its certificate is not trusted"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "the connection was refused"
	case errors.As(err, &dns):
		return "its host name does not resolve"
	case errors.As(err, &op):
		return "the connection failed"
	}
	return ""
}

// scrub removes the configured token and every allowed remote's URL (the
// one New read and the one configured now) from s: a URL becomes its
// remote's name.
func (r *Repo) scrub(s string) string {
	if s == "" || r.git == nil {
		return s
	}
	if r.opts.Token != "" {
		s = strings.ReplaceAll(s, r.opts.Token, "[token]")
	}
	for _, name := range r.remotes {
		urls := []string{r.urls[name]}
		if rem, err := r.git.Remote(name); err == nil {
			urls = append(urls, rem.Config().URLs...)
		}
		for _, u := range urls {
			if u != "" {
				s = strings.ReplaceAll(s, u, name)
			}
		}
	}
	return s
}

// refsUnder are the refs whose names begin with prefix, by name.
func (r *Repo) refsUnder(prefix string) (map[string]plumbing.Hash, error) {
	it, err := r.git.References()
	if err != nil {
		return nil, err
	}
	out := map[string]plumbing.Hash{}
	err = it.ForEach(func(ref *plumbing.Reference) error {
		if ref.Type() == plumbing.HashReference && strings.HasPrefix(ref.Name().String(), prefix) {
			out[ref.Name().String()] = ref.Hash()
		}
		return nil
	})
	return out, err
}

// fetchInto fetches spec from the remote name, with no tags: up to date is
// not an error.
func (r *Repo) fetchInto(ctx context.Context, name string, spec config.RefSpec) error {
	err := r.git.FetchContext(ctx, &git.FetchOptions{
		RemoteName: name,
		RemoteURL:  r.urls[name],
		RefSpecs:   []config.RefSpec{spec},
		Tags:       git.NoTags,
		Auth:       r.auth(),
		CABundle:   r.opts.CABundle,
	})
	if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
		return r.remoteError(ctx, name, err)
	}
	return nil
}

type fetchArgs struct {
	Remote string `json:"remote"`
}

// trackingMove is one remote-tracking ref a fetch moved.
type trackingMove struct {
	Ref string `json:"ref"`
	Old string `json:"old"`
	New string `json:"new"`
}

func (r *Repo) fetch(ctx context.Context, in json.RawMessage) (map[string]any, string, error) {
	a, err := decode[fetchArgs](in)
	if err != nil {
		return nil, "", err
	}
	name, err := r.remoteFor(a.Remote)
	if err != nil {
		return nil, "", err
	}
	prefix := "refs/remotes/" + name + "/"
	before, err := r.refsUnder(prefix)
	if err != nil {
		return nil, "", err
	}
	if err := r.fetchInto(ctx, name, config.RefSpec("+refs/heads/*:"+prefix+"*")); err != nil {
		return nil, "", err
	}
	after, err := r.refsUnder(prefix)
	if err != nil {
		return nil, "", err
	}
	moved := []trackingMove{}
	for ref, h := range after {
		if old, ok := before[ref]; !ok || old != h {
			moved = append(moved, trackingMove{Ref: ref, Old: sha(before[ref]), New: h.String()})
		}
	}
	slices.SortFunc(moved, func(x, y trackingMove) int { return strings.Compare(x.Ref, y.Ref) })
	text := "remote " + name + " has nothing new"
	if len(moved) > 0 {
		lines := make([]string, len(moved))
		for i, m := range moved {
			lines[i] = m.Ref + " " + orDefault(shortSHA(m.Old), "(new)") + " -> " + shortSHA(m.New)
		}
		text = strings.Join(lines, "\n")
	}
	return map[string]any{"remote": name, "updated": moved}, text, nil
}

// shortSHA is the first eight characters of a SHA, or "".
func shortSHA(s string) string {
	if len(s) > 8 {
		return s[:8]
	}
	return s
}

// upstream is the remote and branch git_pull takes branch from: its
// configured upstream when that remote is allowed, else the same branch on
// the first allowed remote.
func (r *Repo) upstream(branch string) (string, string, error) {
	if len(r.remotes) == 0 {
		return "", "", refuse("unknown_remote", "no remote is allowed")
	}
	cfg, err := r.git.Config()
	if err != nil {
		return "", "", err
	}
	if b, ok := cfg.Branches[branch]; ok && b.Merge.IsBranch() && slices.Contains(r.remotes, b.Remote) {
		return b.Remote, b.Merge.Short(), nil
	}
	return r.remotes[0], branch, nil
}

func (r *Repo) pull(ctx context.Context, in json.RawMessage) (map[string]any, string, error) {
	if _, err := decode[struct{}](in); err != nil {
		return nil, "", err
	}
	branch, head, err := r.headCommit()
	if err != nil {
		return nil, "", err
	}
	if branch == "" {
		return nil, "", refuse("unknown_ref", "HEAD is detached: there is no branch to pull")
	}
	name, from, err := r.upstream(branch)
	if err != nil {
		return nil, "", err
	}
	if err := r.refuseProtected(branch); err != nil {
		return nil, "", err
	}
	tracking := "refs/remotes/" + name + "/" + from
	if err := r.fetchInto(ctx, name, config.RefSpec("+refs/heads/"+from+":"+tracking)); err != nil {
		return nil, "", err
	}
	ref, err := r.git.Reference(plumbing.ReferenceName(tracking), true)
	if err != nil {
		return nil, "", refuse("unknown_ref", "remote %s has no branch %s", name, from)
	}
	target, err := r.git.CommitObject(ref.Hash())
	if err != nil {
		return nil, "", err
	}
	data := map[string]any{"branch": branch, "old": head.Hash.String(), "new": head.Hash.String()}
	upToDate := target.Hash == head.Hash
	if !upToDate {
		if upToDate, err = target.IsAncestor(head); err != nil {
			return nil, "", err
		}
	}
	if upToDate {
		return data, "already up to date", nil
	}
	ff, err := head.IsAncestor(target)
	if err != nil {
		return nil, "", err
	}
	if !ff {
		return nil, "", refuse("not_fast_forward", "%s on %s has diverged from %s; only a fast-forward is done", from, name, branch)
	}
	if err := r.refuseDirty(target); err != nil {
		return nil, "", err
	}
	wt, err := r.git.Worktree()
	if err != nil {
		return nil, "", err
	}
	if err := wt.Reset(&git.ResetOptions{Commit: target.Hash, Mode: git.MergeReset}); err != nil {
		r.settle(RefChange{Tool: "git_pull", Op: "pull", Ref: headRef(branch)}, branch, head.Hash)
		return nil, "", err
	}
	r.invalidate()
	r.report(RefChange{Tool: "git_pull", Op: "pull", Ref: headRef(branch), Old: head.Hash.String(), New: target.Hash.String()})
	data["new"] = target.Hash.String()
	return data, "fast-forward " + shortSHA(head.Hash.String()) + ".." + shortSHA(target.Hash.String()), nil
}

type pushArgs struct {
	Remote string `json:"remote"`
	Ref    string `json:"ref"`
	Force  bool   `json:"force"`
}

// pushRef is the full local ref git_push sends for arg: a branch, else a
// tag; the current branch when arg is empty.
func (r *Repo) pushRef(arg string) (*plumbing.Reference, error) {
	if arg == "" {
		branch, _, _, err := r.headState()
		if err != nil {
			return nil, err
		}
		if branch == "" {
			return nil, refuse("unknown_ref", "HEAD is detached: name the branch or tag to push")
		}
		arg = branch
	}
	names := []plumbing.ReferenceName{plumbing.NewBranchReferenceName(arg), plumbing.NewTagReferenceName(arg)}
	if strings.HasPrefix(arg, "refs/heads/") || strings.HasPrefix(arg, "refs/tags/") {
		names = []plumbing.ReferenceName{plumbing.ReferenceName(arg)}
	}
	for _, n := range names {
		ref, err := r.git.Reference(n, false)
		if err == nil && ref.Type() == plumbing.HashReference {
			return ref, nil
		}
	}
	return nil, refuse("unknown_ref", "%q is not a local branch or tag", arg)
}

// remoteSHA is the SHA the remote name has for ref, read from the remote
// itself, or "" when it lacks the ref.
func (r *Repo) remoteSHA(ctx context.Context, name string, ref plumbing.ReferenceName) (string, error) {
	// The URL New read, not whatever the configuration holds now.
	rem := git.NewRemote(r.git.Storer, &config.RemoteConfig{Name: name, URLs: []string{r.urls[name]}})
	refs, err := rem.ListContext(ctx, &git.ListOptions{Auth: r.auth(), CABundle: r.opts.CABundle})
	if errors.Is(err, transport.ErrEmptyRemoteRepository) {
		return "", nil
	}
	if err != nil {
		return "", r.remoteError(ctx, name, err)
	}
	for _, x := range refs {
		if x.Name() == ref && x.Type() == plumbing.HashReference {
			return x.Hash().String(), nil
		}
	}
	return "", nil
}

func (r *Repo) push(ctx context.Context, in json.RawMessage) (map[string]any, string, error) {
	a, err := decode[pushArgs](in)
	if err != nil {
		return nil, "", err
	}
	name, err := r.remoteFor(a.Remote)
	if err != nil {
		return nil, "", err
	}
	ref, err := r.pushRef(a.Ref)
	if err != nil {
		return nil, "", err
	}
	full := ref.Name()
	if full.IsBranch() {
		if err := r.refuseProtected(full.Short()); err != nil {
			return nil, "", err
		}
	}
	old, err := r.remoteSHA(ctx, name, full)
	if err != nil {
		return nil, "", err
	}
	spec := config.RefSpec(full.String() + ":" + full.String())
	if a.Force {
		spec = "+" + spec
	}
	err = r.git.PushContext(ctx, &git.PushOptions{
		RemoteName: name,
		RemoteURL:  r.urls[name],
		RefSpecs:   []config.RefSpec{spec},
		Auth:       r.auth(),
		CABundle:   r.opts.CABundle,
	})
	switch {
	case errors.Is(err, git.ErrForceNeeded):
		return nil, "", refuse("rejected", "non-fast-forward update: %s: %v", full, err)
	case err != nil && strings.HasPrefix(err.Error(), "non-fast-forward update"):
		return nil, "", refuse("rejected", "%v", err)
	case err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate):
		return nil, "", r.remoteError(ctx, name, err)
	}
	newSHA := ref.Hash().String()
	if old != newSHA {
		r.report(RefChange{Tool: "git_push", Op: "push", Ref: full.String(), Old: old, New: newSHA, Remote: name, Forced: a.Force})
	}
	text := name + " " + full.String() + " " + orDefault(shortSHA(old), "(new)") + " -> " + shortSHA(newSHA)
	if a.Force {
		text += " (forced)"
	}
	return map[string]any{"remote": name, "ref": full.String(), "old": old, "new": newSHA, "forced": a.Force}, text, nil
}
