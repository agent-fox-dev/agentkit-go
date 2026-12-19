---
spec_id: "38"
spec_name: "codebox_service"
title: "Serve a git repository to a model through code mode alone, from a container"
status: "active"
created_at: "2026-12-18T22:48:23Z"
intent_hash: "b948216798dbcdd4fd59cc87848967d200262c30723b24ad5fc446f027aa6a5e"
contract_hash:
  requirements.json: "a163235ae6a3bb8febc4c3d5281b91f54af5e50e67f828f3b787154e99d93a13"
  tasks.json: "1e152a6e28d17237c07849fdc260487fed135d037043fe471f930f677108fe35"
schema_version: 3
source: "docs/prd/18-serve-a-git-repository-from-a-container.prd.json"
---

# Serve a git repository to a model through code mode alone, from a container

## Intent

A model works on a git repository through one door only: an MCP server,
`codebox`, that runs in a container with the repository mounted or cloned
into it, and offers the model a single tool, code mode, through which every
other action happens: reading, searching, navigating, editing, running
allowlisted commands and using git, commits and pushes included. The
platform that runs the container owns its isolation, its network and its
credentials; codebox owns what the model can do inside it, and keeps a record
of every call and every change to a ref.

## Goals

- **One tool.** An MCP client connected to `codebox`, over stdio or HTTP, lists exactly one tool, `code_mode`, and a script it runs can read, list, find, search, outline, find symbols and references, edit files, run allowlisted commands and use git.
- **Git through code mode.** A script can inspect the repository (status, diff, log, show, blame), stage and commit, create, switch and delete branches, merge fast-forward, fetch and push to the remotes the operator configured, and a commit or push to a protected branch is refused with an error the script can read.
- **Local use.** Claude Code on a developer's machine starts `podman run -i ... codebox mcp` as a stdio MCP server against a mounted checkout, rootless, with no other AgentKit code.
- **Remote use.** `codebox serve` serves one MCP session at a time over Streamable HTTP; a second concurrent session is refused with HTTP 409, and a new one is accepted after the first ends.
- **OpenShift.** The published image runs unchanged on OpenShift under the `restricted-v2` SCC with an arbitrary UID and GID 0, serving a checkout on a volume or one it cloned at start.
- **Published image.** Each `cmd/codebox/vX.Y.Z` tag publishes a multi-arch (linux/amd64, linux/arm64) image to `ghcr.io/agent-fox-dev/codebox`, and a project derives its toolchain image from it.
- **Audit.** Every tool call, every call made inside a script, and every ref change (old and new SHA) writes one JSON line to stderr, never carrying file contents, arguments' file text or the credential.
- **One command.** `agentkit-tools` is gone: its `mcp`, `call` and `tools` modes live on in `codebox`, `examples/toolserver` and the docs use `codebox`, and `make check` passes.

## Non-goals

- **Rebase and friends.** Rebase, cherry-pick, three-way merge, stash, submodules, LFS, worktrees and signing commits. go-git does not do them; a later PRD may.
- **Hooks.** Running the repository's git hooks, ever.
- **TLS and manifests.** Terminating TLS, and shipping OpenShift or Kubernetes manifests, Routes, Services or Helm charts. The platform's ingress terminates TLS and the operator writes the manifests.
- **OAuth.** The MCP authorization flow (OAuth). HTTP clients authenticate with a static bearer token or not at all.
- **Concurrent sessions.** More than one concurrent session per container, and a worktree per session. The platform runs one container per task.
- **Credential versus the shell.** Hiding the mounted git credential, or the repository's `.git` directory, from an allowlisted program: a program the operator allows can read what the process can read. The docs say so.
- **A model loop.** Calling a model. codebox serves tools; it never calls one.
- **Other runtimes as targets.** Docker, plain Kubernetes and Windows as tested targets. They may work; only OpenShift `restricted-v2` and rootless Podman are tested.
- **Toolchain images.** Publishing per-language images (Go, Python, Node). Projects derive their own from the base image.
- **Parley's side.** Changing Parley, which calls `agentkit-tools call` today, to start `codebox` instead. It is Parley's change, in its own repository.
- **Sandboxes.** Creating, isolating or destroying containers. As ADR 08 decided, the platform that runs the container owns it; codebox is the hands inside it.

- **git_tools and codebox_command (PRD 18, parts 1 and 2).** The git tools, the code-mode-only surface, the guarded shell and the removal of `agentkit-tools`: packages 36 and 37, which this package builds on.
- **codebox_image (PRD 18, part 4).** The image, OpenShift `restricted-v2`, rootless Podman, the paths codebox must write and the release workflow: its own package, after this one. The flow "A remote harness on OpenShift" is part 4's; this package's path runs the same work against the binary.
- **An idle-timeout flag.** codebox closes an idle HTTP session after the PRD's 30 minutes; the timeout is an `mcpserve` option, not a codebox flag.

## Background

`agentkit-tools` (`cmd/agentkit-tools`, spec 32, ADR 09) already serves AgentKit's tools for one directory: the eleven tools of `tools.For` (`read_file`, `write_file`, `edit_file`, `list_files`, `find_files`, `search_files`, `file_outline`, `find_symbol`, `find_references`, `execute`, `run_command`), `code_search` (zoekt, the `codesearch` module) and `code_mode` (`codemode.New`, a Starlark script over the other tools, with no file system, network, environment, process or clock of its own). It has three modes: `mcp` (one MCP session on stdio), `call` (one tool call read from a file, which the Parley hub uses) and `tools` (the definitions as JSON), and the flags `--dir`, `--guard allow-all|restricted`, `--tools`, `--read-only` and `--index-dir` (spec 33). `code_mode` is served only beside the tools it binds: there is no way to serve it alone over all of them (`cmd/agentkit-tools/toolset.go`, `choose`).

`mcpserve` serves a runner's tools over stdio (`ServeStdio`) and over Streamable HTTP on a loopback port with a generated bearer token (`ServeLoopback`, `mcpserve/loopback.go`), which refuses a wrong token with 401 before reading a body, serves only `/mcp`, and bounds and checks the body with `wire.Guard`. Its `Logger` gets one record per served call; calls made inside a script are not logged on their own.

The shell guard (`guard`) has `guard.Allow(programs...)`, which allows only the named programs, and `tools.ReducedEnv` strips credentials such as `*_TOKEN` from a shell command's environment. The workspace leaves every path with a `.git` segment out of listings and search (`workspace/ignore.go`, `hasGitComponent`), but `read_file` and `write_file` do not refuse one.

There is no git support beyond running `git` through `run_command`, and no module of the repository requires go-git. ADR 08 removed AgentKit's own sandboxes and its `containers/agentkit-sandbox` image; `.github/workflows/build-sandbox-containers.yaml` still builds that missing Containerfile on every push to `main` through the reusable `inc-build.yaml` (multi-arch, `containers/<name>/Containerfile`), so it fails. The tree-sitter grammars behind `file_outline`, `find_symbol` and `find_references` need cgo, so the binary links against a C library.

What is missing for the use this PRD wants: a tool surface of `code_mode` alone, git that works without a shell, an HTTP mode for a client outside the container, a clone at start-up, an audit record of nested calls and ref changes, and an image that runs under OpenShift's `restricted-v2`.

## Requirements

### Inspect the repository

Constraint: the git tools are a public package in a new nested module, as `codesearch` is, so a program that does not import them does not require go-git.

A script calls git tools that read the repository the server serves, through go-git, without a `git` binary. Each returns structured data and a text form the model reads.

- `git_status`: the current branch (or detached HEAD and its SHA), and each changed path with its staged and unstaged state, untracked paths included and ignored ones left out.
- `git_diff`: the changes between two of: the working tree, the index, a commit, a branch; the default is the working tree against HEAD. Per file: path, old path for a rename, status and the unified diff text. A diff larger than the tool output limit is truncated the way the other tools truncate, with a marker that says so.
- `git_log`: commits reachable from a ref (default HEAD), newest first, each with SHA, author, date and subject; filtered by a path and bounded by a count, default 20, at most 500.
- `git_show`: one commit's metadata, message and diff, or a file's content at a commit.
- `git_blame`: for a file at a ref (default HEAD), each line with the SHA, author and date of the commit that last changed it, over a line range when given.

Failures, each a `ToolError` the script reads (`ok` false, a code and a message): a ref that does not resolve is `unknown_ref`, naming it; a path not in the tree is `not_found`; a directory that is not a git repository makes every git tool `not_a_repository`. Nothing on disk changes.

### Change the working tree and local branches

A script stages and commits, and moves between local branches:

- `git_add` stages paths (or every change); `git_restore` unstages paths or discards their working-tree changes.
- `git_commit` commits the index with a message; the author and committer are the operator's (`--author-name`, `--author-email`), never the model's; with neither given they are `codebox <codebox@localhost>`, and stderr says so once at start-up. The result carries the new SHA and the branch. An empty index is `nothing_to_commit`.
- `git_branch` lists, creates (from a ref, default HEAD) and deletes local branches; `git_checkout` switches to a branch or a commit. A checkout that would overwrite uncommitted changes is refused with `dirty_worktree`, naming the paths, and changes nothing.
- `git_merge` merges a ref into the current branch fast-forward only; one that cannot fast-forward is `not_fast_forward` and changes nothing.
- `git_reset` moves the current branch to a ref, `soft`, `mixed` or `hard`.
- `git_tag` lists tags, creates a lightweight or an annotated tag (with the operator's author as tagger) at a ref, default HEAD, and deletes one. Creating a tag that exists is `tag_exists` and changes nothing.

Every write invalidates the `code_search` index, as `write_file` does, so the next search sees it. No hook ever runs. A ref change is audited (req-audit).

### Protected branches

The operator names protected branches with `--protect a,b` (glob patterns, such as `release/*`). With none named, the default branch of the first allowed remote is protected; when it cannot be determined (no remote, no remote HEAD), the branch checked out at start-up is protected and stderr says so once. `--protect ""` protects none.

On a protected branch: `git_commit`, a `git_merge` or `git_reset` that would move it, deleting it, and pushing to it are refused with `protected_branch`, naming the branch and the rule, and change nothing. Checking it out, reading it and creating a branch from it are allowed. The list is fixed at start-up: nothing the model does changes it.

### Fetch and push

A script fetches from and pushes to a remote the operator configured, by its name:

- `git_fetch` updates the remote-tracking refs of one remote; `git_pull` is a fetch and a fast-forward merge of the current branch's upstream.
- `git_push` pushes a local branch or tag to a remote, optionally forced. A forced push to an unprotected branch is allowed; to a protected one it is `protected_branch`. A rejected non-forced push is `rejected`, with the remote's reason.

Remotes: `--remotes origin,upstream` names which of the repository's remotes may be used, default `origin`; their URLs are read once at start-up, and after a clone `origin` is the clone URL. A name that is not allowed is `unknown_remote`; a URL is never accepted in place of a name, and no tool adds or changes a remote. An allowed remote whose URL is not `https://` exits 2 at start-up, naming it. A name in `--remotes` the repository does not have exits 2 too.

Credentials: codebox reads an HTTPS token from the file `--git-token-file` names, sends it as basic auth with the token as the password, and uses it only in its own git code. It is never in a tool's result, the audit log, a shell command's environment or an error message. A remote that rejects the credential is `auth_failed`; a remote that needs one when none is configured is `auth_required`; a remote that cannot be reached is `unreachable`, after at most the call's timeout.

### What the model sees

Every mode serves one tool, `code_mode`, bound to every other tool codebox serves: the tools of `tools.For` (the shell tools only with an allowlist, req-shell), `code_search`, and the git tools. `tools/list` in an MCP session and the output of `codebox tools` list `code_mode` alone; its description declares every bound tool as a Starlark function, as code mode does today. A call to any other tool name, in a session or through `codebox call`, is `unknown_tool`.

`--tools a,b` binds only the named tools into `code_mode`; `--read-only` leaves out `write_file`, `edit_file`, the shell tools and every git tool that writes (req-git-write, req-remotes). A selection that leaves nothing to bind exits 2.

Script limits: `--script-timeout` (default 10 minutes) bounds one script's wall time and `--script-max-calls` (default 50) its tool calls; a script past either ends with code mode's limit error, naming the limit, with the partial output and the calls that completed. Step, concurrency and output limits keep code mode's defaults.

The file tools refuse a path with a `.git` segment, to read or to write, with `blocked_by_policy`, so the model reaches the repository's metadata only through the git tools.

### A guarded shell

The operator allows programs with `--allow go,make` (or the environment, req-command). With an allowlist, `execute` and `run_command` are bound into `code_mode` and every command line is checked by the shell guard against it: a program not on it is `blocked_by_policy`, naming the program. Without one, the shell tools are not bound at all, and the description says nothing of them.

Commands run in the served directory with the environment `tools.ReducedEnv` leaves, and the credential file's path is not in it. A program the operator allows can read any file the process can read, the credential and `.git` included: the docs say so beside `--allow`. An allowlist that names `git` exits 2 at start-up with one line saying git is served by the git tools and may not be allowlisted.

### The codebox command

`codebox` is a new nested module, `cmd/codebox`, released under `cmd/codebox/vX.Y.Z` tags:

```
codebox mcp   [flags]                  one MCP session on stdin and stdout
codebox serve [flags]                  MCP sessions over Streamable HTTP
codebox call  [flags] --request <file> one call to code_mode read from a file
codebox tools [flags]                  the served definitions as JSON
codebox --version
```

`mcp`, `call` and `tools` behave as `agentkit-tools`' modes do today (docs/cli.md): the same request and result shapes, `--timeout`, exit codes (0, 1, 2, 130, 143), signal handling and wire limits, over the code-mode-only surface. Every flag has an environment variable of the same name, upper case with `CODEBOX_` in front (`--allow` is `CODEBOX_ALLOW`); a flag that is given wins.

Start-up refuses with exit 2 and one line naming the cause, before anything is served or cloned: a `--dir` that does not exist or is not a directory (without `--clone-url`); a value that does not parse; a credential file named but unreadable; an index directory inside the served directory. The flags `mcp`, `call` and `tools` keep from `agentkit-tools` are `--dir`, `--tools`, `--read-only`, `--index-dir` (`CODEBOX_INDEX_DIR`; `AGENTKIT_INDEX_DIR` is no longer read), `--request` and `--timeout`; `--guard` is gone, `--allow` replaces it. A served directory that is not a git repository is served, with the git tools answering `not_a_repository` and one line on stderr.

### Clone at start-up

With `--clone-url <url>` and `--ref <branch|tag|sha>` (default: the remote's default branch), codebox clones the full history into `--dir` with the configured credential, checks out the ref, and then serves it; the clone URL is the remote `origin`. The command's stderr says when the clone starts and ends and the SHA checked out.

When `--dir` already holds a repository whose `origin` URL is the clone URL (a pod restarted on its volume), codebox serves it as it is, without cloning or checking out `--ref`, and stderr says so. Any other non-empty `--dir` exits 2 and is left as it was. A clone URL that is not `https://` exits 2.

Failures exit 1 with one line and serve nothing: a URL that cannot be reached, a credential that is refused, a ref that does not exist. A clone that fails leaves `--dir` empty.

### Serve over HTTP

`codebox serve --listen <host:port>` serves MCP over Streamable HTTP at `/mcp` until SIGINT or SIGTERM, and stops within 5 seconds of one, exit 130 or 143.

- Listen: `--listen` defaults to `:8080`.
- Token: with `--token-file`, else `CODEBOX_TOKEN`, every request must carry `Authorization: Bearer <token>`, compared in constant time, or it gets 401 before its body is read. Without a token codebox serves unauthenticated and says so on stderr at start-up, in one line.
- One session: while a session is open, a request to open another gets 409 with a one-line text body; requests of the open session are served. When the session ends (the client deletes it, or no request arrives for 30 minutes) the next one is accepted, and the process keeps running.
- Limits: a request body over 16 MiB gets 413, one that breaks the wire rules 400, a path other than `/mcp` 404, as `ServeLoopback` does today.
- A listen address that is in use or not allowed exits 1 with one line naming it.

`mcpserve` offers the same serving to any embedder, beside `ServeLoopback`: an address to listen on, an optional token, one session at a time and the idle timeout, with the behaviour above.

### Audit record

codebox writes one JSON object per line to stderr for: start-up (version, served directory, surface, allowlist, protected branches, remotes by name), each session opened and closed, each `code_mode` call, each tool call made inside a script, each refused HTTP request, and each ref change.

A call record carries the time, the session, the tool, the duration, `ok`, and the error code when it failed. A ref-change record carries the ref, the old and the new SHA, the operation (commit, branch create or delete, tag create or delete, checkout, merge, reset, push with its remote and whether forced) and the call it came from. No record carries file contents, a script's text, a tool's arguments or result, a header, the token or the credential.

### The container image

Constraint: the image is based on Red Hat UBI 10 minimal.

`containers/codebox/Containerfile` builds an image that holds the `codebox` binary and the C library it needs, with `codebox` as its entrypoint, the served directory `/repo`, the index directory `/var/lib/codebox/index` (outside `/repo`), and nothing else the binary does not need.

A project's toolchain image derives from it (`FROM ghcr.io/agent-fox-dev/codebox:<version>` and add its tools), with `microdnf`, or copies the binary into its own glibc-based image; the docs show both.

### Run under OpenShift and rootless Podman

Constraint: the image runs under OpenShift's `restricted-v2` SCC: an arbitrary UID, GID 0, no capabilities, no privilege escalation, and no passwd entry or HOME the image chose. Every path codebox writes (the index, temporary files, a clone) is writable by group 0, and codebox needs no writable HOME and reads no global or system git configuration.

Constraint: it runs under rootless Podman with the developer's checkout mounted (`--userns=keep-id`), and files codebox writes in the checkout belong to the developer.

A path codebox must write and cannot exits 1 at start-up with one line naming it.

### Publish the image

A workflow under `.github/workflows` builds the image for linux/amd64 and linux/arm64 through the reusable `inc-build.yaml` and publishes it to `ghcr.io/agent-fox-dev/codebox`, tagged with the version, on each `cmd/codebox/vX.Y.Z` tag. It replaces `build-sandbox-containers.yaml`, which is deleted. `docs/releasing.md` says how a release publishes the image.

### Remove agentkit-tools

`cmd/agentkit-tools` is deleted in the same change that adds `codebox`: the module, its `MODULES` entry in the `Makefile`, and its tags stay as the record. `examples/toolserver` starts `codebox` instead; `docs/cli.md`, `docs/configuration.md`, `docs/guide.md`, `docs/architecture.md`, `docs/development.md`, `docs/releasing.md`, `docs/codesearch.md`, `docs/DEPS.md`, `README.md` and `examples/README.md` name `codebox`. A new ADR records codebox and supersedes ADR 09; `docs/releasing.md` names the last `cmd/agentkit-tools` tag.

### Flow: Claude Code on a developer's machine

The developer adds codebox to Claude Code's MCP config as `podman run -i --rm --userns=keep-id -v $PWD:/repo:Z -e CODEBOX_AUTHOR_NAME=... -e CODEBOX_AUTHOR_EMAIL=... ghcr.io/agent-fox-dev/codebox mcp --dir /repo`, and starts Claude Code with its built-in file and shell tools turned off. Claude Code lists the tools and sees `code_mode` alone. The model runs a script that searches with `code_search`, reads two files, edits one with `edit_file`, and calls `git_diff`, `git_add` and `git_commit` on a feature branch. The commit is in the developer's checkout, owned by the developer, with the operator's author; stderr holds a record per call and one ref-change record for the commit.

### Flow: A remote harness on OpenShift

The operator runs the image in an OpenShift pod under `restricted-v2` with a git credential mounted from a Secret and the token in `CODEBOX_TOKEN`: `codebox serve --listen :8080 --clone-url <url> --ref main --dir /repo --allow go,make --protect main`. codebox clones `main`, logs the SHA and listens. A harness opens a session over HTTP with the token; a second harness gets 409. The model runs a script that creates the branch `fix/x`, edits a file, runs `go test ./...` through `run_command`, commits and pushes `fix/x` to `origin`. A script that commits on `main` gets `protected_branch`. The pod's log holds the call records and the ref changes of the commit and the push.

## Design Decisions

1. **Does codebox sit beside agentkit-tools or replace it?** It replaces it. `codebox` keeps `mcp`, `call` and `tools` and adds `serve`; `agentkit-tools` is deleted in the same change, as the sandbox was. Why: One command to document, release and run; the interview chose a clean cut over a deprecation release.
2. **What does tools/list show the model?** `code_mode` only; every other tool is reachable only from inside a script. Why: One door is what "the only way the model touches the code" means at the tool surface.
3. **Can the model change the repository?** Yes: it edits files and uses git, commits, branches and pushes included. Why: The service is for agents that do the work, not only read it.
4. **How is git implemented?** go-git, with no `git` binary; what go-git cannot do (rebase, cherry-pick, three-way merge) is left out of this PRD. Why: Pure Go, no binary in the image, no hooks; the missing verbs were the price, accepted in the interview.
5. **Where do the git tools live?** In a public library package, importable by any embedder and served by codebox. Why: Other embedders of AgentKit want git tools too.
6. **Do the repository's hooks run?** Never. Why: A repository's hooks are code the model could have written.
7. **Which branches are protected?** The operator's list; with none given, the remote default branch; an explicit empty list protects none. Force pushes to unprotected branches are allowed. Why: The default branch is the one a mistake costs most on.
8. **Which remotes can the model use?** Only remotes the operator configured, by name; never a URL the model supplies. Why: A model-supplied URL could exfiltrate the repository or the credential.
9. **Where does the git credential come from?** A file the operator mounts, read only by codebox's own git code, never shown to the model. Why: Fits OpenShift Secrets and local mounts alike.
10. **Is the credential protected from allowlisted programs?** No. An allowlisted program can read it; the docs say so and the operator chooses the allowlist with that in mind. Why: Running the shell as another user is a larger change than this PRD wants; the risk was accepted in the interview.
11. **Whose name is on the model's commits?** The operator's, from `--author-name` and `--author-email` or their environment variables; the model cannot change it. Why: Commits must be attributable to the operator's identity for the agent.
12. **Is there a shell, and how is it limited?** A guarded shell: the operator lists the allowed programs with a flag or the environment; with no list the shell tools are not served. Why: Tests and builds need a shell; an opt-in allowlist keeps the default closed.
13. **How many sessions per container?** One at a time; a second concurrent one is refused with 409, and the process keeps running for the next. Why: One container per task; a restart is not needed to take the next session.
14. **Which transports, and who does TLS?** stdio and Streamable HTTP. The platform's ingress terminates TLS; Routes, Services and manifests are the operator's. Why: Local Claude Code needs stdio, remote harnesses and the API connector need HTTP.
15. **Must HTTP clients authenticate?** A bearer token is optional: with one, every request must carry it; without one, codebox serves unauthenticated and warns once on stderr. Why: A sidecar in the same pod needs no token; the operator decides.
16. **What does codebox record?** One JSON line per call, nested calls included, and one per ref change with its old and new SHA, on stderr; never contents or secrets. Why: An unattended agent with push rights needs a trail an operator can read.
17. **How does the repository get into the container?** Either a checkout already at `--dir`, or a full clone from `--clone-url` and `--ref` into an empty `--dir` at start-up. Why: Podman mounts a checkout; OpenShift pods often start empty.
18. **Which runtimes must work?** OpenShift under `restricted-v2`, and rootless Podman locally. Why: Those are where it will run.
19. **How are images built and published?** A minimal base image that projects derive their toolchain images from, published to GHCR by GitHub Actions on release tags, replacing `build-sandbox-containers.yaml`. Why: One image to maintain; toolchains are per project.
20. **What are the module, tag and image called?** Module `cmd/codebox`, tags `cmd/codebox/vX.Y.Z`, image `ghcr.io/agent-fox-dev/codebox`. Why: Accepted with the interview summary.
21. **Which git operations does v1 have?** Reads: `git_status`, `git_diff`, `git_log`, `git_show`, `git_blame`. Writes: `git_add`, `git_restore`, `git_commit`, `git_branch` (list, create, delete), `git_checkout`, `git_merge` (fast-forward only), `git_reset`, `git_tag` (list, create lightweight or annotated, delete). Remotes: `git_fetch`, `git_pull` (fast-forward only), `git_push` (branches and tags). No stash and no generic passthrough. Why: The verbs go-git does fully, with tags added for releases.
22. **What if the operator puts `git` on the shell allowlist?** Refused at start-up with exit 2 and one line saying git is served by the git tools and may not be allowlisted. Why: A `git` binary in the shell would bypass protected branches, the remote restriction and the audit, and would run hooks.
23. **May the file tools read or write inside `.git`?** No: every file tool refuses a path with a `.git` segment, to read or to write, with `blocked_by_policy`. The shell can still reach it, documented as for the credential. Why: Writing `.git/config` or `.git/refs` would change remotes or protected branches behind the git tools' back.
24. **How does the operator configure remotes?** `--remotes origin,upstream` names which of the repository's remotes may be used, default `origin`; their URLs are read once at start-up, and after a clone `origin` is the clone URL. Why: The repository already holds the URLs; the operator only chooses which are allowed.
25. **What is protected when the remote default branch cannot be found?** The branch checked out at start-up, said once on stderr. Why: Failing open would leave nothing protected by surprise.
26. **Which credentials can the operator mount?** An HTTPS token file only (`--git-token-file`, basic auth with the token as the password). SSH remotes are not supported in v1: an allowed remote that is not `https://` exits 2 at start-up. Without a token, public HTTPS remotes still fetch and clone. Why: Tokens cover GitHub and OpenShift Secrets; SSH and its host-key handling can come later.
27. **What happens when no commit author is configured?** Commits and annotated tags use the fallback identity `codebox <codebox@localhost>`, and stderr says so once at start-up. Why: Commits work out of the box; an operator who cares sets the author.
28. **Are code mode's limits right when every call goes through a script?** `--script-timeout` (default 10m) and `--script-max-calls` (default 50) set them; the step, concurrency and output limits keep code mode's defaults. Why: With a code-mode-only surface, the script timeout bounds every build, test and push; 30 seconds is too short.
29. **What are serve's defaults?** `--listen :8080`; a session with no request for 30 minutes is closed and frees the slot; the token comes from `--token-file`, else `CODEBOX_TOKEN`. Why: Port 8080 binds without privileges under restricted-v2; without an idle timeout a client that dies holds the slot forever.
30. **Is network HTTP serving a public mcpserve capability or codebox's alone?** A public mcpserve capability: serving on a given address with an optional token, a one-session limit and an idle timeout, beside `ServeLoopback`. Why: An embedder in a container needs the same thing; codebox stays thin.
31. **Which module holds the git tools?** A new nested module, as `codesearch` is, so a program that does not import the git tools does not require go-git. Why: Keeps the root module's dependency graph from growing, as PRD 15 and ADR 10 aimed.
32. **What is the image based on?** Red Hat UBI 10 minimal. Why: glibc for the cgo binary, `microdnf` for derived images, and a base OpenShift clusters already pull and scan.
33. **What does a clone do when `--dir` already holds the same repository?** Serve it without cloning when its `origin` URL is the clone URL; any other non-empty `--dir` exits 2. Why: A restart must not lose the work of the session before it.
34. **Which agentkit-tools flags survive?** `--dir`, `--tools`, `--read-only`, `--index-dir` (env `CODEBOX_INDEX_DIR` only; `AGENTKIT_INDEX_DIR` is dropped), `--request`, `--timeout`. `--guard` goes: `--allow` replaces it. Why: One env prefix; `--guard allow-all` contradicts an allowlisted shell.
35. **Do `call` and `tools` also serve `code_mode` alone?** Yes: the surface is the same in every mode; `codebox tools` lists `code_mode` alone and `codebox call` with another tool name is `unknown_tool`. Why: One rule for every mode; a relay calling `read_file` directly would be a second door.
36. **Full or lite, and one package or several?** Full, in four packages in this order: git-tools, codebox-command, codebox-service, codebox-image. Why: Sixteen areas is far past one package; each part builds and tests on its own.

37. **Which part of PRD 18 is this package?** Part 3, `codebox_service`: the areas "Serve over HTTP", "Clone at start-up" and "Audit record". It depends on packages 36 and 37 (the git tools and the codebox command it extends); spec 23, which built `mcpserve`, is archived. Why: the confirmed split puts it third.
38. **What does `mcpserve` offer an embedder?** `func (s *Server) ServeListen(ctx context.Context, opts ListenOptions) (*Endpoint, error)` beside `ServeLoopback`, with `ListenOptions{Addr string; Token string; IdleTimeout time.Duration; OnSession func(SessionEvent)}` and `SessionEvent{ID string; Open bool}`. `Addr` empty is `:8080`, `IdleTimeout` zero is 30 minutes, `Token` empty serves without authentication, `OnSession` nil is not called. The `Endpoint` it returns has `URL` `http://<the listener's address>/mcp` and `Token` the given one, and stops as `ServeLoopback`'s does. Why: PRD decision 30 asks for a public capability; reusing `Endpoint` keeps `Close` and the client configuration. `Endpoint.ClaudeConfig` and `PiConfig` are unchanged and documented as made for the Endpoint `ServeLoopback` returns; an embedder of `ServeListen` writes its clients' configuration itself, since the address it listens on is not the one a client dials.
39. **In which order does `ServeListen` refuse a request?** The token (401, only when one is set), the path (404), the session slot (409), then the body (413, then 400 for a body `wire.Guard` refuses), each before the SDK sees the request, and each logged as a `request refused` record through the Logger, the 404 included, which `ServeLoopback` answered without a record until now and now records too. Why: the order `ServeLoopback` already has, with the slot before the body so a refused second client costs no read.
40. **How is one session at a time kept?** A request with no `Mcp-Session-Id` header while a session is open or opening is refused with 409 and the body `a session is already open`. Otherwise it takes the slot as opening, the check and the take done under one mutex, and the request goes on to the body checks and the SDK; a request that took the slot and is then refused for its body frees it; when the SDK's response carries an `Mcp-Session-Id`, that id holds the slot, `OnSession(SessionEvent{ID, true})` is called, and a goroutine finds the `*sdk.ServerSession` with that `ID()` among `Server.Sessions()` and waits on its `Wait()`; when it returns, `OnSession(SessionEvent{ID, false})` is called and the slot is free. The lookup is made in the handler, right after the SDK's handler returns and before the request is done; when no session has that id any more (the client deleted it at once, or the SDK closed it), `OnSession` is called with open and then close, and the slot is free. A response with no session id frees the slot at once, and so does every other way the request ends (a body refusal, a panic in the SDK's handler, a client that goes away): the slot is released by a `defer` in the handler unless a session id took it. Requests carrying a session id pass the slot check; the SDK answers an unknown id. `OnSession` close is called once per session, guarded per id: when the endpoint stops, `ServeListen` closes every SDK session it still holds with `ServerSession.Close`, so the waiting goroutine reports the close, and waits for those goroutines before it returns from the stop. So a session has a name, the SDK server `ServeListen` serves accepts only the protocol versions before 2026-07-28: `ServerOptions.SupportedProtocolVersions` is `sdk.SupportedProtocolVersions()` without every version from 2026-07-28 on. A client that opens with 2026-07-28's stateless `server/discover`, as the SDK's own client does by default, is refused with `CodeUnsupportedProtocolVersion` and falls back to `initialize` at 2025-11-25, which opens a session. That server is a second `*sdk.Server` built by `ServeListen` from the same tools, name, version and instructions `New` was given; `ServeStdio` and `ServeLoopback` keep the server `New` builds. Why: the SDK names a session only in its response, the 2026-07-28 protocol has no session to hold the slot, and `Wait` returns for a client's DELETE, for `SessionTimeout` and for `Close` alike.
41. **How is the idle timeout applied?** As the SDK's `StreamableHTTPOptions.SessionTimeout`, which closes a session that receives no request for that long. The seam that builds the SDK handler takes the options, so a test can read the timeout handed to it. Both endpoints also set `MaxRequestBodyBytes` to `wire.Defaults().MaxMessageBytes` (16 MiB), because the SDK's own default of 4 MiB would answer 413 below the limit the guard enforces; this changes `ServeLoopback` too, which today refuses bodies between 4 and 16 MiB. Why: the SDK already implements the timeout, and one body limit, the guard's, is what a client is told.
42. **Which flags does `codebox serve` add, and where does the token come from?** `--listen` (`CODEBOX_LISTEN`, default `:8080`) and `--token-file` (`CODEBOX_TOKEN_FILE`), on `serve` only. The token is the trimmed content of `--token-file` when it is given; else the value of `CODEBOX_TOKEN` when that variable is set; else none. A token file that cannot be read or is empty after trimming, or, with no `--token-file`, a `CODEBOX_TOKEN` that is set but empty, exits 2; with `--token-file` given, `CODEBOX_TOKEN` is not read. Without a token, `codebox serve: no token is set (--token-file, CODEBOX_TOKEN); serving without authentication` is written once. Once listening, `codebox serve: serving MCP at <Endpoint.URL>` is written. Why: an empty secret is a mistake, and a test reads the port from the second line.
43. **How does `serve` stop?** On SIGINT or SIGTERM it closes the endpoint (which lets requests finish for 2 seconds, then cancels the rest) and exits 130 or 143. `ServeListen` wraps the listen error with `%w` as `mcpserve: listening on <Addr>: <cause>`; a listen that fails exits 1 with `codebox serve: cannot listen on <addr>: <cause>`, `<cause>` being `errors.Unwrap` of that error's text. Why: PRD; `Endpoint.Close` already bounds the wait.
44. **Which modes clone?** Every mode takes `--clone-url` (`CODEBOX_CLONE_URL`) and `--ref` (`CODEBOX_REF`), and clones after every start-up refusal (package 37's, the index directory's probe included, and this package's) and before the workspace is opened, the index is built and `gittools.New` is called. The start-up order with `--clone-url`, when `--dir` is not the same repository already: package 37's refusals, except that `gittools.New` is not called yet: `--remotes` is checked against the one remote the clone will have, `origin`, and any other name is refused as `codebox <mode>: --remotes: the clone has no remote <name>` (or with `CODEBOX_REMOTES (--remotes)`), and the `--tools` selection takes the git tools' names from the `Repo.Tools()` of a `gittools.New` over a fresh empty temporary directory (a non-repository, whose Repo binds every git tool, package 36 REQ-1.3), removed at once; then this package's refusals; then the write probes (package 39) and the index directory's probe; then the clone; then `gittools.New` over the clone, whose error can then only exit 1; then the index. A `CODEBOX_CLONE_URL` or `CODEBOX_REF` set to the empty string is a value like any other: an empty URL is refused as not https, an empty `--ref` without a clone URL as needing one. Its own refusals (decisions 46 to 48, and `--ref` without `--clone-url`, refused as `codebox <mode>: --ref: needs --clone-url` or with `CODEBOX_REF (--ref)`) run among the start-up refusals before the index directory's probe, so a refused clone leaves no index directory; only the network clone, and what needs the clone, run after it. With `--clone-url`, `--dir` is not refused for being missing: after the URL and `--dir` refusals of decisions 47 and 48 have passed, a missing `--dir` is created with `os.MkdirAll` (mode 0o755), and a clone that fails removes the directories it created. Why: local `mcp` against a fresh clone is as useful as `serve`; one rule for every mode.
45. **How is the clone made?** First `git.NewRemote(memory.NewStorage(), origin at the URL).ListContext` with the token and the CA: its `HEAD` symbolic reference names the default branch, and `--ref` is read as a branch when `refs/heads/<ref>` is listed, else a tag when `refs/tags/<ref>` is, else a commit when it is 40 hexadecimal characters, else it does not exist. Then `git.PlainCloneContext` of every branch and every tag (`Tags: git.AllTags`, no depth) with the token and the CA, `ReferenceName` the branch for a branch, and the default branch for a tag or a commit, so the fetch refspec is go-git's default `+refs/heads/*:refs/remotes/origin/*` in every case (a tag `ReferenceName` would fetch the tag alone). For a tag or a commit the worktree is then checked out detached with `Worktree.Checkout(&git.CheckoutOptions{Hash: <commit>})`, the commit being the tag's target peeled to a commit, or the given hash, which must name a commit of the clone. Last, `refs/remotes/origin/HEAD` is written as a symbolic reference to `refs/remotes/origin/<default branch>`. Why: go-git writes no `origin/HEAD` (package 36, decision 53), and listing first turns a missing ref into one clear failure.
46. **When is `--dir` empty, and what does a failed clone leave?** Empty means no entry other than a directory named `lost+found`, which ext4 volumes carry. A clone that fails removes every entry it created, leaving `lost+found` and the directory itself. Why: a fresh OpenShift volume is not empty to `ReadDir`, and the PRD wants a failed clone to leave `--dir` as it found it.
47. **When is `--dir` the same repository?** When it has a `.git` entry and the first URL of its remote `origin` equals `--clone-url` as strings. Then codebox writes `codebox: <dir> already holds a clone of <url>; serving it as it is` and neither clones nor checks out `--ref`. Any other non-empty `--dir` exits 2 with one line naming the directory and leaves it unchanged. Why: a restarted pod passes the same flag value, so exact equality is enough.
48. **Which clone URLs are refused?** One that does not begin with `https://`, and one that carries a user name or password (`https://user:token@host/...`), each exit 2 with one line that never repeats the URL's user information. Why: the token belongs in `--git-token-file`, not in a URL a log may print.
49. **What does a clone write on stderr, and how does it fail?** `codebox: cloning <url> into <dir>` before, and `codebox: cloned <url> at <sha> (<ref>)` after, `<ref>` being the branch's name, the tag's name, or `detached` for a commit. It fails with exit 1 and one line `codebox: cloning <url> failed: <cause>`, the cause being `the remote cannot be reached` (a connection refused or failed, a name that does not resolve, a TLS failure, or the context ending, as package 36 maps them to `unreachable`), `the credential was refused` (go-git's `ErrAuthenticationRequired` with a token, or `ErrAuthorizationFailed`), `the remote needs a credential` (`ErrAuthenticationRequired` without a token) or `ref <ref> does not exist`; any other failure (a missing repository, a server error, a failed checkout) has go-git's error text as the cause. Why: one line an operator can act on, in the vocabulary of the git tools' error codes.
50. **What is the audit record?** Lines on stderr written by `slog.NewJSONHandler`: every record has `time`, `level` and `msg`. `codebox start` (level INFO) with `version`, `mode`, `dir`, `tools` (the bound tool names in order), `allow`, `protected` and `remotes`; `session open` with `session` and `transport` (`stdio` or `http`); `session close` with `session`; `tool call` with `session`, `id` (the call's tool-use id), `parent` (the parent's id, empty for a call the client made), `tool`, `duration_ms`, `ok` and, when it failed, `error` (the code when it is 1 to 40 characters of `a`–`z`, `0`–`9` and `_`, else `other`, computed by a function `auditError(string) string` in `cmd/codebox/audit.go`), written from the runner's `Toolset.Events` on each `core.ToolExecutionEndEvent`, which the runner emits for every call, nested ones and those refused before their handler included (`ToolUseID` as `id`, `ParentToolUseID` as `parent`, `Name` as `tool`, `ElapsedMS` as `duration_ms`, `!IsError` as `ok`), the `error` taken from a map keyed by tool-use id that the `After` hook fills with `auditError(ToolResult.Error)` for a call that reached its handler (After runs before the end event) and codebox's guard fills with `blocked_by_policy` for a call it blocks, and `not_run` for a failed call in neither (an unknown tool, invalid arguments or an aborted batch, whose code the end event does not carry); `ref change` with `session`, `tool`, `op`, `ref`, `old` and `new`, and `remote` and `forced` for a push, written from `gittools.Options.OnRefChange`. `mcpserve`'s Logger is the same handler, passing only records of level WARN and above, so a refused HTTP request is its `request refused` record with `peer` and `reason`. codebox's start-up text lines stay plain text. Why: the PRD's fields, in a format a log pipeline reads, without a second writer on stderr.
51. **What is "the call a ref change came from"?** The git tool (`tool`) and the session. The git tools run one call at a time and call `OnRefChange` before they return, so the `tool call` record that follows a `ref change` of the same tool and session is that call's, with its `id` and its `parent` code_mode call. Why: `OnRefChange` receives no call id, and adding one would reopen package 36.
52. **What is a session's id?** `stdio` for `codebox mcp`, whose `session open` and `session close` frame the stdio session; the `Mcp-Session-Id` the SDK assigned for `serve`, from `OnSession`, with `session close` also written for a session still open when the process stops; and `call` for `codebox call`, which writes no session records. `codebox tools` writes only `codebox start`. Why: one session at a time makes the current session unambiguous.
53. **Where does the TLS git server the tests use live?** In `internal/testutil/gitserver.go`, as `testutil.GitServer(t, testutil.GitServerOptions{Token, ForbiddenToken, Listen, Hosts}) *testutil.Git` with fields `URL`, `CAPEM`, `Dir` (the bare repository), a request counter `Requests()` (a test compares it before and after) and `Close()`, which stops the server so its URL refuses connections: a bare repository served by `git http-backend` through `net/http/cgi` behind TLS, `http.receivepack` on; with `Token` set, basic auth `x-access-token:<Token>` is required, a request authenticating with `ForbiddenToken` is answered 403, and any other credential or none is answered 401; `Listen` is the address (default `127.0.0.1:0`) and `Hosts` the certificate's DNS names besides 127.0.0.1; it skips the test when git is not on PATH. Package 36's server in `gittools/helpers_test.go` becomes a wrapper over it with the signature it had, so no other gittools test file changes. Why: steering puts a helper the tests of several packages need in `internal/testutil`, which is standard library only, as this is.

## Sequencing

1. **git_tools**: The git tools library: reads, writes, protected branches, fetch and push.
2. **codebox_command**: codebox with `mcp`, `call` and `tools` over the code-mode-only surface, the guarded shell, and the removal of agentkit-tools. After: git_tools.
3. **codebox_service**: `serve` over HTTP, clone at start-up, and the audit record. After: codebox_command.
4. **codebox_image**: The image, OpenShift and Podman, and its release workflow. After: codebox_service.

## Dependencies

- **Spec 32, tool_server_command (active, 7/7 tasks done).** codebox carries its modes forward and supersedes the command; agentkit-tools is removed.
- **Spec 33, persistent_code_index (active, 7/7 tasks done).** `--index-dir` and the stored index carry over unchanged.
- **Spec 08, code_mode (archived, done).** code_mode is the only tool served; its limits become configurable.
- **Spec 23, mcp_serve (archived, done).** mcpserve serves the session, and gains HTTP serving on an address with an optional token and one session at a time.
- **ADR 08.** Isolation stays the platform's; codebox is the hands inside the container.
- **ADR 09.** Superseded by the new ADR for codebox.
- **Parley (external).** The Parley hub calls `agentkit-tools call` today and must start `codebox call` instead; its own change.

- **Spec 36, git_tools (active, 0 of 7 tasks done).** The git tools, their `OnRefChange` and `CABundle`; must be implemented first.
- **Spec 37, codebox_command (draft, written in this session).** The codebox command this package adds `serve`, the clone and the audit to; must be implemented first.

## Verified External API

### go-git v5: repository

`git.PlainOpen(path string) (*Repository, error)`, `git.PlainClone(path string, isBare bool, o *CloneOptions) (*Repository, error)`, `(*Repository).Head`, `Log(o *LogOptions) (object.CommitIter, error)`, `Fetch(o *FetchOptions) error`, `Push(o *PushOptions) error`, `Merge(ref plumbing.Reference, opts MergeOptions) error` with `FastForwardMerge` the only strategy, `CreateBranch`, `DeleteBranch`, `Branches`, `Remote`, `Worktree`. `PushOptions` has `Force` and `ForceWithLease`. Read in repository.go and options.go.

Status: **verified**

### go-git v5: worktree, blame, diff

`(*Worktree).Status() (Status, error)`, `Add(path string) (plumbing.Hash, error)`, `AddWithOptions`, `Commit(msg string, opts *CommitOptions) (plumbing.Hash, error)`, `Checkout(opts *CheckoutOptions) error`, `Reset(opts *ResetOptions) error`, `Pull(o *PullOptions) error`; `git.Blame(c *object.Commit, path string) (*BlameResult, error)`; `(*object.Commit).Patch(to *Commit) (*Patch, error)`, `(*object.Tree).Diff(to *Tree) (Changes, error)`. Read in worktree*.go, blame.go, plumbing/object.

Status: **verified**

### go-git v5: credentials

`http.BasicAuth{Username, Password}` (plumbing/transport/http), `ssh.NewPublicKeysFromFile(user, pemFile, password string) (*PublicKeys, error)` (plumbing/transport/ssh).

Status: **verified**

### go-git v5: working-tree diff

NOT FOUND: go-git has no diff of the working tree or the index against a commit, only `Status`, which names changed files. `git_diff` of the working tree must build the patch from file contents itself; assumed possible with the object and diff packages.

Status: **NOT FOUND**

### go-git: latest version

Unverified: v5.19.3 is the version in the module cache; whether a later v5 or a v6 exists could not be checked (the module proxy was unreachable). No module of the repository requires go-git yet.

Status: **unverified**

### MCP Go SDK: Streamable HTTP

`mcp.NewStreamableHTTPHandler(getServer func(*http.Request) *Server, opts *StreamableHTTPOptions) *StreamableHTTPHandler`; `StreamableHTTPOptions` has `SessionTimeout time.Duration` (idle sessions closed after it; zero never), `Stateless`, `JSONResponse`, `Logger`, `EventStore`, `DisableLocalhostProtection` (DNS-rebinding check on requests arriving via localhost), `CrossOriginProtection`, `MaxRequestBodyBytes`. Read in mcp/streamable.go.

Status: **verified**

## Glossary

- **codebox**: The new command (and image) this PRD adds: an MCP server over one git repository whose only tool is code mode.
- **surface**: The set of tools an MCP client lists; codebox's is `code_mode` alone.
- **bound tool**: A tool `code_mode` can call from a script; it is declared in code mode's description, not listed to the client.
- **protected branch**: A branch the operator named (or the remote default branch) that no git tool may commit to, move, delete or push to.
- **ref change**: Any write that moves, creates or deletes a branch, a tag or HEAD, locally or on a remote: a commit, branch or tag create or delete, checkout, merge, reset or push.
- **operator**: Whoever starts the container and sets its flags, environment and mounts: the developer locally, the platform on OpenShift.
