package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/agent-fox-dev/agentkit-go/mcpserve"
	"github.com/agent-fox-dev/agentkit-go/wire"
)

// stdioSession is the id of codebox mcp's one session in the audit.
const stdioSession = "stdio"

// runMCP serves one MCP session on stdin and stdout, as mcpserve.ServeStdio
// does, until the client closes its end. The index stays open for the whole
// session, so the first code_search builds it and later writes invalidate it.
// Nothing but protocol frames goes to stdout; logs go to stderr, where the
// audit frames the session's calls with session open and session close.
func runMCP(args []string, _, stderr io.Writer) int {
	s, code := startup("mcp", args, stderr)
	if code != 0 {
		return code
	}
	ctx, signalled, stop := withSignals(context.Background())
	defer stop()
	srv, err := open(ctx, s, stderr)
	if err != nil {
		// A signal during the clone ends it; its status is the answer.
		if code := signalled(); code != 0 {
			return code
		}
		fmt.Fprintln(stderr, err)
		return exitCode(err)
	}
	defer srv.close()
	server, err := mcpserve.New(srv.runner, mcpserve.Options{
		Name:    "codebox",
		Version: versionFrom(buildInfo()),
		Logger:  srv.audit.serverLogger(),
	})
	if err != nil {
		fmt.Fprintf(stderr, "codebox: mcp: %v\n", err)
		return 1
	}
	srv.audit.open(stdioSession, "stdio")
	served := make(chan error, 1)
	go func() { served <- server.ServeStdio(ctx) }()
	select {
	case err = <-served:
	case <-ctx.Done():
		// A signal ended the session: ServeStdio has cancelled the running
		// calls, and closing the session waits for them to return. Give a
		// tool that ignores cancellation the same grace as a call past its
		// timeout, then exit with the signal's status.
		select {
		case err = <-served:
		case <-time.After(timeoutGrace):
		}
	}
	srv.audit.close(stdioSession)
	if code := signalled(); code != 0 {
		return code
	}
	if err == nil {
		return 0
	}
	// The error's own text names the keys of a rejected frame, which are
	// workspace content: only the rule it broke is reported.
	var we *wire.Error
	if errors.As(err, &we) {
		fmt.Fprintf(stderr, "codebox: mcp session ended: frame rejected: %s\n", we.Rule)
	} else {
		fmt.Fprintln(stderr, "codebox: mcp session ended: session error")
	}
	return 1
}
