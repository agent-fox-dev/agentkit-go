package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/agent-fox-dev/agentkit-go/core"
	"github.com/agent-fox-dev/agentkit-go/gittools"
	"github.com/agent-fox-dev/agentkit-go/tools"
)

// The identity commits carry when --author-name or --author-email is empty,
// each on its own; gittools uses the same.
const (
	fallbackAuthorName  = "codebox"
	fallbackAuthorEmail = "codebox@localhost"
)

// lateIndex is the code_search index as the git tools see it. The git tools
// are built among the start-up checks, before the index exists, so they are
// given this, which forwards to the index once it is built and set, and does
// nothing before: Symbols answers that it cannot, Tools is empty. Closing it
// closes nothing; the index is closed by the command that built it.
type lateIndex struct {
	mu  sync.RWMutex
	idx tools.Index
}

// set makes the index the one lateIndex forwards to.
func (l *lateIndex) set(idx tools.Index) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.idx = idx
}

func (l *lateIndex) get() tools.Index {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.idx
}

func (l *lateIndex) Symbols(ctx context.Context, q tools.SymbolQuery) (tools.SymbolAnswer, bool, error) {
	if idx := l.get(); idx != nil {
		return idx.Symbols(ctx, q)
	}
	return tools.SymbolAnswer{}, false, nil
}

func (l *lateIndex) Tools() []core.Tool {
	if idx := l.get(); idx != nil {
		return idx.Tools()
	}
	return nil
}

func (l *lateIndex) Invalidate(rel string) {
	if idx := l.get(); idx != nil {
		idx.Invalidate(rel)
	}
}

func (l *lateIndex) Close() error { return nil }

// openGit builds the git tools over the served directory as the flags ask,
// reporting every ref change they make to onRefChange: a list flag that is
// absent is nil, so gittools takes its default. A remote
// gittools cannot serve is a refusal, naming the remote and not its URL; any
// other error is a failure.
func (s settings) openGit(index tools.Index, onRefChange func(gittools.RefChange)) (*gittools.Repo, error) {
	repo, err := gittools.New(s.dir, gittools.Options{
		OnRefChange: onRefChange,
		Remotes:     s.remotes,
		Protect:     s.protect,
		Token:       s.token,
		CABundle:    s.caBundle,
		AuthorName:  s.authorName,
		AuthorEmail: s.authorEmail,
		Index:       index,
	})
	switch {
	case errors.Is(err, gittools.ErrUnknownRemote), errors.Is(err, gittools.ErrUnsupportedRemote):
		return nil, &refusal{fmt.Sprintf("codebox %s: %v", s.mode, err)}
	case err != nil:
		return nil, fmt.Errorf("codebox: the git tools: %v", err)
	}
	return repo, nil
}

// gitNotices writes, once each and in this order, what an operator would
// otherwise have to guess: that the served directory is not a repository the
// git tools opened, the author commits carry when the flags do not both name
// it, and, when --protect is absent and no remote HEAD named the protected
// branch, which branch is protected instead. A directory that is not a
// repository gets no protection line. Whether the branch came from a remote
// HEAD is whether the first allowed remote's HEAD ref, a file git never
// packs, names a branch of that remote, as gittools reads it.
func (s settings) gitNotices(repo *gittools.Repo, stderr io.Writer) {
	isRepo := opened(repo)
	if !isRepo {
		fmt.Fprintf(stderr, "codebox: %s is not a git repository; the git tools answer not_a_repository\n", resolvedDir(s.dir))
	}
	if s.authorName == "" || s.authorEmail == "" {
		name, email := s.authorName, s.authorEmail
		if name == "" {
			name = fallbackAuthorName
		}
		if email == "" {
			email = fallbackAuthorEmail
		}
		fmt.Fprintf(stderr, "codebox: commits use the author %s <%s>; set --author-name and --author-email to choose it\n", name, email)
	}
	if !isRepo || s.protect != nil {
		return
	}
	if remotes := repo.Remotes(); len(remotes) > 0 {
		b, err := os.ReadFile(filepath.Join(s.dir, ".git", "refs", "remotes", remotes[0], "HEAD"))
		if err == nil && strings.HasPrefix(strings.TrimSpace(string(b)), "ref: refs/remotes/"+remotes[0]+"/") {
			return
		}
	}
	if p := repo.Protected(); len(p) > 0 {
		fmt.Fprintf(stderr, "codebox: no remote default branch is known; protecting the branch checked out at start-up, %s\n", p[0])
	} else {
		fmt.Fprintln(stderr, "codebox: no remote default branch is known and HEAD is detached; no branch is protected")
	}
}

// opened reports whether the git tools opened a repository. It asks
// git_status with a context that is already done: the git tools answer
// not_a_repository before they look at the context, and otherwise answer
// aborted without reading the repository.
func opened(repo *gittools.Repo) bool {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, t := range repo.Tools() {
		if t.Name == "git_status" {
			return t.Execute(ctx, json.RawMessage(`{}`)).Error != "not_a_repository"
		}
	}
	return false
}

// resolvedDir is dir made absolute with its symbolic links resolved, or as
// far as that goes.
func resolvedDir(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return dir
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		return r
	}
	return abs
}
