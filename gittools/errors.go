package gittools

import (
	"errors"
	"fmt"

	"github.com/agent-fox-dev/agentkit-go/core"
)

// ErrUnknownRemote is returned by New when Options.Remotes names a remote the
// repository does not have.
var ErrUnknownRemote = errors.New("gittools: unknown remote")

// ErrUnsupportedRemote is returned by New when an allowed remote's URL does
// not use https://, the only scheme the tools speak.
var ErrUnsupportedRemote = errors.New("gittools: remote does not use https://")

// A toolError is a refusal with the code a script reads. The tools check them
// in a fixed order, so the first that applies is the one answered:
// not_a_repository; then the arguments (unknown_ref, unknown_remote,
// not_found); then protected_branch; then the repository's state
// (dirty_worktree, current_branch, nothing_to_commit, branch_exists,
// tag_exists, not_fast_forward).
type toolError struct {
	code   string
	detail string
}

func (e *toolError) Error() string { return e.code + ": " + e.detail }

// refuse is the refusal code with a detail formatted from format and args.
func refuse(code, format string, args ...any) error {
	return &toolError{code: code, detail: fmt.Sprintf(format, args...)}
}

// errorResult is the result a tool answers for err: its own code for a
// refusal, git_error with go-git's message for anything else.
func errorResult(err error) core.ToolResult {
	var te *toolError
	if errors.As(err, &te) {
		return core.ErrResult(te.code, te.detail)
	}
	return core.ErrResult("git_error", err.Error())
}
