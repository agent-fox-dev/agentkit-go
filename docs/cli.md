# Command-line programs

AgentKit is a library, and it ships one program: `codebox`, which serves one
directory, a git repository, to a model through code mode, for a harness or a
relay that runs beside it or reaches it over HTTP. This page is for whoever runs or integrates that
command. The runnable programs under [`examples/`](../examples) document their
own flags in their `README.md`.

## Contents

- [`codebox`](#codebox)
  - [Installing](#installing)
  - [The served tool](#the-served-tool)
  - [Paths codebox writes](#paths-codebox-writes)
  - [The shell and the .git directory](#the-shell-and-the-git-directory)
  - [The git tools](#the-git-tools)
  - [`codebox mcp`](#codebox-mcp)
  - [`codebox call`](#codebox-call)
  - [`codebox tools`](#codebox-tools)
  - [`codebox serve`](#codebox-serve)
  - [Cloning at start-up](#cloning-at-start-up)
  - [The audit record](#the-audit-record)
  - [Flags](#flags)
  - [Exit codes](#exit-codes)
  - [Running the image](#running-the-image)

## `codebox`

`codebox` serves one tool, `code_mode`, whose Starlark scripts call AgentKit's
file tools, `code_search` and the git tools for one directory. It runs in
three modes: an MCP session on stdin and stdout, for a harness in the same
sandbox (Claude Code, Pi); MCP over Streamable HTTP, one session at a time,
for a harness that reaches it from outside; and a single tool call read from
a file, for a relay that can only start a process and read its output. It serves tools; it never calls
a model. Isolation is the sandbox's: the command is meant to run inside one
someone else provides
([ADR 08](adr/08-leave-sandboxes-to-the-platform-that-runs-them.md)), and why
it serves `code_mode` alone is
[ADR 12](adr/12-serve-a-repository-through-code-mode-alone.md).

```
codebox mcp   [flags]
codebox call  [flags] --request <file>
codebox tools [flags]
codebox serve [flags]
codebox --version
```

### Installing

The command is the nested module `cmd/codebox`, released under tags
`cmd/codebox/vX.Y.Z`:

```bash
go install github.com/agent-fox-dev/agentkit-go/cmd/codebox@latest
```

`codebox --version` prints the module version the binary was built from, or
`(devel)`. It replaces `agentkit-tools`, whose module `cmd/agentkit-tools` was
never tagged.

### The served tool

Every command opens `--dir` as the workspace and serves `code_mode` alone. Its
description declares, as a Starlark function, each tool a script can call, in
this order:

1. the tools of `tools.For`: `read_file`, `write_file`, `edit_file`,
   `list_files`, `find_files`, `search_files`, `file_outline`, `find_symbol`,
   `find_references`, and `execute` and `run_command` only when `--allow`
   names a program;
2. `code_search`;
3. the sixteen git tools: `git_status`, `git_diff`, `git_log`, `git_show`,
   `git_blame`, `git_add`, `git_restore`, `git_commit`, `git_branch`,
   `git_checkout`, `git_merge`, `git_reset`, `git_tag`, `git_fetch`,
   `git_pull`, `git_push`.

`--tools` binds only the tools it names, in this order whatever the order
given; `code_mode` in the list is accepted and changes nothing. `--read-only`
binds only the tools that read: no `write_file`, `edit_file`, `execute`,
`run_command`, nor any git tool but `git_status`, `git_diff`, `git_log`,
`git_show` and `git_blame`. A call of any name other than `code_mode` is
answered `unknown_tool`, and no tool runs.

- Every script runs under two limits: `--script-timeout` of wall time
  (default `10m`) and `--script-max-calls` tool calls (default 50). A script
  past either ends with code mode's error `timeout` or `call_limit_exceeded`.
  The description states both, as `50 tool calls` and `10m0s wall time`.
- Where zoekt does not run (windows/amd64), `code_search` is left out and
  stderr says so in one line:
  `codebox: code_search is not served: zoekt does not run on this platform`.
- The `code_search` index lives in a temporary directory that is removed when
  the process ends, unless `--index-dir` names a directory to keep it in:
  then a later process on the same directory loads it, revalidates it against
  the tree and answers without building. Two processes at once build it once.
  `find_symbol` answers from a complete stored index too.
- Only the ignore files in the tree decide what the file tools leave out:
  codebox reads no `core.excludesFile`, no `$XDG_CONFIG_HOME/git/ignore` and
  no `~/.config/git/ignore`, runs no `git config`, and needs no `HOME`. Its
  commits and annotated tags carry the operator's author, or
  `codebox <codebox@localhost>`, whatever a global or system git
  configuration names.

### Paths codebox writes

Every mode checks, before anything is cloned, indexed or served, that it can
write what it will write: the temporary directory (`TMPDIR`, else `/tmp`)
always, and `--dir` unless `--read-only` is given without `--clone-url`. With
`--clone-url` it always checks `--dir`, `--read-only` or not, since the clone
writes it, and creates a missing `--dir` (mode 0755) first; a clone that
fails then removes what it created. Each check creates and removes a
`.codebox-probe-*` file. A path that cannot be written exits 1 with one line
on stderr and nothing on stdout:

```
codebox: /repo cannot be written: permission denied
```

The checks come right before the index directory's, so a refused start
leaves no index directory behind, and `serve` says nothing of a missing
token. With `--read-only` and no `--clone-url`, a `--dir` that cannot be
written is served. An `--index-dir` that cannot be written is not refused:
stderr says so once and the index is temporary.

### The shell and the .git directory

Every call goes through codebox's guard, a call a script makes included.

- **The shell is allowlisted.** `execute` and `run_command` are bound only
  when `--allow` names at least one program, and a shell call runs only when
  `guard.Allow` over those programs lets it: a program that is not on the
  list, or a shell operator (`;`, `|`, `&&`, `$(…)` and the like), is
  `blocked_by_policy`, and the error names it. An entry whose last path
  segment is `git`, case ignored and with or without `.exe`, exits 2:
  `codebox <mode>: --allow: git is served by the git tools`.
  **An allowed program can read every file the process can read, the token
  file and `.git` included, and one that runs other programs (`sh`, `bash`,
  `env`, `make`, `xargs`) can run `git` through them, past the protected
  branches and the configured remotes**: allow only what the work needs.
- **The shell gets a reduced environment.** `execute` and `run_command` run
  with the process's environment as `tools.ReducedEnv` reduces it:
  credentials such as `ANTHROPIC_API_KEY` and `GITHUB_TOKEN`, and every
  `CODEBOX_` variable, are removed; `PATH` is kept.
- **`.git` is reached through the git tools alone.** A call of `read_file`,
  `write_file`, `edit_file`, `list_files`, `find_files`, `search_files`,
  `file_outline`, `find_symbol`, `find_references` or `code_search` whose
  `path` has a segment `.git`, case ignored, as given or as the workspace
  resolves it (symbolic links followed), is `blocked_by_policy` with the
  reason `codebox: <path> is inside .git; use the git tools`. `.gitignore`
  and a directory such as `x.git` are not inside it.

### The git tools

The git tools are `gittools`' over the served directory, configured by the
flags:

| Flag | Gives the git tools |
|---|---|
| `--remotes` | The remotes they may fetch from, pull from and push to. Absent: `origin`, when the repository has it. Empty: none. A name the repository does not have, or a remote whose URL is not `https://`, exits 2, naming the remote and never its URL: `codebox <mode>: gittools: unknown remote "x"`, `codebox <mode>: gittools: remote does not use https://: remote "x"`. |
| `--protect` | The branches no git tool may move, as glob patterns (`path.Match`). Absent: the branch the first remote's HEAD names, else the branch checked out at start-up. Empty: none. A pattern that does not parse exits 2: `codebox <mode>: --protect: "[" is not a branch pattern: syntax error in pattern`. |
| `--git-token-file` | The HTTPS token sent to the remotes: the file's content, trimmed. A file that cannot be read or is empty exits 2. |
| `--git-ca-file` | PEM certificates the remotes are trusted by, besides the system's. A file that cannot be read or holds no `CERTIFICATE` block exits 2. |
| `--author-name`, `--author-email` | The author and committer of every commit. Each one that is empty falls back to `codebox` and `codebox@localhost`. |

A git write that changes the working tree invalidates the `code_search`
index, so the next search sees it. Once nothing can be refused any more,
codebox says on stderr, once each and in this order:

- `codebox: <dir> is not a git repository; the git tools answer not_a_repository`,
  when the git tools could not open a repository there, no `.git` or one
  that is empty or broken (the file tools are served all the same);
- `codebox: commits use the author <name> <<email>>; set --author-name and --author-email to choose it`,
  when `--author-name` or `--author-email` is empty;
- with `--protect` absent and no `refs/remotes/<first remote>/HEAD` naming a
  branch of that remote:
  `codebox: no remote default branch is known; protecting the branch checked out at start-up, <branch>`,
  or, with HEAD detached,
  `codebox: no remote default branch is known and HEAD is detached; no branch is protected`.

Any other error building the git tools exits 1: `codebox: the git tools: <error>`.

### `codebox mcp`

Serves one MCP session on stdin and stdout until the client closes its end,
then exits 0. Frames are newline-delimited JSON, each held to the wire limits
(16 MiB a message); nothing but protocol frames goes to stdout, and the
command's logs go to stderr. The server's name is `codebox` and its version
the command's. `tools/list` answers `code_mode` alone. The index stays open
for the session: the first `code_search` builds it, and writes through
`write_file`, `edit_file`, the shell tools and the git tools invalidate it, so
a later search sees them.

A harness starts it as an MCP server, for example in Claude Code's
`--mcp-config`:

```json
{"mcpServers": {"codebox": {"command": "codebox", "args": ["mcp", "--dir", "/work/checkout"], "env": {"CODEBOX_AUTHOR_NAME": "Agent", "CODEBOX_AUTHOR_EMAIL": "agent@example.com"}}}}
```

- A call of a name other than `code_mode` is a JSON-RPC error whose message
  is `unknown tool "<name>"`.
- A frame that breaks the wire limits ends the session: exit 1 and one line
  on stderr, `codebox: mcp session ended: frame rejected: <rule>`, which never
  quotes the frame.
- SIGINT or SIGTERM cancels the running calls and ends the session: exit 130
  or 143, at most 5 seconds after the signal.

### `codebox call`

Makes one tool call and exits. The request file is a JSON object of at most
16 MiB:

```json
{"name": "code_mode", "input": {"script": "print(read_file(path=\"main.go\")[\"content\"])"}}
```

`name` is required and is a non-empty string; an absent `input` means `{}`.
The command writes exactly one JSON object to stdout: the result as
`core.ToolResult` marshals it, and `text`, the text an MCP session would
serve for the same call:

```json
{"ok": true, "data": {"output": "package main\n...", "...": "..."}, "text": "package main\n..."}
```

| Key | Holds |
|---|---|
| `ok` | Whether the call succeeded. |
| `data` | The structured result, or `null`. For `code_mode`: `output`, what the script printed; `return_value`, the value of its `result`; `calls_completed`, its tool calls. |
| `error` | The error code of a failed call (`unknown_tool`, `invalid_arguments`, `timeout`, `call_limit_exceeded`, or code mode's own), absent on success. |
| `detail` | The error's message, absent on success. |
| `metadata` | The tool's metadata, when it has any. |
| `text` | The text the model reads, then the text of any extra content blocks, joined with a newline. |

- The command exits 0 whenever the call ran, whatever it returned. A name
  other than `code_mode` is `ok: false`, `error: "unknown_tool"`; an `input`
  that is not an object is `invalid_arguments`.
- A request file that is missing, unreadable, larger than 16 MiB, not a JSON
  object or without a non-empty string `name` exits 2 with one line on stderr
  beginning `codebox call: ` and nothing on stdout.
- `--timeout` (default `10m`) bounds the call. Past it the call is cancelled
  and the result is `ok: false`, `error: "timeout"`, with a `detail` that
  names the duration, written at most 5 seconds after the deadline. The
  script's own limits still apply inside it.
- SIGINT or SIGTERM cancels the call: exit 130 or 143, nothing on stdout.
- A script's tool calls run in the same process.

### `codebox tools`

Writes the served tool definition to stdout as a JSON array of one element,
`code_mode`'s, and exits 0. It is what a relay answers `tools/list` from:

```json
[{"name": "code_mode", "description": "...", "input_schema": {"type": "object", "...": "..."}, "output_schema": {"...": "..."}}]
```

### `codebox serve`

Serves MCP over Streamable HTTP at `/mcp` on `--listen` (default `:8080`),
one session at a time, until SIGINT or SIGTERM. It is the mode for a harness
that is not in the same sandbox: a pod beside it, reached through a Service
or a Route whose ingress terminates TLS. The command writes, once it
listens:

```
codebox serve: serving MCP at http://<address>/mcp
```

- **The token.** The bearer token every request must carry, as
  `Authorization: Bearer <token>`, is the trimmed content of `--token-file`,
  else the variable `CODEBOX_TOKEN`, else none. Without one the command says
  so once on stderr,
  `codebox serve: no token is set (--token-file, CODEBOX_TOKEN); serving without authentication`,
  and serves any client. A `--token-file` that cannot be read or is empty,
  and a `CODEBOX_TOKEN` set to the empty string with no `--token-file`, exit
  2 before anything is served; the refusal never holds the token.
- **One session at a time.** A request without an `Mcp-Session-Id` header
  while a session is open, or one is being opened, is answered 409. The
  slot frees when the session ends: the client's `DELETE`, or 30 minutes
  without a request.
- **Refused requests.** In this order: a missing or wrong token 401, a path
  other than `/mcp` 404, a second session 409, then the wire limits (16 MiB
  a message) 413 or 400.
  A refused request never reaches the session, and is written to the audit
  as a `request refused` record.
- **Stopping.** SIGINT or SIGTERM closes the endpoint, letting the running
  requests finish for 2 seconds and ending the open session, and exits 130
  or 143.
- A `--listen` address the command cannot listen on exits 1:
  `codebox serve: cannot listen on <address>: <cause>`.

A harness connects with any Streamable HTTP MCP client, for example in
Claude Code's `--mcp-config`:

```json
{"mcpServers": {"codebox": {"type": "http", "url": "https://codebox.example.com/mcp", "headers": {"Authorization": "Bearer <token>"}}}}
```

### Cloning at start-up

With `--clone-url`, every command clones the repository into `--dir` before
it serves it, so a pod can start on an empty volume:

```
codebox serve --clone-url https://github.com/acme/app.git --ref main \
  --dir /work/app --git-token-file /var/run/secrets/git/token
```

- The URL must begin with `https://` and carry no user name or password;
  the token belongs in `--git-token-file`. Any other URL exits 2 with one
  line that never repeats the user information.
- `--dir` may be missing, created with its parents, or empty: a directory
  named `lost+found` alone, as a fresh volume holds, counts as empty and is
  kept. One that holds anything else exits 2 with one line naming `--dir`,
  unless it is already a clone of the URL (below).
- The clone holds every branch of the remote under `refs/remotes/origin`
  and every tag, with the token and `--git-ca-file`, and
  `refs/remotes/origin/HEAD` names the remote's default branch, the branch
  the git tools protect when `--protect` is absent.
- `--ref` is what is checked out: a branch, a tag (detached at its commit)
  or a full 40-character commit SHA (detached); by default the remote's
  default branch. `--ref` without `--clone-url` exits 2:
  `codebox <mode>: --ref: needs --clone-url`.
- **A restart** finds the clone it made: a `--dir` with a `.git` entry whose
  remote `origin` has the URL as its first URL is served as it is, without
  contacting the remote or checking out `--ref`, and the command says
  `codebox: <dir> already holds a clone of <url>; serving it as it is`.
- With `--clone-url`, `--remotes` may name `origin` only, any other name
  refused as `codebox <mode>: --remotes: the clone has no remote <name>`,
  and `--tools` is checked by name before the clone; both refusals, which
  come before the refusal of `--dir`, exit 2 before the remote is
  contacted.
- SIGINT or SIGTERM during the clone of `mcp`, `call` or `serve` stops it,
  leaves `--dir` as it was, and exits 130 or 143.

The clone writes `codebox: cloning <url> into <dir>` before and
`codebox: cloned <url> at <sha> (<ref>)` after, where `<ref>` is the branch
or tag, or `detached` for a commit. A clone that fails exits 1 with
`codebox: cloning <url> failed: <cause>`, the cause one of
`the remote cannot be reached`, `the credential was refused`,
`the remote needs a credential` and `ref <ref> does not exist`, and leaves
`--dir` holding only what it held before: what the clone wrote is removed,
and so are the directories it created.

### The audit record

Every command writes an audit on stderr, one JSON object a line, beside the
plain text lines this page quotes. Every record has `time`, `level` and
`msg`:

| `msg` | Fields | Written |
|---|---|---|
| `codebox start` | `version`, `mode`, `dir`, `tools` (the bound tool names, in order), `allow`, `protected`, `remotes` | Once what is served is built, before anything is served. |
| `session open` | `session`, `transport` (`stdio` or `http`) | When a session opens: `codebox mcp`'s one session, `stdio`; a `codebox serve` session, its `Mcp-Session-Id`. |
| `session close` | `session` | When it ends, and for `serve` also for a session still open when the command stops. |
| `tool call` | `session`, `id`, `parent`, `tool`, `duration_ms`, `ok`, and `error` for a failed call | For every call: the client's `code_mode` call (`parent` empty) and every call its script made (`parent` the `code_mode` call's `id`), refused ones included. |
| `ref change` | `session`, `tool`, `op`, `ref`, `old`, `new`, and `remote` and `forced` for a push | For every ref a git tool moves, before that call's `tool call` record. |
| `request refused` | `peer`, `reason` (level `WARN`) | For every HTTP request `codebox serve` refuses. |

- `session` is `stdio` for `codebox mcp`, the `Mcp-Session-Id` for
  `codebox serve`, and `call` for `codebox call`, which writes no session
  records; `codebox tools` writes `codebox start` alone.
- `error` is the tool's error code when it is 1 to 40 characters of `a`–`z`,
  `0`–`9` and `_`, else `other`; `blocked_by_policy` for a call the guard
  refused, and `not_run` for one that failed before it ran (an unknown tool,
  invalid arguments).
- `op` is one of `commit`, `branch_create`, `branch_delete`, `checkout`,
  `merge`, `reset`, `tag_create`, `tag_delete`, `pull` and `push`; `old` and
  `new` are full SHAs, empty for a ref that did not exist or no longer does.
- No record holds a file's contents, a script's text, a tool's arguments or
  results, an HTTP header, the bearer token or the git token.

### Flags

Flags follow the command. Each one also takes its value from the variable
`CODEBOX_` and its name upper-cased with `-` as `_` (`CODEBOX_INDEX_DIR` for
`--index-dir`) when the flag is not on the command line; a variable set to the
empty string counts as given, and the command line wins. A refusal of a value
from the environment names both, as `CODEBOX_READ_ONLY (--read-only)`.
Lists are comma-separated, each entry trimmed of spaces; an empty value is an
empty list, which is not the same as an absent flag.

| Flag | Commands | Default | Meaning |
|---|---|---|---|
| `--dir <path>` | all | the working directory | The directory to serve. One that does not exist or is not a directory exits 2 with one line naming it. |
| `--tools a,b,c` | all | every tool | Bind only the named tools into `code_mode` ([the served tool](#the-served-tool)). A name that is no tool exits 2: `codebox <mode>: --tools: names no tool <name>; the tools are <list>`. |
| `--read-only` | all | off | Bind only the tools that read. A boolean `strconv.ParseBool` reads (`--read-only=false`); any other value exits 2. With `--tools`, a tool is bound when both keep it; a selection that keeps nothing exits 2: `codebox <mode>: --tools: no tool is selected: --tools and --read-only leave nothing to bind`. |
| `--allow a,b,c` | all | no shell | The programs `execute` and `run_command` may run ([the shell](#the-shell-and-the-git-directory)). |
| `--protect a,b,c` | all | the remote default branch | The branches no git tool may move ([the git tools](#the-git-tools)). |
| `--remotes a,b,c` | all | `origin` | The remotes the git tools may use. |
| `--git-token-file <path>` | all | none | The HTTPS token sent to the remotes. Its content never appears on stderr. |
| `--git-ca-file <path>` | all | none | PEM certificates the remotes are trusted by. |
| `--author-name <name>` | all | `codebox` | The author and committer name of every commit. |
| `--author-email <email>` | all | `codebox@localhost` | The author and committer email of every commit. |
| `--script-timeout <duration>` | all | `10m` | The wall time of one script, a positive Go duration; any other value exits 2. |
| `--script-max-calls <n>` | all | `50` | The tool calls of one script, a positive integer; any other value exits 2. |
| `--index-dir <path>` | all | none | Keep the `code_search` index there, so a later process on the same directory loads it instead of building ([the stored index](codesearch.md#the-stored-index)). The command creates it when missing. One that is the served directory or lies inside it exits 2 with a line saying it must be outside; one that cannot be created or written is said once on stderr, and the process keeps a temporary index. An empty value means a temporary index. |
| `--clone-url <url>` | all | none | Clone this `https://` repository into `--dir` at start-up, unless `--dir` already holds a clone of it ([cloning](#cloning-at-start-up)). |
| `--ref <ref>` | all | the remote's default branch | What the clone checks out: a branch, a tag or a full commit SHA. Needs `--clone-url`. |
| `--request <file>` | `call` | none | The request file. |
| `--timeout <duration>` | `call` | `10m` | The bound on the call, a Go duration (`30s`, `10m`). One that does not parse or is not positive exits 2. |
| `--listen <host:port>` | `serve` | `:8080` | The address to serve on. |
| `--token-file <path>` | `serve` | `CODEBOX_TOKEN`, else none | The bearer token clients must present, the file's content trimmed. One that cannot be read or is empty exits 2. |
| `--version` | alone | | Print the version and exit 0. |

### Exit codes

| Code | When |
|---|---|
| 0 | `tools` listed `code_mode`; `call` wrote a result, whether the call succeeded or not; `mcp` ended because the client closed its end; `--version`. |
| 1 | A path codebox writes cannot be written (`codebox: <path> cannot be written: <error>`), what is served could not be built (the clone, the git tools, the index, the workspace), `serve` could not listen, or an `mcp` session ended with an error, such as a rejected frame. |
| 2 | The command line, a flag's value or the request file is refused: usage, `--dir`, a value that does not parse (a `--protect` pattern among them), `--tools`, `--allow` naming `git`, `--remotes`, `--git-token-file`, `--git-ca-file`, `--index-dir`, `--clone-url`, `--ref`, `--token-file`, `CODEBOX_TOKEN`, `--request`, `--timeout`. Stderr holds one line beginning `codebox` (or the usage, for a command line it cannot read); nothing is served and nothing is written to stdout. |
| 130, 143 | SIGINT or SIGTERM ended `mcp`, `call` or `serve`. |

### Running the image

`ghcr.io/agent-fox-dev/codebox` is a UBI 10 minimal image holding codebox
and nothing it does not need: no git, no Go, no compiler. Its entrypoint is
`codebox`, so a container's arguments are codebox's (`mcp`, `serve`, `call`,
`tools`). It runs as UID 1001, serves `/repo` (the working directory, so
`--dir` defaults to it) and keeps the index in `/var/lib/codebox/index`
(`CODEBOX_INDEX_DIR`). `/repo` and `/var/lib/codebox` belong to group 0 and
are group-writable, and the index directory is writable by every user, so the
image runs as an arbitrary UID in group 0, as OpenShift's `restricted-v2`
runs it, and as the developer under rootless Podman. Each `cmd/codebox/vX.Y.Z`
tag publishes it as `:X.Y.Z` and `:latest`, for linux/amd64 and linux/arm64.

**Claude Code on a developer's machine.** Add codebox as a stdio MCP server
whose command is Podman, with the checkout mounted at `/repo`:

```bash
podman run -i --rm --userns=keep-id -v "$PWD:/repo:Z" \
  -e CODEBOX_AUTHOR_NAME="Your Name" -e CODEBOX_AUTHOR_EMAIL=you@example.com \
  ghcr.io/agent-fox-dev/codebox mcp --dir /repo
```

`--userns=keep-id` runs codebox as your UID, so the files and objects it
writes in the checkout are yours. The model sees `code_mode` alone; turn off
Claude Code's own file and shell tools so that it is the only door. Add
`-e CODEBOX_ALLOW=go,make` (and a toolchain image, see
[the guide](guide.md#serving-a-repository-from-the-command-line)) for a shell.

**OpenShift.** The image runs unchanged under `restricted-v2`: an arbitrary
UID, group 0, no capabilities, no privilege escalation and no `HOME` of its
choosing. Mount the git credential and the bearer token from Secrets and
publish port 8080:

```yaml
containers:
  - name: codebox
    # derived from ghcr.io/agent-fox-dev/codebox with go and make added
    image: ghcr.io/acme/app-codebox:<version>
    args: [serve, --listen, ":8080", --clone-url, "https://github.com/acme/app.git",
           --ref, main, --allow, "go,make", --protect, main]
    ports:
      - containerPort: 8080
    env:
      - name: CODEBOX_TOKEN
        valueFrom: {secretKeyRef: {name: codebox, key: token}}
      - name: CODEBOX_GIT_TOKEN_FILE
        value: /run/secrets/git/token
      - {name: CODEBOX_AUTHOR_NAME, value: "Acme Agent"}
      - {name: CODEBOX_AUTHOR_EMAIL, value: agent@acme.example}
    volumeMounts:
      - {name: git, mountPath: /run/secrets/git, readOnly: true}
volumes:
  - name: git
    secret: {secretName: git-credential}
```

codebox clones `main` into `/repo` and serves; a volume mounted at `/repo`
keeps the clone across a restart, which then serves it as it is. TLS, the
Route and the Service are the platform's. A program on the allowlist can read
every file the process can, the mounted credential included.
