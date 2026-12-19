package gittools

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/agent-fox-dev/agentkit-go/core"
	"github.com/agent-fox-dev/agentkit-go/schema"
)

// A handler runs one call of a tool on an open repository, under the Repo's
// lock. It answers the Data and the Text of a success, or the error that
// errorResult turns into the refusal.
type handler func(ctx context.Context, in json.RawMessage) (map[string]any, string, error)

// Tools returns the git tools: the five that read, then, unless
// Options.ReadOnly, the eight that write locally and the three that talk to a
// remote. Each is a builtin, sequential tool.
func (r *Repo) Tools() []core.Tool {
	ts := []core.Tool{
		r.tool("git_status", statusDescription, statusInput(), statusOutput(), r.status),
		r.tool("git_diff", diffDescription, diffInput(), diffOutput(), r.diff),
		r.tool("git_log", logDescription, logInput(), logOutput(), r.log),
		r.tool("git_show", showDescription, showInput(), showOutput(), r.show),
		r.tool("git_blame", blameDescription, blameInput(), blameOutput(), r.blame),
	}
	if r.opts.ReadOnly {
		return ts
	}
	return append(ts,
		r.tool("git_add", addDescription, addInput(), addOutput(), r.add),
		r.tool("git_restore", restoreDescription, restoreInput(), restoreOutput(), r.restore),
		r.tool("git_commit", commitDescription, commitInput(), commitOutput(), r.commit),
		r.tool("git_branch", branchDescription, branchInput(), branchOutput(), r.branch),
		r.tool("git_checkout", checkoutDescription, checkoutInput(), checkoutOutput(), r.checkout),
		r.tool("git_merge", mergeDescription, mergeInput(), mergeOutput(), r.merge),
		r.tool("git_reset", resetDescription, resetInput(), resetOutput(), r.reset),
		r.tool("git_tag", tagDescription, tagInput(), tagOutput(), r.tag),
		r.tool("git_fetch", fetchDescription, fetchInput(), fetchOutput(), r.fetch),
		r.tool("git_pull", pullDescription, pullInput(), pullOutput(), r.pull),
		r.tool("git_push", pushDescription, pushInput(), pushOutput(), r.push),
	)
}

// tool is the definition of one git tool whose calls h runs.
func (r *Repo) tool(name, description string, in, out *schema.Schema, h handler) core.Tool {
	return core.Tool{
		Name:          name,
		Description:   description,
		InputSchema:   in,
		OutputSchema:  out,
		Builtin:       true,
		ExecutionMode: core.Sequential,
		Execute: func(ctx context.Context, input json.RawMessage) core.ToolResult {
			r.mu.Lock()
			defer r.mu.Unlock()
			if r.git == nil {
				return core.ErrResult("not_a_repository", fmt.Sprintf("%s is not the root of a git repository", r.dir))
			}
			if ctx.Err() != nil {
				return core.AbortedResult()
			}
			data, text, err := h(ctx, input)
			res := core.OKResult(data)
			if err != nil {
				res = errorResult(err)
			}
			res.Text = text
			// A refusal or an error never carries the token or an allowed
			// remote's URL. Text is the repository's own content (a file, a
			// diff, a message) or names the tools chose, and is left as it is.
			res.Detail = r.scrub(res.Detail)
			return res
		},
	}
}

// decode parses a call's input into an A; an empty input is {}.
func decode[A any](in json.RawMessage) (A, error) {
	var a A
	if len(in) == 0 {
		return a, nil
	}
	if err := json.Unmarshal(in, &a); err != nil {
		return a, refuse("invalid_arguments", "%v", err)
	}
	return a, nil
}

const (
	statusDescription = `Show the working tree's status: the current branch (or a detached HEAD), HEAD's SHA, and each changed path with git's two porcelain codes, staged then unstaged (M modified, A added, D deleted, R renamed, ? untracked). Ignored paths are left out.`
	diffDescription   = `Show a unified diff (3 lines of context) between two sides, each "worktree", "index" or a ref (branch, tag, SHA, or an expression such as HEAD~1). from defaults to HEAD and to to the worktree, so no arguments shows the uncommitted changes. Untracked files are not part of the worktree side. A diff larger than the output limit keeps whole file patches and says where it was truncated.`
	logDescription    = `List the commits reachable from ref (default HEAD), newest first by commit time, optionally only those touching path, at most max_count (default 20, at most 500).`
	showDescription   = `Show one commit (default HEAD): its author, date, message, parents and patch. With path, show that file's content at the ref instead.`
	blameDescription  = `Show, for each line of path at ref (default HEAD), the commit that last changed it, with its author and date. start and end (1-based, inclusive) limit the lines.`

	addDescription      = `Stage the changes of paths (a deleted path stages its deletion), or of every changed and untracked path that is not ignored when all is true.`
	restoreDescription  = `Restore paths: with staged true, unstage them (the index takes HEAD's version and the working tree keeps its content); otherwise discard their working-tree changes (the file takes the index's version).`
	commitDescription   = `Commit the staged changes on the current branch with message. The author and committer are the operator's, never chosen by the caller. A protected branch cannot be committed to.`
	branchDescription   = `List the local branches (action list, the default), create name at from (default HEAD) without switching to it (action create), or delete name (action delete). The current branch and a protected branch cannot be deleted.`
	checkoutDescription = `Switch to the local branch target, or detach HEAD at the commit target names (a SHA or a tag). Refused while any tracked file has a staged or unstaged change, or while an untracked file sits where target has a file; other untracked files do not count.`
	mergeDescription    = `Fast-forward the current branch to ref. Only a fast-forward is done: a ref that has diverged is refused, and one HEAD already contains changes nothing.`
	resetDescription    = `Move the current branch (or a detached HEAD) to ref (default HEAD): mode soft keeps the index and the working tree, mixed (the default) resets the index, hard resets the index and the working tree.`
	tagDescription      = `List the tags (action list, the default), create name at ref (default HEAD) (action create; annotated with message when one is given, lightweight otherwise), or delete name (action delete).`
	fetchDescription    = `Fetch every branch of remote (default the first allowed remote) into its remote-tracking refs, without tags. Only the remotes the operator allowed can be named, never a URL.`
	pullDescription     = `Fetch the current branch's upstream and fast-forward the branch to it. A diverged upstream is refused and changes nothing local.`
	pushDescription     = `Push the local branch or tag ref (default the current branch) to the same name on remote (default the first allowed remote); force true forces the update. A protected branch cannot be pushed to.`
)

func statusInput() *schema.Schema { return schema.Object() }

func statusOutput() *schema.Schema {
	return schema.Object(
		schema.Prop("branch", schema.String("The current branch; empty when HEAD is detached.")),
		schema.Prop("head", schema.String("HEAD's SHA.")),
		schema.Prop("detached", schema.Bool()),
		schema.Prop("files", schema.Array(schema.Object(
			schema.Prop("path", schema.String()),
			schema.Prop("staged", schema.String("The index's code.")),
			schema.Prop("worktree", schema.String("The working tree's code.")),
		))),
	)
}

func diffInput() *schema.Schema {
	return schema.Object(
		schema.Opt("from", schema.String(`"worktree", "index" or a ref; default HEAD.`)),
		schema.Opt("to", schema.String(`"worktree", "index" or a ref; default worktree.`)),
	)
}

// filePatches is the list of per-file patches git_diff and git_show return.
func filePatches() *schema.Schema {
	return schema.Array(schema.Object(
		schema.Prop("path", schema.String()),
		schema.Prop("old_path", schema.String("The old path of a rename; empty otherwise.")),
		schema.Prop("status", schema.Enum("", "A", "M", "D", "R")),
		schema.Prop("patch", schema.String("The unified diff; empty for a file past the truncation.")),
	))
}

func diffOutput() *schema.Schema {
	return schema.Object(
		schema.Prop("files", filePatches()),
		schema.Prop("truncated", schema.Bool()),
	)
}

func logInput() *schema.Schema {
	return schema.Object(
		schema.Opt("ref", schema.String("Default HEAD.")),
		schema.Opt("path", schema.String("Only commits that touch this path.")),
		schema.Opt("max_count", schema.Int("Default 20, at most 500.")),
	)
}

func logOutput() *schema.Schema {
	return schema.Object(
		schema.Prop("commits", schema.Array(schema.Object(
			schema.Prop("sha", schema.String()),
			schema.Prop("author", schema.String()),
			schema.Prop("email", schema.String()),
			schema.Prop("date", schema.String("RFC 3339.")),
			schema.Prop("subject", schema.String()),
		))),
		schema.Prop("truncated", schema.Bool("More commits matched than were listed.")),
	)
}

func showInput() *schema.Schema {
	return schema.Object(
		schema.Opt("ref", schema.String("Default HEAD.")),
		schema.Opt("path", schema.String("Show this file's content at ref instead of the commit.")),
	)
}

func showOutput() *schema.Schema {
	return schema.Object(
		schema.Opt("sha", schema.String()),
		schema.Opt("author", schema.String()),
		schema.Opt("email", schema.String()),
		schema.Opt("date", schema.String("RFC 3339.")),
		schema.Opt("message", schema.String()),
		schema.Opt("parents", schema.Array(schema.String())),
		schema.Opt("files", filePatches()),
		schema.Opt("truncated", schema.Bool()),
		schema.Opt("ref", schema.String("With path: the ref shown.")),
		schema.Opt("path", schema.String("With path: the file shown.")),
		schema.Opt("content", schema.String("With path: the file's content.")),
	)
}

func blameInput() *schema.Schema {
	return schema.Object(
		schema.Prop("path", schema.String()),
		schema.Opt("ref", schema.String("Default HEAD.")),
		schema.Opt("start", schema.Int("The first line, 1-based.")),
		schema.Opt("end", schema.Int("The last line, inclusive.")),
	)
}

func blameOutput() *schema.Schema {
	return schema.Object(
		schema.Prop("path", schema.String()),
		schema.Prop("ref", schema.String()),
		schema.Prop("lines", schema.Array(schema.Object(
			schema.Prop("line", schema.Int()),
			schema.Prop("sha", schema.String()),
			schema.Prop("author", schema.String()),
			schema.Prop("date", schema.String("RFC 3339.")),
			schema.Prop("text", schema.String()),
		))),
	)
}

func addInput() *schema.Schema {
	return schema.Object(
		schema.Opt("paths", schema.Array(schema.String())),
		schema.Opt("all", schema.Bool("Stage every change that is not ignored.")),
	)
}

func addOutput() *schema.Schema {
	return schema.Object(schema.Prop("staged", schema.Array(schema.String())))
}

func restoreInput() *schema.Schema {
	return schema.Object(
		schema.Prop("paths", schema.Array(schema.String())),
		schema.Opt("staged", schema.Bool("Unstage instead of discarding working-tree changes.")),
	)
}

func restoreOutput() *schema.Schema {
	return schema.Object(schema.Prop("restored", schema.Array(schema.String())))
}

func commitInput() *schema.Schema {
	return schema.Object(schema.Prop("message", schema.String()))
}

func commitOutput() *schema.Schema {
	return schema.Object(
		schema.Prop("sha", schema.String()),
		schema.Prop("branch", schema.String("Empty when HEAD is detached.")),
		schema.Prop("parents", schema.Array(schema.String())),
	)
}

func branchInput() *schema.Schema {
	return schema.Object(
		schema.Opt("action", schema.Enum("Default list.", "list", "create", "delete")),
		schema.Opt("name", schema.String()),
		schema.Opt("from", schema.String("Where create starts the branch; default HEAD.")),
	)
}

func branchOutput() *schema.Schema {
	return schema.Object(
		schema.Opt("branches", schema.Array(schema.Object(
			schema.Prop("name", schema.String()),
			schema.Prop("head", schema.String()),
			schema.Prop("current", schema.Bool()),
		))),
		schema.Opt("branch", schema.String("The branch created or deleted.")),
		schema.Opt("head", schema.String("The SHA it points, or pointed, at.")),
	)
}

func checkoutInput() *schema.Schema {
	return schema.Object(schema.Prop("target", schema.String("A local branch, or a commit to detach HEAD at.")))
}

func checkoutOutput() *schema.Schema {
	return schema.Object(
		schema.Prop("branch", schema.String("Empty when HEAD is detached.")),
		schema.Prop("head", schema.String()),
		schema.Prop("detached", schema.Bool()),
	)
}

func mergeInput() *schema.Schema {
	return schema.Object(schema.Prop("ref", schema.String()))
}

func mergeOutput() *schema.Schema {
	return schema.Object(
		schema.Prop("branch", schema.String()),
		schema.Prop("old", schema.String()),
		schema.Prop("new", schema.String()),
		schema.Prop("fast_forward", schema.Bool("False when the branch was up to date.")),
	)
}

func resetInput() *schema.Schema {
	return schema.Object(
		schema.Opt("ref", schema.String("Default HEAD.")),
		schema.Opt("mode", schema.Enum("Default mixed.", "soft", "mixed", "hard")),
	)
}

func resetOutput() *schema.Schema {
	return schema.Object(
		schema.Prop("branch", schema.String("Empty when HEAD is detached.")),
		schema.Prop("old", schema.String()),
		schema.Prop("new", schema.String()),
		schema.Prop("mode", schema.String()),
	)
}

func tagInput() *schema.Schema {
	return schema.Object(
		schema.Opt("action", schema.Enum("Default list.", "list", "create", "delete")),
		schema.Opt("name", schema.String()),
		schema.Opt("ref", schema.String("Where create puts the tag; default HEAD.")),
		schema.Opt("message", schema.String("Makes create an annotated tag.")),
	)
}

func tagOutput() *schema.Schema {
	return schema.Object(
		schema.Opt("tags", schema.Array(schema.Object(
			schema.Prop("name", schema.String()),
			schema.Prop("target", schema.String("The commit the tag points at.")),
			schema.Prop("annotated", schema.Bool()),
		))),
		schema.Opt("tag", schema.String("The tag created or deleted.")),
		schema.Opt("target", schema.String("The commit it points, or pointed, at.")),
	)
}

func fetchInput() *schema.Schema {
	return schema.Object(schema.Opt("remote", schema.String("An allowed remote's name; default the first.")))
}

func fetchOutput() *schema.Schema {
	return schema.Object(
		schema.Prop("remote", schema.String()),
		schema.Prop("updated", schema.Array(schema.Object(
			schema.Prop("ref", schema.String()),
			schema.Prop("old", schema.String("Empty for a new ref.")),
			schema.Prop("new", schema.String()),
		))),
	)
}

func pullInput() *schema.Schema { return schema.Object() }

func pullOutput() *schema.Schema {
	return schema.Object(
		schema.Prop("branch", schema.String()),
		schema.Prop("old", schema.String()),
		schema.Prop("new", schema.String()),
	)
}

func pushInput() *schema.Schema {
	return schema.Object(
		schema.Opt("remote", schema.String("An allowed remote's name; default the first.")),
		schema.Opt("ref", schema.String("A local branch or tag; default the current branch.")),
		schema.Opt("force", schema.Bool()),
	)
}

func pushOutput() *schema.Schema {
	return schema.Object(
		schema.Prop("remote", schema.String()),
		schema.Prop("ref", schema.String("The full ref pushed.")),
		schema.Prop("old", schema.String("The remote's SHA before the push; empty when it lacked the ref.")),
		schema.Prop("new", schema.String()),
		schema.Prop("forced", schema.Bool()),
	)
}
