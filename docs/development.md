# Development

How to build, test and change AgentKit. For how the code is organised inside,
read [architecture.md](architecture.md); for publishing, read
[releasing.md](releasing.md).

## Contents

- [Prerequisites](#prerequisites)
- [Repository layout](#repository-layout)
- [Modules](#modules)
- [Make targets](#make-targets)
- [The quality gate](#the-quality-gate)
- [Tests](#tests)
  - [Live provider tests](#live-provider-tests)
  - [Other opt-in tests](#other-opt-in-tests)
- [Generated files](#generated-files)
- [Workflow](#workflow)
- [Writing documentation](#writing-documentation)

## Prerequisites

| Tool | Needed for |
|---|---|
| Go 1.27 or later | Everything. Every `go.mod` says `go 1.27`. |
| `make` | The targets below. |
| A C compiler (cgo) | Optional: tree-sitter outlines for non-Go languages. Without cgo every package still builds, and those languages have no outline. |
| `golangci-lint` | Optional: `make lint` skips it when it is not installed. Configuration is in `.golangci.yml`. |

No API key and no network access are needed for `make check`: every test that
talks to a model uses a scripted provider or a local fake of the vendor's API.

## Repository layout

```
*.go                    the root package: the agent loop (agentkit.Config, agentkit.New)
runner/                 the runner (runner.Toolset, runner.New): tool calls with no model
output/                 the bounded output buffer the tools and code mode share
core/ schema/ wire/     shared types, JSON Schema values, bounded parsing of untrusted JSON
provider/               the anthropic, openrouter, ollama and faux providers
catalog/                the embedded model catalog and its tiers
workspace/              containment, ignore rules and the directory walk
tools/ guard/ outline/  the built-in tools, the shell guard, source outlines
codemode/ mcp/ prompt/  code mode, the MCP client pool, system prompt assembly
mcpserve/               nested module: serving a Runner's tools over MCP
cmd/codebox/            nested module: the codebox command
codesearch/             nested module: zoekt-backed code search
gittools/               nested module: the git tools on go-git
examples/               runnable examples (indexedsearch and toolserver are nested modules)
internal/               test-only packages: build gates, conformance suites, helpers
testdata/               golden files and fixtures
docs/                   documentation; docs/generated/ is generated
.specs/                 specifications to implement; .specs/archive/ holds old ones
```

Tests live next to the code as `*_test.go`.

## Modules

The root module is `github.com/agent-fox-dev/agentkit-go`. Parts with heavy
dependencies are nested modules, so an embedder that does not use them does
not link their dependencies:

| Module | Path |
|---|---|
| root | `.` |
| code search | `codesearch` |
| git tools | `gittools` |
| MCP serving | `mcpserve` |
| the `codebox` command | `cmd/codebox` |
| examples with their own module | `examples/indexedsearch`, `examples/toolserver` |

Each nested module requires its siblings through `replace` directives, so a
checkout always builds against itself. The list lives in `MODULES` in the
`Makefile`; `make test`, `make vet`, `make lint`, `make build` and `make tidy`
run in each of them. The fetch, pull and push tests of `gittools` serve a
bare repository with `git http-backend` behind a local TLS server, so they need
git on `PATH`; without it they skip.

## Make targets

`make help` lists them all.

| Target | Does |
|---|---|
| `make check` | `fmt`, `vet`, `lint` and `test-short`: the fast check. Run it before every commit. |
| `make check-release` | `fmt`, `vet`, `lint` and the full `test`, slow gates included. Run by a maintainer before a release or merge; the cross-target builds take several minutes. |
| `make test-short` | `go test -short ./...` in every module. |
| `make test` | `go test ./...` in every module, including the slow gates (the cross-target builds and vet, the host cgo build). |
| `make test-image` | Every test of `cmd/codebox` without `-short` and with the image tests on: builds the codebox image from `containers/codebox/Containerfile` with Podman and runs it. Needs Podman and the network; up to 45 minutes. |
| `make build` | `go build ./...` in every module. |
| `make coverage` | The root module's tests with a coverage report. |
| `make fmt` | `gofmt -l -w .` |
| `make vet` | `go vet` in every module. |
| `make lint` | `golangci-lint` in every module; skipped when not installed. |
| `make tidy` | `go mod tidy` in every module. |
| `make doc` | Regenerate the package reference in `docs/generated/`. |
| `make clean` | Remove `build/` and the coverage profile. |
| `make provider-live-test` | One real tool loop on each provider you have credentials for. Costs money. |

Only `check`, `check-release` and their parts run in the default gates; the
live target and `make test-image` are opt-in. The image tests skip unless
`AGENTKIT_IMAGE_TESTS=1` is set and `podman` is on `PATH`, under `-short`, and
when the repository root's `.git` is not a directory (a linked worktree, whose
`.git` file points outside the build context).

## The quality gate

`make check` is the gate for every change: formatting, vet, lint and the short
tests of every module. While you work, narrow runs are fine:

```bash
go test ./tools/...                      # one package of the root module
(cd codesearch && go test ./...)         # a nested module
go test -short -run TestNewRunner .      # tests by name
```

`make check-release` adds the slow gates in `internal/policy`: the
cross-target build and vet of every module in `MODULES` (linux/amd64,
linux/arm64, darwin/arm64 and windows/amd64 with cgo off) and the host build
with cgo on. It is a manual step for maintainers before a release or a merge;
contributors and coding agents run `make check` only.

One gate in `internal/policy` runs in `make check` too, because it takes
seconds and nothing else would notice the regression:
`TestToolsOnlyPackagesLinkNoGrammarAndNoProvider`. It lists, with cgo enabled,
everything that `runner`, `codemode`, `core`, `schema` and `guard` of the root
module and `mcpserve` in its own module import, and fails when one of them
reaches a tree-sitter package, the root package, a package under `provider/`,
or a package of `anthropic-sdk-go`, `OpenRouterTeam/go-sdk`, `ollama/ollama`,
`github.com/aws/` or `cloud.google.com/`. Then it builds those packages with
`CGO_ENABLED=0`. A failure is one line per forbidden package, with the
shortest chain of imports that leads to it:

```
…/mcpserve depends on github.com/agent-fox-dev/agentkit-go: …/mcpserve -> github.com/agent-fox-dev/agentkit-go
```

The package before the last arrow is the one that brought it in: remove that
import, or move what it needs into a package a tools-only program may link
([ADR 10](adr/10-keep-the-runner-and-the-output-buffer-free-of-cgo-and-providers.md)).

The direct-dependency allowlist ([DEPS.md](DEPS.md)), the rule that only the
nested `mcpserve` module opens a listening socket, and the exported API of the
public packages are kept by review, not by tests: a change to any of them is
made on purpose and named in its pull request.

## Tests

- Tests sit beside their package, one file per area of the code, each test
  named for the behaviour it checks; see **Tests and Spec Traceability** in
  [`.specs/steering.md`](../.specs/steering.md).
- `internal/testutil` holds the helpers many packages' tests share: file trees,
  a git environment that ignores the machine's configuration, polling with a
  deadline, JSON and golden files, the repository root, `go run` with a
  controlled environment, and `GitServer`: a bare repository served over
  HTTPS by `git http-backend`, pushes included, behind a token and a CA it
  makes for `127.0.0.1`, which skips the test when `git` is not on PATH. It
  imports only the standard library, so the nested modules' tests use it
  too. `internal/testkit` holds the scripted provider and tool
  doubles over `core`.
- `provider/faux` scripts a model offline; the root tests and the examples run
  against it.
- `testdata/golden/` holds the exact request bodies sent to Anthropic. It pins
  regressions, not the vendor's behaviour.
- `internal/toolconformance` holds the table of cases every built-in tool must
  pass, which the `tools` tests run against `tools.For`.

Each provider package tests its wire against a fake of its vendor's API on a
loopback test server (`provider/anthropic`, `provider/openrouter`,
`provider/ollama`); none of them reads the process environment or a real key.

### Live provider tests

`make provider-live-test` runs one real tool loop on each provider whose
prerequisites are present. It is

```bash
AGENTKIT_LIVE=1 go test -count=1 -v -timeout 30m -run TestLive ./internal/providerconformance
```

and no other target runs it. `TestLive` skips under `-short` and unless
`AGENTKIT_LIVE` is exactly `1`, so having a key or a running Ollama server
never starts a paid run by accident. Each provider is a subtest that skips,
naming what is missing, unless:

| Provider | Prerequisites |
|---|---|
| `anthropic` | `anthropic.Resolve` accepts the process environment: the direct API, Vertex AI or Bedrock. |
| `openrouter` | `OPENROUTER_API_KEY` is set. |
| `ollama` | An Ollama server answers at `OLLAMA_HOST` (or the default) within 2 seconds and has the `STANDARD` tier's model. |

A ready subtest writes a file holding a random word into a temporary
workspace and asks the `STANDARD` tier to read it with `read_file` and answer
with the word, within 6 turns, $0.50 and 10 minutes. It checks the answer, the
resolved provider, model and effort, the token counts and the cost (positive
on `anthropic` and `openrouter`, zero on `ollama`), and logs them.

### Other opt-in tests

| Variable | Turns on |
|---|---|
| `AGENTKIT_BASH_DIFF=1` | `TestCommandsAgainstBash`: checks the shell guard's reading of command lines against a real `bash`. |

## Generated files

Some files are generated and committed. Never edit them by hand:

| Files | Regenerate with | When |
|---|---|---|
| `docs/generated/*.txt` | `make doc` | An exported identifier or a package doc comment changes. |

## Workflow

- Branch from `main` as `feature/<descriptive-name>`; never commit to `main`.
- Use conventional commits: `feat:`, `fix:`, `refactor:`, `docs:`, `test:`,
  `chore:`.
- One coherent change per branch. Run `make check` before committing, then
  push and open a pull request.
- New work starts from a specification in `.specs/NN_name/` (`prd.md`,
  `requirements.json`, `test_spec.json`, `tasks.json`). Product requirements
  live in `docs/prd/`, and the decisions the code follows, where it differs
  from a spec among them, in the ADRs under [`docs/adr/`](adr/).
- Coding agents also follow [`AGENTS.md`](../AGENTS.md) and
  [`.specs/steering.md`](../.specs/steering.md).

## Writing documentation

The documentation rules are in the **Documentation Style** section of
[`.specs/steering.md`](../.specs/steering.md). In short: a README explains
what the thing is and the problem it solves, shows a short example, and points
to further documentation; implementation details belong in `docs/`; and a
long reference document opens with a contents index. When a change touches
the public API, a command, a configuration option or the architecture, update
[api.md](api.md), [cli.md](cli.md), [configuration.md](configuration.md) or
[architecture.md](architecture.md) in the same change.
