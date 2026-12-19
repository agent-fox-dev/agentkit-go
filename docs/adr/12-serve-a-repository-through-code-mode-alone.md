# ADR 12: Serve a repository through code mode alone

- **Status:** Accepted
- **Date:** 2026-12-19

## Context

`agentkit-tools` ([ADR 09](09-serve-the-tools-from-one-command.md)) served
every built-in tool, `code_search` and `code_mode` side by side, with a shell
that ran any program (`guard.AllowAll`) or none (`guard.Restricted`). The
model could call `execute` directly, read and write `.git` through the file
tools, and had no git of its own beyond what the shell gave it. `codebox`
replaces it: one command that serves a git repository to a model inside a
container someone else runs
([ADR 08](08-leave-sandboxes-to-the-platform-that-runs-them.md)), with the
git tools of `gittools` and with code mode as the only way the model touches
the code.

## Decision

**`code_mode` is the only served tool.** `tools/list`, `codebox tools` and
the tools a `call` may name hold `code_mode` alone. The tools of `tools.For`,
`code_search` and the sixteen git tools are bound into it, in that order, and
reached only as functions of a script. Any other name is `unknown_tool`.
`--tools` and `--read-only` choose what is bound, not what is listed. Scripts
run under `--script-timeout` (default `10m`) and `--script-max-calls`
(default 50).

**The shell is allowlisted, and off by default.** `execute` and
`run_command` are bound only when `--allow` names a program, and every shell
call goes through `guard.Allow` over that list. `git` may not be on it: git
is served by the git tools, which honour the protected branches and the
configured remotes, and `git` through the shell would bypass both. An entry
is `git` when its last path segment is, case ignored and with or without
`.exe`, since a case-insensitive file system or Windows runs `GIT` and
`git.exe` as git. The refusal closes the direct way only: a program that
runs others (`sh`, `env`, `make`) can still run `git`, and an allowed
program can read every file the process can, the token file and `.git`
included. The operator is told both, and allows only what the work needs.
The shell runs with `tools.ReducedEnv`, without any `CODEBOX_` variable.

**`.git` is reached through the git tools alone.** The guard blocks a call
of a file tool or `code_search` whose path has a `.git` segment, case
ignored, as given or as the workspace resolves it. A model that could write
`.git/config` or `.git/hooks` could change what the git tools do.

**The guard is the runner's.** It is registered once, as the runner's
`Guard`, so it sees the nested calls a script makes as well as the top-level
call; there is no path to a tool that skips it.

**Every flag has a `CODEBOX_` variable.** A container image configures the
command through its environment; the command line wins, and a variable set to
the empty string counts as given.

**What the git tools would leave unsaid is said on stderr, last.** A served
directory that is not a repository, a commit author that falls back to
`codebox <codebox@localhost>`, and the branch protected when no remote
default branch is known are each one line, written after the last refusal
could happen, so a refusal stays the only line of a run that refuses. The
spec decides "not a repository" by whether `.git` exists and "a remote
default branch is known" by whether the first remote's HEAD file exists;
codebox decides both as the git tools do instead: a directory is a
repository when the git tools opened one (asked with `git_status` under a
context already done, which answers `not_a_repository` or `aborted` without
reading the repository), and the remote default branch is known when that
file names a branch of the remote. An empty or broken `.git`, or a remote
HEAD that is detached, would otherwise get a line that is false or none.

## Consequences

- A harness or relay sees one tool, and a model does its work in scripts:
  one call can search, read, edit and commit.
- The `--guard` flag is gone, and an operator who wants a shell names its
  programs. A script that calls `execute` without `--allow` fails, since the
  function is not declared.
- `AGENTKIT_INDEX_DIR` is no longer read; `CODEBOX_INDEX_DIR` replaces it.
- `cmd/agentkit-tools` is gone. It was never tagged, so no released module
  disappears.
- ADR 09's decisions on the listing order and on signals still describe
  `codebox`: `tools` lists in serving order, though it now lists one tool,
  and `mcp` waits at most 5 seconds after a signal.
