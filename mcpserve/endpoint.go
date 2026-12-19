package mcpserve

// An Endpoint is a running Streamable HTTP endpoint: where a client connects,
// and the bearer token it must present. ServeLoopback and ServeListen return
// it; a harness on the same machine is told of a loopback endpoint with
// ClaudeConfig or PiConfig.
type Endpoint struct {
	// URL is the Streamable HTTP endpoint, http://<the listener's address>/mcp:
	// http://127.0.0.1:<port>/mcp for ServeLoopback.
	URL string
	// Token is the bearer token every request must carry, in the header
	// "Authorization: Bearer <Token>": for ServeLoopback 48 lowercase hex
	// characters, fresh for each endpoint; for ServeListen the token
	// ListenOptions gave, empty when it serves without one.
	Token string

	stop func()
}

// Close stops the endpoint, as the end of the ctx it was served with does: it
// stops accepting connections, lets requests in flight finish for up to two
// seconds, then closes the connections that remain and cancels the calls still
// running; a ServeListen endpoint then closes its open session. It returns
// when that is done. It is safe to call more than once and from several
// goroutines, and it does nothing on an Endpoint that neither ServeLoopback nor
// ServeListen returned. It returns nil.
func (e *Endpoint) Close() error {
	if e != nil && e.stop != nil {
		e.stop()
	}
	return nil
}
