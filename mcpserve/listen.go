package mcpserve

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/agent-fox-dev/agentkit-go/wire"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// defaultListenAddr is where ServeListen listens when ListenOptions.Addr
	// is empty: a port that binds without privileges.
	defaultListenAddr = ":8080"
	// defaultIdleTimeout closes a ServeListen session that receives no
	// request for this long, so a client that died does not hold the slot.
	defaultIdleTimeout = 30 * time.Minute
	// sessionlessProtocol is the first protocol version with no session. A
	// ServeListen endpoint advertises only the versions before it, so every
	// client opens a session, which is what holds the slot.
	sessionlessProtocol = "2026-07-28"
)

// listenAddr listens on addr; it is a seam a test replaces to see the address
// or to fail the listen. Production code never assigns it.
var listenAddr = func(addr string) (net.Listener, error) { return net.Listen("tcp", addr) }

// ListenOptions configures ServeListen. The zero value is valid: it listens
// on :8080, without a token, and closes a session idle for 30 minutes.
type ListenOptions struct {
	// Addr is the address to listen on, host:port. Empty means ":8080".
	Addr string
	// Token, when set, is the bearer token every request must carry in the
	// header "Authorization: Bearer <Token>", compared in constant time; a
	// request without it is refused with 401 before its body is read. Empty
	// serves every request without an Authorization check.
	Token string
	// IdleTimeout closes a session that receives no request for that long,
	// which frees the slot for the next one. Zero means 30 minutes.
	IdleTimeout time.Duration
	// OnSession, when set, is called when a session opens and when it ends,
	// once each per session. It must not block for long: it is called on a
	// request's path. Nil is not called.
	OnSession func(SessionEvent)
}

// A SessionEvent reports that a session of a ServeListen endpoint opened or
// ended.
type SessionEvent struct {
	// ID is the session's Mcp-Session-Id, which its client sends with every
	// request.
	ID string
	// Open is true when the session opened, false when it ended.
	Open bool
}

// ServeListen serves the tools over Streamable HTTP on opts.Addr, for a client
// that is not on this machine (a harness that reaches a container through its
// platform's ingress), one session at a time, and returns where it is.
//
// The returned Endpoint's URL is http://<the listener's address>/mcp and its
// Token is opts.Token. Endpoint.ClaudeConfig and PiConfig are made for the
// Endpoint ServeLoopback returns: the address a ServeListen endpoint listens
// on is seldom the one its clients dial, so its embedder writes their
// configuration itself.
//
// A request is refused before the SDK sees it, in this order: without the
// token, when one is set, with 401 before its body is read; on a path other
// than /mcp with 404; when it carries no Mcp-Session-Id header while a
// session is open or opening, with 409 and the body "a session is already
// open"; with a body over wire.Defaults()'s message size, 413; and with a body
// wire.Guard refuses, 400. Each refusal is one "request refused" record on
// the Logger, naming the peer and the reason.
//
// One session at a time: a session opens when the SDK answers a request
// without a session id with one, and holds the endpoint until its client
// deletes it, it receives no request for opts.IdleTimeout, or the endpoint
// stops. OnSession is told of both ends. The endpoint advertises only the
// protocol versions before 2026-07-28, which has no sessions: a client that
// opens with 2026-07-28's server/discover is refused with
// CodeUnsupportedProtocolVersion and falls back to initialize, which opens a
// session.
//
// The endpoint serves until Endpoint.Close is called or ctx ends, and stops
// as ServeLoopback's does; the sessions still open are then closed, and
// OnSession is told before the stop returns.
//
// A ctx that is already done returns nil and ctx.Err() and listens on nothing.
// A listen that fails returns nil and an error that begins "mcpserve:
// listening on <Addr>: ", wrapping the cause.
func (s *Server) ServeListen(ctx context.Context, opts ListenOptions) (*Endpoint, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	addr, idle := opts.Addr, opts.IdleTimeout
	if addr == "" {
		addr = defaultListenAddr
	}
	if idle == 0 {
		idle = defaultIdleTimeout
	}
	l, err := listenAddr(addr)
	if err != nil {
		return nil, fmt.Errorf("mcpserve: listening on %s: %w", addr, err)
	}
	srv := s.sdkServer(sessionProtocols())
	sl := &slot{srv: srv, onSession: opts.OnSession}
	handler := newSDKHandler(srv, &sdk.StreamableHTTPOptions{
		SessionTimeout:      idle,
		MaxRequestBodyBytes: wire.Defaults().MaxMessageBytes,
	})
	return &Endpoint{
		URL:   "http://" + l.Addr().String() + endpointPath,
		Token: opts.Token,
		stop:  s.serveOn(ctx, l, s.guarded(opts.Token, sl, handler), sl.closeAll),
	}, nil
}

// sessionProtocols are the protocol versions the SDK supports that have
// sessions.
func sessionProtocols() []string {
	return slices.DeleteFunc(sdk.SupportedProtocolVersions(), func(v string) bool { return v >= sessionlessProtocol })
}

// A slot is the one session a ServeListen endpoint serves at a time. It is
// free, opening (a request without a session id has taken it and is being
// served) or open (a session holds it). Taking it and checking it are one
// step under the mutex, so two requests never both take it.
type slot struct {
	srv       *sdk.Server
	onSession func(SessionEvent)

	mu   sync.Mutex
	busy bool
	// closed is set when the endpoint stops: a session settled after it is
	// closed at once, so closeAll's wait is never added to.
	closed bool
	// reported holds the sessions whose end OnSession has been told of.
	reported map[string]bool
	waits    sync.WaitGroup
}

// take takes the slot for a request when it is free, and reports whether it
// did.
func (sl *slot) take() bool {
	sl.mu.Lock()
	defer sl.mu.Unlock()
	if sl.busy {
		return false
	}
	sl.busy = true
	return true
}

func (sl *slot) free() {
	sl.mu.Lock()
	defer sl.mu.Unlock()
	sl.busy = false
}

// settle ends the request that took the slot. id is the session the SDK
// answered it with, or "" when it opened none, which frees the slot; told
// says whether its opening was reported already, as the response left. When
// the session is still there, it holds the slot until it ends; when it is
// already gone (its client deleted it at once, or the SDK closed it), its
// end is reported at once and the slot is free. A session settled once the
// endpoint has begun to stop is closed.
func (sl *slot) settle(id string, told bool) {
	if id == "" {
		sl.free()
		return
	}
	if !told {
		sl.report(SessionEvent{ID: id, Open: true})
	}
	ss := sl.session(id)
	if ss == nil {
		sl.ended(id)
		return
	}
	sl.mu.Lock()
	if sl.closed {
		sl.mu.Unlock()
		_ = ss.Close()
		sl.ended(id)
		return
	}
	sl.waits.Add(1)
	sl.mu.Unlock()
	go func() {
		defer sl.waits.Done()
		_ = ss.Wait()
		sl.ended(id)
	}()
}

// session is the SDK's session named id, or nil when it has none.
func (sl *slot) session(id string) *sdk.ServerSession {
	for ss := range sl.srv.Sessions() {
		if ss.ID() == id {
			return ss
		}
	}
	return nil
}

// ended reports the end of the session id, once, and frees the slot.
func (sl *slot) ended(id string) {
	sl.mu.Lock()
	first := !sl.reported[id]
	if sl.reported == nil {
		sl.reported = map[string]bool{}
	}
	sl.reported[id] = true
	sl.mu.Unlock()
	if first {
		sl.report(SessionEvent{ID: id, Open: false})
	}
	sl.free()
}

func (sl *slot) report(e SessionEvent) {
	if sl.onSession != nil {
		sl.onSession(e)
	}
}

// closeAll closes every session the endpoint's SDK server still holds, and
// returns once each one's end has been reported.
func (sl *slot) closeAll() {
	sl.mu.Lock()
	sl.closed = true
	sl.mu.Unlock()
	for ss := range sl.srv.Sessions() {
		_ = ss.Close()
	}
	sl.waits.Wait()
}

// An openingWriter tells the slot that a session opened when the SDK first
// writes a response carrying its Mcp-Session-Id, before the client can read
// the id.
type openingWriter struct {
	http.ResponseWriter
	sl   *slot
	told bool
}

func (o *openingWriter) tell() {
	if o.told {
		return
	}
	if id := o.Header().Get(sessionHeader); id != "" {
		o.told = true
		o.sl.report(SessionEvent{ID: id, Open: true})
	}
}

func (o *openingWriter) WriteHeader(code int) {
	o.tell()
	o.ResponseWriter.WriteHeader(code)
}

func (o *openingWriter) Write(b []byte) (int, error) {
	o.tell()
	return o.ResponseWriter.Write(b)
}

func (o *openingWriter) Flush() {
	o.tell()
	if f, ok := o.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap is the writer it wraps, for http.ResponseController.
func (o *openingWriter) Unwrap() http.ResponseWriter { return o.ResponseWriter }
