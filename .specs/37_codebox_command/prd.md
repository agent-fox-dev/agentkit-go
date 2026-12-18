---
spec_id: "37"
spec_name: "codebox_command"
title: "Serve a git repository to a model through code mode alone, from a container"
status: "active"
created_at: "2026-12-18T22:38:53Z"
intent_hash: "b948216798dbcdd4fd59cc87848967d200262c30723b24ad5fc446f027aa6a5e"
contract_hash:
  requirements.json: "99d03fd6cd38c2bb994c82f92da1998c6a0923cdcf54ea41207e68b0f98937e8"
  tasks.json: "86d55e3e4088f46504be9c6b3e138c5457791aeda85ec4c538e45b5da47da174"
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

- **git_tools (PRD 18, part 1).** The git tools themselves, their protected branches and their remotes: package 36, which this package serves.
- **codebox_service (PRD 18, part 3).** `codebox serve` over HTTP and the `mcpserve` capability behind it, cloning at start-up (`--clone-url`, `--ref`), and the audit record: its own package, after this one. This package passes no `OnRefChange` and writes no audit line.
- **codebox_image (PRD 18, part 4).** The image, OpenShift `restricted-v2`, rootless Podman, the paths codebox must write, and the release workflow: its own package. The flow of this package starts the binary directly over stdio, as Claude Code's MCP config would start the image.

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

37. **Which part of PRD 18 is this package?** Part 2, `codebox_command`: the areas "What the model sees", "A guarded shell", "The codebox command" (without `serve`, `--listen`, `--token-file`, `--clone-url` and `--ref`, which are part 3's) and "Remove agentkit-tools", and the flow "Claude Code on a developer's machine" without the image and the audit lines. It depends on package 36 (the git tools it serves) and on specs 32 and 33 (the modes and the stored index it carries forward). Why: the confirmed split puts it second.
38. **Where does codebox live?** `cmd/agentkit-tools` is moved to `cmd/codebox` with `git mv`, so each behaviour keeps its history and its tests: module `github.com/agent-fox-dev/agentkit-go/cmd/codebox`, binary `codebox`, requiring the root module, `codesearch`, `mcpserve` and `gittools` through `replace` directives, as the moved go.mod does for the first three. Its tests build their git fixtures with go-git (`github.com/go-git/go-git/v5`, already in the graph through `gittools`). Why: the PRD's module name, and moving keeps the tests that pin `agentkit-tools`' behaviour.
39. **Which flags does this package's codebox take, and how does the environment set them?** `--dir`, `--tools`, `--read-only`, `--index-dir`, `--allow`, `--protect`, `--remotes`, `--git-token-file`, `--git-ca-file`, `--author-name`, `--author-email`, `--script-timeout` and `--script-max-calls` on every mode, and `--request` and `--timeout` on `call`. Each has the variable `CODEBOX_` and its name upper-cased with `-` as `_` (`--git-token-file` is `CODEBOX_GIT_TOKEN_FILE`). A variable that is set, even to the empty string, counts as the flag given with that value; a flag on the command line wins over it. A boolean takes what `strconv.ParseBool` reads. A list is split on commas, each entry trimmed, empty entries dropped, so a list given as `""` is an empty list. Why: one rule for every flag, and an empty variable in a manifest must be able to say "none".
40. **What does codebox write on stderr?** Each line it writes itself begins `codebox: `, or `codebox <mode>: ` for a mode's own refusal, as `agentkit-tools` did with its name. Why: an operator reads one prefix.
41. **How are the git tools configured?** `gittools.New(dir, Options)` with `Remotes` and `Protect` nil when their flags are absent and the parsed list otherwise (so `--protect ""` protects nothing), `Token` the content of `--git-token-file` with surrounding white space trimmed, `CABundle` the content of `--git-ca-file`, `AuthorName` and `AuthorEmail` from their flags, `ReadOnly` false (codebox's own `--read-only` filter drops the git tools that write, so `--tools` can name every git tool), `Index` a forwarding `tools.Index` (`lateIndex` in `cmd/codebox/git.go`) whose `Invalidate`, `Symbols` and `Tools` go to the `code_search` index once it is built and set, and before that do nothing (`Symbols` answering ok false, `Tools` nil), because `gittools.New` runs among the start-up refusals before the index exists, and `OnRefChange` nil (part 3 sets it for the audit). An error wrapping `gittools.ErrUnknownRemote` or `gittools.ErrUnsupportedRemote` exits 2 with its message; any other error from `New` exits 1. Why: package 36's decisions 39 and 40.
42. **Why a `--git-ca-file` the PRD does not name?** Git hosts inside companies and on OpenShift often sit behind an internal CA, and codebox's own tests push to a TLS server with a test certificate; the flag hands the PEM bundle to `Options.CABundle`. An unreadable file, or one with no PEM certificate, exits 2 naming the path. Why: without it the git tools could reach no host whose CA is not in the system's roots.
43. **What may the token file hold?** Its content with surrounding white space trimmed is the token. A file that cannot be read, or that is empty after trimming, exits 2 with one line naming the path and never its content. Why: secrets written with `echo` end in a newline, and an empty token is a mistake, not "no token".
44. **Which start-up lines does the git wiring write?** `codebox: commits use the author <name> <<email>>; set --author-name and --author-email to choose it` when either flag is empty, with the identity commits will carry; `codebox: <dir> is not a git repository; the git tools answer not_a_repository` when `--dir` has no `.git` entry; with `--protect` absent, `codebox: no remote default branch is known; protecting the branch checked out at start-up, <branch>` when the protected branch was not read from a remote HEAD, and `codebox: no remote default branch is known and HEAD is detached; no branch is protected` when nothing is protected. Whether the branch came from a remote HEAD is whether `<dir>/.git/refs/remotes/<first of Repo.Remotes()>/HEAD` exists, a file git never packs. Each line is written once, after every start-up refusal has passed and just before serving, in this order: not a repository, author, protection; in a directory that is not a repository no protection line is written. A refusal is therefore always the only line on stderr. Why: the PRD asks for one line each, and package 36 exposes the protected set but not where it came from.
45. **What does the model see?** The runner registers `code_mode` alone. `code_mode` (`codemode.New` with `codemode.Options{MaxTimeout, MaxCalls}`) binds, in this order, the tools of `tools.For` (with `execute` and `run_command` only when `--allow` names a program), `code_search` when it is served, and the git tools of `Repo.Tools()`. A direct call of any other name through `call` is the runner's `unknown_tool`; in an MCP session the SDK itself answers a name it does not serve with the JSON-RPC error `unknown tool "<name>"`, before the runner is reached. Why: PRD decisions 2 and 35; the runner reaches bound tools only through `code_mode`'s `ReachableTools`, and `mcpserve` registers only `code_mode` with the SDK.
46. **What does `--tools` name now?** The tools `code_mode` binds, as a comma list. Every name is checked against all the tools codebox builds with the given `--allow` (the git tools included, read-only or not) and a name that is not one exits 2 with the line `codebox <mode>: --tools: names no tool <name>; the tools are <names>` (`CODEBOX_TOOLS (--tools)` in place of `--tools` when the list came from the variable); `--read-only` then drops the tools that write. `code_mode` in the list is accepted and changes nothing, because it is always served. `--read-only` leaves out `write_file`, `edit_file`, `execute`, `run_command` and every git tool but `git_status`, `git_diff`, `git_log`, `git_show` and `git_blame`. A selection that leaves nothing to bind exits 2 with `codebox <mode>: --tools: no tool is selected: --tools and --read-only leave nothing to bind` (the same variable rule). The tools codebox builds are known by name before anything is built: `tools.For`'s names for the given `--allow`, `code_search` always, and the names of `Repo.Tools()`, so this check runs among the start-up refusals; on a platform that does not serve `code_search` it is then left out when the index is built, with the notice the moved code already writes, and a selection that this leaves empty is the no-tool-selected refusal at that point. Why: a selection still has to be checkable, and a list written for `agentkit-tools` should not break on `code_mode`.
47. **How are script limits set?** `--script-timeout` is a positive Go duration (default `10m`), passed as `codemode.Options.MaxTimeout`; `--script-max-calls` is a positive integer (default 50), passed as `MaxCalls`. A value that does not parse, or is not positive, exits 2. A script past either ends with code mode's `timeout` or `call_limit_exceeded`. `call`'s `--timeout` (default `10m`) still bounds the whole call. Why: PRD decision 28.
48. **How are `.git` paths refused?** codebox's guard, which the runner runs on every call, a nested one included, refuses a call of `read_file`, `write_file`, `edit_file`, `list_files`, `find_files`, `search_files`, `file_outline`, `find_symbol`, `find_references` or `code_search` whose `path` argument has a segment equal to `.git` ignoring case, either as given or after `workspace.Resolve` relative to the workspace root (which follows symbolic links). The call is blocked with the reason `codebox: <path> is inside .git; use the git tools`, which the runner answers as `blocked_by_policy`. When `Resolve` fails (a path outside the root, say), the guard checks the path as given only and otherwise allows the call, so the tool answers with its own path error. Why: case is ignored because a checkout on macOS, mounted through Podman's machine, is case-insensitive; resolving catches a symbolic link into `.git`.
49. **How is the shell guarded?** With a non-empty `--allow`, the guard hands every `execute` and `run_command` call to `guard.Allow` over the listed programs, whose reason names a program that is not on it. A listed name whose base name is `git` is a bad `--allow` value, refused as every bad value is: `codebox <mode>: --allow: git is served by the git tools`, or `codebox <mode>: CODEBOX_ALLOW (--allow): git is served by the git tools`. The shell tools run in the served directory with `tools.Options.Env` set to `tools.ReducedEnv(os.Environ(), "CODEBOX_")`, so no `CODEBOX_` variable, the token file's path among them, reaches a command. Why: PRD decisions 12 and 22; the prefix keeps part 3's `CODEBOX_TOKEN` out too.
50. **What happens to `AGENTKIT_INDEX_DIR` and `--guard`?** Neither is read: `--index-dir` takes `CODEBOX_INDEX_DIR` by the general rule, and `--guard` is an unknown flag, which prints the usage and exits 2. Why: PRD decision 34.
51. **How is agentkit-tools removed?** In the last task: `cmd/agentkit-tools` is gone with the move, `MODULES` and the doc target of the `Makefile` name `cmd/codebox`, `examples/toolserver` builds `codebox` and drives it through `code_mode` scripts, the documents the PRD lists name `codebox`, and ADR 11, `docs/adr/11-serve-a-repository-through-code-mode-alone.md`, records codebox and supersedes ADR 09, whose status line then reads `Superseded by [ADR 11](11-serve-a-repository-through-code-mode-alone.md)`. `docs/releasing.md` names the last tag `git ls-remote --tags origin 'cmd/agentkit-tools/*'` lists, or says none was pushed when it lists none. Why: no `cmd/agentkit-tools` tag exists locally, and ADR 10 is the highest number.
52. **What does the MCP server call itself?** `mcpserve.Options.Name` is `codebox` and `Version` the module's version. Why: a client shows the server's name.
53. **How are flag values parsed so a bad one is one line?** Every flag is registered as a string-valued flag (`--read-only` as one that implements `IsBoolFlag`) and codebox validates the values after parsing and after applying the environment, so `flag` never prints the usage for a bad value: the refusal is `codebox <mode>: --<flag>: <reason>`, or `codebox <mode>: <VARIABLE> (--<flag>): <reason>` for a value from the environment. The start-up refusals run in one order in every mode: `--dir`, the values (git on `--allow` among them), the token and CA files, the request (`call`), `gittools.New` (whose remote errors exit 2), the `--tools` selection, and last the index directory, which is created by its probe only when everything else passed; only then is the index built. The CA file must hold at least one PEM block of type `CERTIFICATE`. Why: the PRD asks for one line naming the cause, and a refusal must not leave an index directory behind.
54. **What becomes of the moved tests that no longer hold?** `TestTheGuardFlagChoosesHowTheShellIsAuthorized` and `TestAnUnknownGuardIsRefused` are deleted with `--guard`, which REQ-1.7's usage rows cover; `TestTheIndexDirComesFromTheFlagThenTheVariable` is rewritten in task 1 to read `CODEBOX_INDEX_DIR`, its row `an empty flag and the variable` now expecting the temporary index (the command line wins, and an empty `--index-dir` means the default), and to show that `AGENTKIT_INDEX_DIR` alone is ignored; when the git tools join the served set (task 2), the moved tests' exact listings gain them after `code_search`, `testEnv` sets `CODEBOX_AUTHOR_NAME=Test` and `CODEBOX_AUTHOR_EMAIL=test@example.com` for the subprocesses and the `TestMain` of `helpers_test.go` sets them with `os.Setenv` for the in-process runs (tests of the author line remove them), the moved `sampleTree` is renamed `plainTree` and stays a plain directory, and a new `sampleTree` builds from it a go-git repository with its files committed on main, origin `https://127.0.0.1:1/r.git` and `refs/remotes/origin/HEAD` pointing to `refs/remotes/origin/main`, so no start-up line is added to a test that counts stderr lines; when the shell tools leave the default set (task 3), the listings lose them; `TestCodeModeIsBoundToExactlyTheServedTools`, `TestTheDirectoryIsServedWithThePackagesToolsInServingOrder` and the tests that call tools directly are rewritten as code_mode scripts under their own names when the surface changes. Why: each behaviour keeps one test, and a test of a removed flag has nothing to test.
55. **In which order are the tasks built?** The move and the flags; the git tools; the guard; then the switch to `code_mode` alone, together with the example and the documents, because serving `code_mode` alone breaks the example's direct calls in the same commit. Until that last task `code_mode` is served beside the other tools, as `agentkit-tools` served it, so every earlier task's checks run their scripts through it. Why: each task leaves `make check` green.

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

- **Spec 36, git_tools (active, 0 of 7 tasks done).** codebox serves its tools; package 36 must be implemented first.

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
