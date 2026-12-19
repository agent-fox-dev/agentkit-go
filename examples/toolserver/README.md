# toolserver: a directory served by codebox

`codebox` serves one directory, a git repository, to a model through code
mode alone: one tool, `code_mode`, whose Starlark scripts call AgentKit's file
tools, `code_search` and the git tools. A harness that speaks MCP (Claude
Code, Pi) or a relay that can only start a process can use it without writing
Go. This example builds the command and drives it both ways on a sample
project. It runs offline, with no API key.

## Run it

The example is its own Go module.

```bash
cd examples/toolserver && go run .
```

It prints:

```
codebox serves code_mode
session: code_search for needle found a.go
session: after edit_file, code_search for fresh_marker found b.go
session: closed; codebox exited 0
call: code_mode read 3 files
call: an unknown tool is a result too: ok=false error=unknown_tool
toolserver example completed successfully
```

## What it does

1. Builds `codebox`, which this module declares as a tool
   (`tool github.com/agent-fox-dev/agentkit-go/cmd/codebox` in `go.mod`),
   into a temporary directory, and writes the sample project beside it.
2. Lists what is served with `codebox tools --dir <sample>`: `code_mode`
   alone, the JSON a relay answers `tools/list` from. Its description
   declares each tool a script can call.
3. Starts `codebox mcp --dir <sample>` and connects AgentKit's MCP client to
   its stdin and stdout, as a harness does with an MCP server it starts. One
   `code_mode` script searches, edits a file with `edit_file`, searches again
   and finds the edit; then the client closes the session.
4. Makes single calls with `codebox call --dir <sample> --request <file>`, one
   process each: a `code_mode` script that reads three files at once, and a
   tool name that is not served, which is a result (`unknown_tool`) and not a
   failed process.

The sample project is not a git repository, so `codebox` says on stderr that
the git tools answer `not_a_repository`; the example discards stderr. On a
platform where `code_search` is not available, the example says so and runs
the rest.

## Further reading

- [`docs/cli.md`](../../docs/cli.md): every subcommand, flag, environment
  variable and exit code of `codebox`.
- [`docs/guide.md`](../../docs/guide.md): serving a repository to another
  harness.
