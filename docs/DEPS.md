# Dependency rulings

Why a third-party module is a direct dependency of AgentKit, and on what
terms. The rule since
[PRD 09](prd/09-replace-hand-rolled-code-with-libraries.md) is that a
maintained library replaces hand-rolled infrastructure when it carries the
same guarantees. [PRD 10](prd/10-cut-agentkit-down-to-the-hands.md) turned the
list into an allowlist. Each module here is one where that was decided on
purpose.

## Contents

- [The allowlist](#the-allowlist)
- [`github.com/anthropics/anthropic-sdk-go`](#githubcomanthropicsanthropic-sdk-go)
- [`github.com/OpenRouterTeam/go-sdk`](#githubcomopenrouterteamgo-sdk)
- [`github.com/ollama/ollama`](#githubcomollamaollama)
- [`go.starlark.net`](#gostarlarknet)
- [`github.com/modelcontextprotocol/go-sdk`](#githubcommodelcontextprotocolgo-sdk)
- [`github.com/tree-sitter/go-tree-sitter` and the grammar modules](#githubcomtree-sittergo-tree-sitter-and-the-grammar-modules)
- [`github.com/bmatcuk/doublestar/v4`](#githubcombmatcukdoublestarv4)
- [`github.com/pelletier/go-toml/v2`](#githubcompelletiergo-tomlv2)
- [`golang.org/x/oauth2`](#golangorgxoauth2)
- [`github.com/aws/aws-sdk-go-v2`](#githubcomawsaws-sdk-go-v2)
- [Rejected](#rejected)

## The allowlist

The table below lists the root module's approved direct dependencies, and,
marked so, those of the nested `gittools` module. A pull
request that adds a direct requirement to a `go.mod` adds its row here, with
the reason, and is reviewed against it; no test enforces the list. An entry
ending in `/` approves every module under that path.

| Module | For |
|---|---|
| `github.com/anthropics/anthropic-sdk-go` | the Anthropic wire: transport, auth, retries, stream framing |
| `github.com/OpenRouterTeam/go-sdk` | the OpenRouter wire (`provider/openrouter`): client, authentication, server URL, sending, SSE framing |
| `github.com/ollama/ollama` | the Ollama wire (`provider/ollama`): Ollama's own client and request and response types for its native `/api/chat` API |
| `go.starlark.net` | code mode's sandboxed Starlark runtime |
| `github.com/go-git/go-git/v5` | the git tools (`gittools` module only): a pure-Go git, so no git binary is needed |
| `github.com/sergi/go-diff` | the line diff of the git tools' working-tree and index patches (`gittools` module only), the one go-git itself uses |
| `github.com/modelcontextprotocol/go-sdk` | the MCP client and pool, and the MCP server of the `mcpserve` module |
| `github.com/tree-sitter/…`, `github.com/tree-sitter-grammars/…` | tree-sitter outlines: the runtime and its grammar modules |
| `github.com/bmatcuk/doublestar/v4` | glob matching in `tools.MatchGlob` and in `workspace`'s ignore engine |
| `github.com/pelletier/go-toml/v2` | TOML parsing for MCP configuration (`internal/toml`) |
| `golang.org/x/oauth2` | Google credentials for the Vertex AI deployment |
| `github.com/aws/aws-sdk-go-v2`, `github.com/aws/aws-sdk-go-v2/…` | AWS configuration and credentials for the Bedrock deployment |

Adding a direct dependency means adding it there, with its reason, and a
ruling here. The same list covers the nested `mcpserve` module (spec 23),
which adds no module: it requires only the root module and
the MCP Go SDK directly, the SDK at the version the root requires, and its
graph holds nothing the root module's lacks. It covers the nested
`cmd/codebox` module too, which adds no third-party module of its own: it
requires the root, codesearch, mcpserve and gittools modules directly,
`github.com/go-git/go-git/v5` v5.19.3, the version gittools requires, which
it imports to clone the repository at start-up and its tests to build their
repository fixtures, and `github.com/modelcontextprotocol/go-sdk` at the
version mcpserve requires, which only its tests import, as the HTTP client
of `codebox serve`. The
`codesearch` module is separate and not covered: its zoekt graph stays out of
the root module's, and `cmd/codebox` carries it as codesearch does, and the
gittools graph likewise.
The `gittools` module is separate too. It requires the root module,
`github.com/go-git/go-git/v5` v5.19.3 and `github.com/sergi/go-diff` (the
diff go-git uses, for the working-tree and index patches) directly: go-git is a pure-Go git
implementation, so the git tools need no git binary in the machine or the
container that runs them, and it brings a graph of its own (ssh, crypto, diff
and file-system packages) that a nested module keeps out of the root's, so
only an embedder that imports `gittools` pays for it.

## `github.com/anthropics/anthropic-sdk-go`

**Used by.** `provider/anthropic`, for every request.

**Version.** `v2.17.0`, pinned and moved deliberately. The module path is
`github.com/anthropics/anthropic-sdk-go/v2`. Version 2 is the major that sends
API version `2026-10-21`: it answers 400 to `temperature` and `top_p` on every
model, so the provider sends neither, and an API key travels as
`Authorization: Bearer`, not `X-Api-Key`. Bedrock takes that API version only
for Claude 4.7 and later, so a Bedrock request for an older model carries
`bedrock-2023-05-31` in its body, which the SDK leaves in place.

**Why this module.** It owns what a hand-rolled wire had to: the HTTP
transport, retries with `Retry-After`, SSE framing, and the Vertex AI request
rewriting and OAuth. AgentKit still writes the request body itself and sends
it through the client (`option.WithRequestBody`), because the SDK's request
types re-encode a replayed `tool_use` input and its bytes must reach the wire
as the model wrote them.

**What is pulled in.** The Vertex option brings `golang.org/x/oauth2` and
Google's API transport; the module also requires the AWS SDK for its Bedrock
option. Since version 2 the SDK's root package imports the OpenTelemetry API
(`go.opentelemetry.io/otel` `v1.33.0`, with its `metric` and `trace` modules
and `go.opentelemetry.io/auto/sdk`) for its tracing support, so those are
linked into `provider/anthropic`; with no tracer provider configured they do
nothing.

## `github.com/OpenRouterTeam/go-sdk`

**Used by.** `provider/openrouter`, for every request, and by nothing else in
any module.

**Version.** `v0.9.66`, pinned and moved deliberately. It is a beta 0.x SDK
generated by Speakeasy, so a minor version can change a type without notice;
an upgrade is a reviewed change that re-reads the request, stream and error
types.

**Why this module.** It is the vendor's own SDK for OpenRouter's native Chat
Completions API, which is what [PRD 14](prd/14-run-the-agent-on-anthropic-openrouter-or-ollama.md)
asks for: no compatibility endpoint, and no other vendor's SDK pointed at
OpenRouter. It owns the HTTP client, the `Authorization: Bearer` header, the
server URL and the SSE framing.

**What AgentKit still owns.**

- *Retries.* The provider runs its own retry loop and turns the SDK's off
  (`retry.Config{Strategy: "none"}`). The SDK's default retries 5xx only, not
  429, and backs off for up to an hour; it cannot see an error chunk inside a
  200 stream; and its typed errors (`*sdkerrors.TooManyRequestsResponseError`
  and the like) carry neither the HTTP status nor `Retry-After`. One loop
  handles both kinds of 429 and 5xx the same way and ends within a bounded time.
- *The request body.* The SDK's request types re-encode what must reach the
  wire as written: a tool's `parameters` is a `map[string]any`, which loses
  property order, and `reasoning_details` is a typed union that drops fields it
  does not model. AgentKit writes the body itself and the SDK sends it, through
  the `HTTPClient` the provider hands the SDK (`WithClient`), the way
  `provider/anthropic` sends its body through `option.WithRequestBody`. That
  client also records each response's status, `Retry-After` and error body for
  the retry loop. The rules the provider follows where the SDK differs from what its spec
  assumed are in [ADR 03](adr/03-follow-the-vendor-sdks-and-wires-where-the-specs-disagree.md).

**What is pulled in.** `go mod why -m` reports these modules for the root
module:

| Module | Version | Why |
|---|---|---|
| `github.com/spyzhov/ajson` | `v0.8.0` | required by the SDK's root package, so linked into `provider/openrouter` |
| `github.com/stretchr/testify` | `v1.11.1` → `v1.12.1` | not linked: the Anthropic SDK's tests import it. The SDK requires `v1.12.1`, so minimum version selection raises it |
| `go.yaml.in/yaml/v3` | `v3.0.5` | not linked: `testify` `v1.12.1` requires it |

No other version moved. Importing the SDK's root package
links the whole of its API surface, not only `Chat`.

## `github.com/ollama/ollama`

**Used by.** `provider/ollama`, for every request: it imports the module's
`api` package and nothing else of it.

**Version.** `v0.40.7`, pinned and moved deliberately. It is the version whose
tool calls carry ids and whose final chunk carries `prompt_eval_cached_count`,
both of which the provider relies on. An upgrade is a reviewed change that
re-reads the `api` types.

**Why this module.** It is Ollama's own client and types for the native
`/api/chat` API, which is what [PRD 14](prd/14-run-the-agent-on-anthropic-openrouter-or-ollama.md)
asks for: not Ollama's OpenAI-compatible or Anthropic-compatible endpoints, and
no other vendor's SDK pointed at Ollama. It owns the HTTP request, the NDJSON
line framing, the typed request and response, the insertion-ordered map of a
tool call's arguments and the `think` value.

**What AgentKit still owns.**

- *The host.* `api.ClientFromEnvironment` is not used: it reads `OLLAMA_HOST`
  from the process environment through `envconfig`, which bypasses
  `Options.Env` and `Options.Getenv` and breaks test isolation. The provider
  resolves the host itself by the CLI's rules and builds the client with
  `api.NewClient`.
- *The credential rule.* The provider sends none. The SDK has a signing path of
  its own: when `OLLAMA_AUTH` is set in the process environment, or the host
  is `ollama.com`, it reads `~/.ollama/id_ed25519`, adds an `Authorization`
  header and a `ts` query parameter, and fails the request before it is sent if
  the key is missing. The provider refuses `ollama.com`, and its transport
  deletes `Authorization` beneath the SDK; it cannot stop the SDK reading the
  variable or the key file, or the `ts` parameter, which the server receives.
- *Error status.* `Client.Chat` checks a status only on the lines of the body,
  so a 404, 5xx or 401 with an empty body returns `nil` with no chunk; a 401
  is an `api.AuthorizationError`, not an `api.StatusError`. The transport
  records each response's status so the provider can tell those from a
  truncated stream. The rules the provider follows where the API differs from what its spec
  assumed are in [ADR 03](adr/03-follow-the-vendor-sdks-and-wires-where-the-specs-disagree.md).

**What is pulled in.** `go list -deps ./provider/ollama` reaches these
non-standard modules besides the Ollama module itself (`api`, `auth`,
`envconfig`, `format`, `internal/orderedmap`, `types/model`, `version`):

| Module | Version | Why |
|---|---|---|
| `github.com/google/uuid` | `v1.6.0` | linked by `api` |
| `golang.org/x/crypto` | `v0.43.0` | `ssh`, linked by `auth` for the signing path above |
| `github.com/wk8/go-ordered-map/v2` | `v2.1.8` | the ordered map behind `ToolCallFunctionArguments` and `ToolPropertiesMap` |
| `github.com/bahlo/generic-list-go` | `v0.2.0` | required by `go-ordered-map`; already in the graph |
| `github.com/buger/jsonparser`, `github.com/mailru/easyjson` | `v1.1.2`, `v0.7.7` | required by `go-ordered-map` |
| `gopkg.in/yaml.v3` | `v3.0.1` | linked by `go-ordered-map` |

`go list -m all` grows by 64 lines (123 to 187): the Ollama module's own
`go.mod` names a server, a terminal UI and a database driver (`gin`,
`bubbletea`, `cobra`, `go-sqlite3` and their requirements), none of whose
packages `api` imports, so none is compiled in. Minimum version selection
raises `golang.org/x/crypto` to `v0.43.0`, `golang.org/x/exp` to
`v0.0.0-20250218142911-aa4b98e5adaa`, `golang.org/x/mod` to `v0.30.0`,
`golang.org/x/net` to `v0.46.0` and `golang.org/x/text` to `v0.30.0`, each
required by the Ollama module, and `gopkg.in/check.v1` to
`v1.0.0-20201130134442-10cb98267c6c`. `check.v1`, `github.com/kr/pretty` and
`github.com/rogpeppe/go-internal` are reached only through `gopkg.in/yaml.v3`'s
tests (`go mod why`), so they are not linked. The root `go.mod` lists 7 new
indirect lines and `go.sum` gains 35 and drops 6.

`mcpserve` raises the same three `x/*` versions the root does.

**The root package imports both providers (spec 29).** `agentkit.Resolve`
builds the OpenRouter and Ollama clients, so every module that imports the root
package compiles both SDKs. Go refuses that build (`go: updates to go.mod
needed`) unless the module lists the modules providing the packages, so
`mcpserve` gained seven `// indirect` lines (the two SDKs, `ajson`,
`easyjson`, `go-ordered-map`, `google/uuid` and `yaml.v3`) and their `go.sum`
hashes. The root module's `go.mod` does not change.

**The SDK's line limit.** `Client.Chat` reads the response with a
`bufio.Scanner` whose largest line is 8,000,000 bytes (`maxBufferSize =
8 * format.MegaByte`, a megabyte being 1,000,000 here) and allocates that
buffer for each call. The 512 KB limit PRD 09 recorded does not apply to
`v0.40.7`; either limit is out of reach of a 32,768-token output cap, whose
longest line is one chunk.

## `go.starlark.net`

**Used by.** `codemode`, the tool that runs model-written scripts. Nothing
else imports it.

**Version.** `v0.0.0-20261005163335-bcb1a1a55bf9`. The module publishes
pseudo-versions only; there are no tagged releases to pin to.

**Why this module.** A code-mode script is written by a model and runs inside
the host process, so the interpreter has to be safe to run without trusting
the script:

- **No host I/O of its own.** Starlark has no file, network, environment,
  process or clock primitives. A script can reach only the builtins the host
  passes in, and `codemode` passes in the bound tools and three helpers.
  Module loading goes through a host hook, which `codemode` sets to refuse
  every module.
- **A step budget.** `Thread.SetMaxExecutionSteps` counts execution steps and
  cancels the thread when the budget is spent. A runaway loop therefore ends
  as `step_limit_exceeded` rather than by burning a CPU until the wall-time
  limit fires.
- **Cancellable.** `Thread.Cancel` stops a running script from another
  goroutine, which is how the wall-time limit and a cancelled run stop one.
- **Deterministic and pure Go.** There is no cgo and no background
  goroutines, and it builds for every target `internal/policy` builds.
- **A language models write.** It is a Python dialect. The tool's description
  spells out what differs (no exceptions, no imports, no classes).

**What is pulled in.** `codemode` imports `go.starlark.net/starlark`, and that
brings in `syntax`, `resolve` and two internal packages. The module's REPL
dependencies (`chzyer/readline`, `x/term`) and its protobuf support are not
imported.

**Alternatives considered.** An embedded JavaScript engine is larger, has
ambient capabilities to remove rather than none to add, and has no step
counter. A WebAssembly sandbox would need a compiler for the model's language
as well.

## `github.com/modelcontextprotocol/go-sdk`

**Used by.** `mcp`, and the nested `mcpserve` module, which serves a runner's
tools with the SDK's server and its Streamable HTTP handler (and the `mcp` and
`codemode` examples, which serve a tool from the SDK's in-process server).

**Version.** `v1.8.0`.

**Why this module.** It is the official MCP Go SDK. It owns the protocol:
JSON-RPC framing, the stdio, Streamable HTTP and HTTP+SSE transports, and
version negotiation, so one client talks to servers on current and older
protocol revisions. It replaced about 4,000 lines of hand-rolled protocol code
(PRD 09 step 1). What it does not do, `mcp` adds around it: process-group
kill, respawn of a dead server, the result cap and call limit, `${VAR}`
resolution, and strict `wire` checks on every inbound frame and body, because
the SDK alone accepts duplicate keys.

**What is pulled in.** `github.com/google/jsonschema-go`,
`github.com/yosida95/uritemplate/v3`, `github.com/segmentio/encoding`,
`golang.org/x/oauth2` and a few `golang.org/x` modules.

## `github.com/tree-sitter/go-tree-sitter` and the grammar modules

**Used by.** `outline/treesitter.go`, which is `//go:build cgo`. The
`find_references` comment and string masks come from the same grammars.

**Version.** `go-tree-sitter v0.25.0`; one module per grammar: bash, C, C#,
C++, Java, JavaScript, PHP, Python, Ruby, Rust, Scala and TypeScript under
`github.com/tree-sitter/`, Kotlin and Lua under
`github.com/tree-sitter-grammars/`.

**Why this module.** It is the official Go binding. Each grammar's tags query
gives real declarations with real line ranges, which the regex and ctags
backends it replaced (PRD 09 step 3) could not, and it removed the dependency
on an external `ctags` binary. It is the only cgo code in the module; without
cgo, `outline` falls back to `go/ast` for Go and `none` for everything else,
and `internal/policy` builds both.

**What is pulled in.** `github.com/mattn/go-pointer`, and the C sources of
each grammar. Each grammar adds to the binary size.

## `github.com/bmatcuk/doublestar/v4`

**Used by.** `tools/glob.go` (`find_files`) and `workspace/glob.go` (the ignore engine, which keeps
its own error-tolerant wrapper because `workspace` imports nothing of the module but the leaf `internal/pathutil`).

**Version.** `v4.10.2`.

**Why this module.** It matches `**` with backtracking and handles character
classes and escapes the way gitignore needs. AgentKit keeps smart-case and
bare-pattern basename matching as a thin wrapper over `doublestar.Match`
(PRD 09 step 4).

**What is pulled in.** Nothing; it has no dependencies.

## `github.com/pelletier/go-toml/v2`

**Used by.** `internal/toml`, whose one caller is `mcp.ParseConfig`.

**Version.** `v2.4.3`, pinned: `internal/toml` uses the `unstable` package,
which is outside semver.

**Why this module.** Its `unstable` parser exposes the parse tree with
positions, so diagnostics keep their line numbers and a duplicate key can warn
with the last value winning, which a decode-into-struct library cannot. A
small adapter folds the tree into an ordered `Table` (PRD 09 step 4).

**What is pulled in.** Nothing.

## `golang.org/x/oauth2`

**Used by.** `provider/anthropic` (`resolve.go`, `stream.go`):
`oauth2.TokenSource` for `Options.VertexTokenSource`, a static token from
`ANTHROPIC_AUTH_TOKEN`, and `golang.org/x/oauth2/google` for Application
Default Credentials.

**Version.** `v0.35.0`.

**Why this module.** The SDK's Vertex option takes `*google.Credentials`, so
the provider has to name these types to supply credentials itself and to
defer the Application Default Credentials lookup to the first request.

**What is pulled in.** `cloud.google.com/go/compute/metadata`. The SDK's
Vertex option already requires the module; importing it directly adds
nothing.

## `github.com/aws/aws-sdk-go-v2`

**Used by.** `provider/anthropic/resolve.go`, for the Bedrock deployment:
`aws.Config`, static keys from `credentials`, and `config.LoadDefaultConfig`
for the AWS credential chain.

**Version.** `aws-sdk-go-v2 v1.38.0`, `config v1.27.27`,
`credentials v1.17.27`.

**Why this module.** The SDK's Bedrock option takes an `aws.Config`. Building
it from the environment, shared files or instance roles is the AWS SDK's job;
re-implementing SigV4 credentials would be neither smaller nor safer.

**What is pulled in.** `github.com/aws/smithy-go` and the AWS SDK's internal,
SSO, SSO-OIDC and STS modules, which `config` needs for the credential chain.

## Rejected

PRD 09 §4 records libraries that were considered and rejected, so they are not
re-proposed without new information. Its `provider/*` row (vendor SDKs) was
reversed by PRD 10 for the one wire that remained, which runs on
`github.com/anthropics/anthropic-sdk-go`, and by PRD 14 for two more, the
OpenRouter wire on `github.com/OpenRouterTeam/go-sdk` and the Ollama wire on
`github.com/ollama/ollama`; every other ruling stands. Some rows
name code that has since been deleted; they are kept as the record.

| Area | Candidate | Why not |
|---|---|---|
| Provider argument salvage | JSON-repair libraries | They close a truncated string; salvage drops the incomplete member, so `{"path":"/etc/pas` never becomes a valid call. |
| Provider transport retry | `cenkalti/backoff`, `go-retryablehttp` | The code was the header policy, not the curve; savings under 60 lines. (The transport is now the SDK's.) |
| Provider SSE / NDJSON readers | `r3labs/sse`, `launchdarkly/eventsource` | They reconnect and replay `Last-Event-ID`, which the streaming contract forbids. |
| Provider credentials | `oauth2.ReuseTokenSource`, `singleflight` | The store was a read-modify-write with a re-check under lock, not a token cache. (Deleted with the store.) |
| `schema/` | `santhosh-tekuri/jsonschema`, `google/jsonschema-go`, `invopop/jsonschema` | Only about 300 lines of validation are replaceable; the ordered value type, `StrictSubset`, null deletion, coercion and model-facing error hints stay. Revisit only if `$ref` or `format` become requirements (`pattern` is now validated, with the standard library's `regexp`). |
| `jsonx/` (now `schema.Parse`) | `wk8/go-ordered-map` | Replaces only the object case of a closed value tree. |
| `session/` (deleted) | SQLite, bbolt | The JSONL format was the contract; a database adds locking and migrations. |
| `tools/ref_gotypes.go` | `golang.org/x/tools/go/packages` | Needs the `go` tool on PATH and the network, inherits the environment, and type-checking dependencies blows the 2 s budget. |
| `workspace/walk.go` | `charlievieth/fastwalk` | Parallel and unordered; callers need lexical order and the ignore engine needs parent before child. |
| `guard/guard.go` | `mvdan.cc/sh/v3/syntax` | Saves about 50 lines; the over-conservative scanner is easy to audit. Revisit if false rejections become a complaint. |
| Token estimate (compaction, deleted) | `pkoukk/tiktoken-go` | OpenAI's tokenizer is wrong for Claude and embeds about 1 MB. |
| `tools/edit.go` | go-diff, difflib, udiff | It does exact and folded matching, not diffing. |
| Middleware LRU (deleted) | `hashicorp/golang-lru/v2` | About 40 lines saved for a module; `container/list` fixed the same problem. |
| `tools/fold.go` | `x/text/unicode/norm` | NFKC does not fold smart quotes to ASCII. |
| `workspace/ignore.go` matcher | go-git `plumbing/format/gitignore` | Matches segments with `filepath.Match`, so `[!x]` stops negating and `**` does not backtrack; and it pulls go-git, go-billy and gcfg into the root. |
| Swift outline | `alex-pinkus/tree-sitter-swift` | Its Go module is an untagged commit whose test imports a path that does not exist, so `go mod tidy` fails for every importer. |
| `outline/lang.go` | `go-enry/go-enry/v2` | The extension table encodes deliberate per-backend exclusions. |
| Tracing | OpenTelemetry | The tracer was an interface already; an adapter adds code. (Deleted; the event stream replaces it.) |
