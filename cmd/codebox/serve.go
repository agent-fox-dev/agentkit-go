package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/agent-fox-dev/agentkit-go/mcpserve"
)

const (
	// defaultListen is where serve listens when --listen is absent: a port
	// that binds without privileges, as a restricted container needs.
	defaultListen = ":8080"
	// tokenVariable gives serve its bearer token when --token-file is absent.
	tokenVariable = "CODEBOX_TOKEN"
	// idleTimeout closes a session that makes no request for this long, so a
	// client that died does not keep the next one out.
	idleTimeout = 30 * time.Minute
	// closeBound is how long serve waits for its endpoint to stop after a
	// signal: the endpoint's own grace for requests in flight, and time for
	// the open session's calls to see their context end.
	closeBound = 4 * time.Second
)

// serveListen starts serving srv over Streamable HTTP. It is a variable so a
// test can see what serve asks for without listening.
var serveListen = func(ctx context.Context, srv *mcpserve.Server, opts mcpserve.ListenOptions) (*mcpserve.Endpoint, error) {
	return srv.ServeListen(ctx, opts)
}

// runServe serves MCP sessions over Streamable HTTP at /mcp on --listen, one
// session at a time, until SIGINT or SIGTERM. A session that makes no request
// for 30 minutes is closed, which lets the next one in; the process keeps
// running across sessions.
func runServe(args []string, _, stderr io.Writer) int {
	s, code := startup("serve", args, stderr)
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
		fmt.Fprintf(stderr, "codebox serve: %v\n", err)
		return 1
	}
	if s.serveToken == "" {
		fmt.Fprintln(stderr, "codebox serve: no token is set (--token-file, CODEBOX_TOKEN); serving without authentication")
	}
	ep, err := serveListen(ctx, server, mcpserve.ListenOptions{Addr: s.listen, Token: s.serveToken, IdleTimeout: idleTimeout,
		OnSession: srv.audit.onSession})
	if err != nil {
		if code := signalled(); code != 0 {
			return code
		}
		cause := errors.Unwrap(err)
		if cause == nil {
			cause = err
		}
		fmt.Fprintf(stderr, "codebox serve: cannot listen on %s: %v\n", s.listen, cause)
		return 1
	}
	fmt.Fprintf(stderr, "codebox serve: serving MCP at %s\n", ep.URL)
	<-ctx.Done()
	closed := make(chan struct{})
	go func() {
		_ = ep.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(closeBound):
	}
	return signalled()
}
