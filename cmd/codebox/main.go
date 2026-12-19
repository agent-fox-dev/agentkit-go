// Command codebox serves one directory, a git repository, to a model through
// code mode, to a harness or a relay that runs beside it: one tool, code_mode,
// whose scripts call AgentKit's file tools, code_search and the git tools, and
// the shell only when --allow names the programs it may run.
//
//	codebox mcp   [flags]   one MCP session on stdin and stdout
//	codebox serve [flags]   MCP sessions over Streamable HTTP, one at a time
//	codebox call  [flags]   one call read from a request file
//	codebox tools [flags]   the served tool definition as JSON
//	codebox --version
//
// Every flag also takes its value from the variable CODEBOX_ and its name
// upper-cased, - as _ (CODEBOX_INDEX_DIR for --index-dir); a flag on the
// command line wins. It serves tools; it never calls a model. See docs/cli.md.
package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"runtime/debug"

	"github.com/agent-fox-dev/agentkit-go/internal/buildver"
)

func main() {
	// zoekt reports its shards through the standard logger; stderr carries
	// the command's own lines and the MCP server's log.
	log.SetOutput(io.Discard)
	os.Exit(runMain(os.Args[1:], os.Stdout, os.Stderr))
}

const usage = `usage: codebox <command> [flags]

commands:
  mcp     serve one MCP session on stdin and stdout
  serve   serve MCP sessions over Streamable HTTP
  call    make one call read from --request <file>
  tools   print the served tool definition, code_mode's, as a JSON array

  codebox --version prints the version.

flags of every command, each also read from CODEBOX_<NAME> (CODEBOX_ALLOW for
--allow) when the command line does not give it:
  --dir <path>               the directory to serve (default: the working directory)
  --tools a,b,c              bind only the named tools into code_mode
  --read-only                bind only the tools that read: no write_file,
                             edit_file, execute, run_command or git tool that writes
  --index-dir <path>         keep the code_search index there for later processes
                             (default: a temporary index)
  --allow a,b,c              the programs the shell may run (default: no shell)
  --protect a,b,c            the branches no git tool may move (glob patterns)
  --remotes a,b,c            the remotes the git tools may use (default: origin)
  --git-token-file <path>    the HTTPS token sent to the remotes
  --git-ca-file <path>       PEM certificates the remotes are trusted by
  --author-name <name>       the author of every commit
  --author-email <email>     the author's email
  --script-timeout <d>       the bound on one script's wall time (default 10m)
  --script-max-calls <n>     the bound on one script's tool calls (default 50)
  --clone-url <url>          clone this https:// repository into --dir at start-up,
                             unless --dir already holds a clone of it
  --ref <branch|tag|sha>     what the clone checks out (default: the remote's
                             default branch)

flags of call:
  --request <file>       the request file: {"name": string, "input": object}
  --timeout <duration>   the bound on the call (default 10m)

flags of serve:
  --listen <host:port>   the address to serve /mcp on (default :8080)
  --token-file <path>    the bearer token every request must carry
                         (default: CODEBOX_TOKEN, else no token)
`

// errUsage is a command line the command cannot read; it prints the usage and
// exits 2.
var errUsage = errors.New("usage")

// runMain runs the command with args and returns its exit status.
func runMain(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "--version" || args[0] == "-version") {
		fmt.Fprintln(stdout, versionFrom(buildInfo()))
		return 0
	}
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "tools":
		return runTools(args[1:], stdout, stderr)
	case "call":
		return runCall(args[1:], stdout, stderr)
	case "mcp":
		return runMCP(args[1:], stdout, stderr)
	case "serve":
		return runServe(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "codebox: unknown command %q\n\n%s", args[0], usage)
		return 2
	}
}

// selfPath is this module's path, which the build information names.
const selfPath = "github.com/agent-fox-dev/agentkit-go/cmd/codebox"

// buildInfo is the running binary's build information, or nil.
func buildInfo() *debug.BuildInfo {
	bi, _ := debug.ReadBuildInfo()
	return bi
}

// versionFrom is the version of this module that bi records; see
// buildver.Version.
func versionFrom(bi *debug.BuildInfo) string { return buildver.Version(bi, selfPath) }
