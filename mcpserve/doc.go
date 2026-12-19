// Package mcpserve serves one runner.Runner's tools over MCP to a harness
// that is not AgentKit's own model loop: Claude Code, Pi, or any MCP client.
//
// It is the one AgentKit module that serves MCP. It serves one runner's tools
// to a harness on the same machine, over stdio (ServeStdio) or over Streamable
// HTTP on a loopback port behind a generated bearer token (ServeLoopback), and
// to a client elsewhere, such as one that reaches a container through its
// platform's ingress, over Streamable HTTP on a given address, with an
// optional token and one session at a time (ServeListen).
//
// Every call runs through the runner's pipeline and guard; the package adds
// only the protocol, and the configuration text a harness needs to connect
// (Endpoint.ClaudeConfig and Endpoint.PiConfig).
//
// It lives in its own module so the root module listens on no socket.
package mcpserve
