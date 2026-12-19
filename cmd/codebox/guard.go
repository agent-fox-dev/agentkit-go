package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/agent-fox-dev/agentkit-go/core"
	"github.com/agent-fox-dev/agentkit-go/guard"
	"github.com/agent-fox-dev/agentkit-go/workspace"
)

// pathTools are the tools whose path argument may not reach into .git: the
// repository's metadata is reached through the git tools alone.
var pathTools = map[string]bool{
	"read_file": true, "write_file": true, "edit_file": true, "list_files": true, "find_files": true,
	"search_files": true, "file_outline": true, "find_symbol": true, "find_references": true, "code_search": true,
}

// isShell reports whether name is one of the shell tools.
func isShell(name string) bool { return name == "execute" || name == "run_command" }

// newGuard is the guard the runner runs on every call, a call a script makes
// included. A shell call goes to guard.Allow over the allowlist, which blocks
// a program not on it. A call of a path tool whose path has a segment .git,
// ignoring case, as given or as the workspace resolves it (symbolic links
// followed), is blocked. Every other call is allowed. A path the workspace
// cannot resolve is checked as given only, so the tool answers with its own
// error.
func newGuard(ws *workspace.Workspace, allow []string) core.BeforeToolCall {
	shell := guard.Allow(allow...)
	return func(ctx context.Context, in core.BeforeToolCallContext) core.BeforeToolCallDecision {
		switch {
		case isShell(in.ToolName):
			return shell(ctx, in)
		case pathTools[in.ToolName]:
			if p, ok := in.Arguments["path"].(string); ok && insideGit(ws, p) {
				return core.BeforeToolCallDecision{Block: true, Reason: fmt.Sprintf("codebox: %s is inside .git; use the git tools", p)}
			}
		}
		return core.BeforeToolCallDecision{}
	}
}

// insideGit reports whether p, as given or resolved in ws relative to its
// root, has a segment equal to .git ignoring case.
func insideGit(ws *workspace.Workspace, p string) bool {
	if hasGitSegment(p) {
		return true
	}
	abs, err := ws.Resolve(p)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(ws.Root(), abs)
	return err == nil && hasGitSegment(rel)
}

// hasGitSegment reports whether a segment of p is .git, ignoring case. Both
// separators split it, so a Windows path and a model's slashes read alike.
func hasGitSegment(p string) bool {
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if strings.EqualFold(seg, ".git") {
			return true
		}
	}
	return false
}
