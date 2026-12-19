package mcpserve

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agent-fox-dev/agentkit-go/core"
	"github.com/agent-fox-dev/agentkit-go/internal/testutil"
	"github.com/agent-fox-dev/agentkit-go/wire"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// listenAt is the options of an endpoint on a free loopback port with token.
func listenAt(token string) ListenOptions { return ListenOptions{Addr: "127.0.0.1:0", Token: token} }

// served reports whether a session connected to the endpoint lists echo and
// a call of it answers with its text.
func served(t *testing.T, cs *sdk.ClientSession) bool {
	t.Helper()
	ctx := context.Background()
	list, err := cs.ListTools(ctx, nil)
	if err != nil || len(list.Tools) != 1 || list.Tools[0].Name != "echo" {
		t.Errorf("tools/list: %v, %v; want echo alone", list, err)
		return false
	}
	res, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: "echo", Arguments: map[string]any{"text": "hi-there"}})
	if err != nil || res.IsError || len(res.Content) == 0 || !strings.Contains(res.Content[0].(*sdk.TextContent).Text, "hi-there") {
		t.Errorf("tools/call echo: %v, %v; want its text", res, err)
		return false
	}
	return true
}

// connectOnceFree connects a client as soon as the slot is free, within 5s.
func connectOnceFree(t *testing.T, url, token string, opts *sdk.ClientSessionOptions) *sdk.ClientSession {
	t.Helper()
	var cs *sdk.ClientSession
	if !testutil.Within(5*time.Second, func() bool {
		var err error
		cs, err = connectSDK(url, token, opts)
		return err == nil
	}) {
		t.Fatal("no session could be opened within 5s")
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func TestServeListenServesASessionWithTheToken(t *testing.T) {
	s, rec := serverOf(t, Options{})
	ep := serveListen(t, s, listenAt("tok"))
	if !strings.HasPrefix(ep.URL, "http://127.0.0.1:") || !strings.HasSuffix(ep.URL, "/mcp") || ep.Token != "tok" {
		t.Fatalf("endpoint %+v, want http://127.0.0.1:<port>/mcp and the token tok", ep)
	}
	cs, err := connectSDK(ep.URL, "tok", nil)
	if err != nil {
		t.Fatalf("a client trying the newest protocol first could not connect: %v", err)
	}
	if cs.ID() == "" || !served(t, cs) || len(rec.results()) != 1 {
		t.Fatalf("session %q: want a named session serving echo, and one call run (%d)", cs.ID(), len(rec.results()))
	}
	_ = cs.Close()
	older := connectOnceFree(t, ep.URL, "tok", &sdk.ClientSessionOptions{ProtocolVersion: "2025-06-18"})
	if older.ID() == "" || !served(t, older) {
		t.Fatal("a client of protocol 2025-06-18 is not served the same way")
	}
}

// Each unauthorized request declares a 1 GiB body and sends none, so a server
// that read it first would not answer. ("Bearer <token> " is authorized:
// net/http strips a trailing blank from a header value.)
func TestServeListenRefusesWhatLoopbackRefuses(t *testing.T) {
	limit := int(wire.Defaults().MaxMessageBytes)
	for name, serve := range map[string]func(*testing.T, *Server) *Endpoint{
		"loopback": serveLoop,
		"listen":   func(t *testing.T, s *Server) *Endpoint { return serveListen(t, s, listenAt("tok")) },
	} {
		t.Run(name, func(t *testing.T) {
			n := countSDK(t)
			logs := &capture{}
			s, rec := serverOf(t, Options{Logger: slog.New(logs)})
			ep := serve(t, s)
			refusedCount := 0
			for auth, header := range map[string]string{
				"no header":       "",
				"wrong token":     "Authorization: Bearer " + strings.Repeat("0", 48) + "\r\n",
				"lower case":      "Authorization: bearer " + ep.Token + "\r\n",
				"extra character": "Authorization: Bearer " + ep.Token + "x\r\n",
				"inner blank":     "Authorization: Bearer  " + ep.Token + "\r\n",
				"two headers":     strings.Repeat("Authorization: Bearer "+ep.Token+"\r\n", 2),
			} {
				for _, target := range []string{"POST /mcp", "GET /mcp", "DELETE /other"} {
					c := must(net.Dial("tcp", strings.TrimSuffix(strings.TrimPrefix(ep.URL, "http://"), endpointPath)))
					_ = c.SetDeadline(time.Now().Add(2 * time.Second))
					_, _ = io.WriteString(c, target+" HTTP/1.1\r\nHost: x\r\nContent-Length: 1073741824\r\n"+header+"\r\n")
					res, err := http.ReadResponse(bufio.NewReader(c), nil)
					if err != nil || res.StatusCode != http.StatusUnauthorized || res.Header.Get("WWW-Authenticate") != "Bearer" ||
						string(must(io.ReadAll(res.Body))) != "unauthorized" {
						t.Errorf("%s (%s): %v, %v; want 401, WWW-Authenticate Bearer and unauthorized within 2s", target, auth, res, err)
					}
					_ = c.Close()
					refusedCount++
				}
			}
			base := strings.TrimSuffix(ep.URL, endpointPath)
			for row, c := range map[string]struct {
				path, body string
				status     int
			}{
				"the root":                {"/", "{}", http.StatusNotFound},
				"another path":            {"/other", "{}", http.StatusNotFound},
				"a path below /mcp":       {"/mcp/x", "{}", http.StatusNotFound},
				"/mcp/":                   {"/mcp/", "{}", http.StatusNotFound},
				"one byte over the limit": {"/mcp", strings.Repeat("a", limit+1), http.StatusRequestEntityTooLarge},
				"a duplicate key":         {"/mcp", `{"a":1,"a":2}`, http.StatusBadRequest},
				"too deep":                {"/mcp", strings.Repeat("[", 70) + strings.Repeat("]", 70), http.StatusBadRequest},
				"bad syntax":              {"/mcp", `{`, http.StatusBadRequest},
			} {
				if status, body, _ := exchange(http.MethodPost, base+c.path, "Bearer "+ep.Token, c.body); status != c.status || strings.Contains(strings.TrimSuffix(body, "\n"), "\n") {
					t.Errorf("authorized, %s: %d %q, want %d and a one-line body", row, status, body, c.status)
				}
				refusedCount++
			}
			// Another path is refused before its body is read: the request
			// declares one byte over the limit and sends none.
			c := must(net.Dial("tcp", strings.TrimPrefix(base, "http://")))
			_ = c.SetDeadline(time.Now().Add(2 * time.Second))
			_, _ = fmt.Fprintf(c, "POST /other HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nContent-Length: %d\r\n\r\n", ep.Token, limit+1)
			if res, err := http.ReadResponse(bufio.NewReader(c), nil); err != nil || res.StatusCode != http.StatusNotFound {
				t.Errorf("another path with too big a body: %v, %v; want 404 within 2s", res, err)
			}
			_ = c.Close()
			refusedCount++
			if n.Load() != 0 || len(rec.results()) != 0 {
				t.Errorf("refused requests reached the SDK %d times and the runner %d times", n.Load(), len(rec.results()))
			}
			exact := `"` + strings.Repeat("a", limit-2) + `"`
			if status, _, _ := exchange(http.MethodPost, ep.URL, "Bearer "+ep.Token, exact); status == http.StatusRequestEntityTooLarge || status == 0 || n.Load() != 1 {
				t.Errorf("a body of exactly the limit: %d after %d SDK requests; want it passed to the SDK once, not 413", status, n.Load())
			}
			var records []string
			for _, l := range strings.Split(logs.text(), "\n") {
				if strings.HasPrefix(l, "WARN request refused ") {
					records = append(records, l)
					if !strings.Contains(l, " peer=127.0.0.1:") || !strings.Contains(l, " reason=") || strings.HasSuffix(l, "reason=") {
						t.Errorf("record %q does not name the peer and a reason", l)
					}
				}
			}
			if len(records) != refusedCount {
				t.Errorf("%d request refused records for %d refused requests:\n%s", len(records), refusedCount, logs.text())
			}
		})
	}
}

func TestServeListenWithoutATokenServesAnyClient(t *testing.T) {
	s, _ := serverOf(t, Options{})
	ep := serveListen(t, s, listenAt(""))
	cs, err := connectSDK(ep.URL, "", nil)
	if err != nil || !served(t, cs) {
		t.Fatalf("a client without a token: %v", err)
	}
	_ = cs.Close()
	if !served(t, connectOnceFree(t, ep.URL, "x", nil)) {
		t.Fatal("a client sending any token is not served the same way")
	}
}

func TestServeListenServesOneSessionAtATime(t *testing.T) {
	n := countSDK(t)
	logs := &capture{}
	s, _ := serverOf(t, Options{Logger: slog.New(logs)})
	ep := serveListen(t, s, listenAt("tok"))
	a, err := connectSDK(ep.URL, "tok", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	before := n.Load()
	status, body, _ := exchange(http.MethodPost, ep.URL, "Bearer tok", initFrame)
	if status != http.StatusConflict || body != "a session is already open" || n.Load() != before ||
		strings.Count(logs.text(), "reason=a session is already open") != 1 {
		t.Errorf("a second initialize: %d %q, %d SDK requests more, log\n%s\nwant 409, the one-line body, none and one record", status, body, n.Load()-before, logs.text())
	}
	if !served(t, a) {
		t.Error("the open session is no longer served")
	}
	if status, _, _ := exchange(http.MethodPost, ep.URL, "Bearer tok", `{"a":1,"a":2}`); status != http.StatusConflict {
		t.Errorf("no session id and a duplicate key while a session is open: %d, want 409", status)
	}
	// One byte over the limit is declared and none sent: a 409 shows the slot
	// is checked before the body is read.
	c := must(net.Dial("tcp", strings.TrimSuffix(strings.TrimPrefix(ep.URL, "http://"), endpointPath)))
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	_, _ = fmt.Fprintf(c, "POST /mcp HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer tok\r\nContent-Length: %d\r\n\r\n", wire.Defaults().MaxMessageBytes+1)
	if res, err := http.ReadResponse(bufio.NewReader(c), nil); err != nil || res.StatusCode != http.StatusConflict {
		t.Errorf("no session id and too big a body while a session is open: %v, %v; want 409 within 2s", res, err)
	}

	at := serveListen(t, s, listenAt("tok"))
	statuses := make(chan int, 2)
	var start sync.WaitGroup
	start.Add(1)
	for range 2 {
		go func() {
			start.Wait()
			st, _, _ := exchange(http.MethodPost, at.URL, "Bearer tok", initFrame)
			statuses <- st
		}()
	}
	start.Done()
	got := []int{<-statuses, <-statuses}
	slices.Sort(got)
	if !slices.Equal(got, []int{http.StatusOK, http.StatusConflict}) {
		t.Errorf("two initializes at once: %v, want one 200 and one 409", got)
	}

	fresh := serveListen(t, s, listenAt("tok"))
	if status, _, _ := exchange(http.MethodPost, fresh.URL, "Bearer tok", `{"a":1,"a":2}`); status != http.StatusBadRequest {
		t.Errorf("a refused body on a free slot: %d, want 400", status)
	}
	if status, _, _ := exchange(http.MethodPost, fresh.URL, "Bearer tok", initFrame); status != http.StatusOK {
		t.Errorf("an initialize after a refused body: %d, want 200 (the refusal frees the slot)", status)
	}
}

// deleteAtOnce wraps the SDK handler so that the session an initialize opens
// is deleted the moment the SDK has answered, before the slot looks it up.
func deleteAtOnce(t *testing.T) {
	old := newSDKHandler
	newSDKHandler = func(srv *sdk.Server, opts *sdk.StreamableHTTPOptions) http.Handler {
		inner := old(srv, opts)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			inner.ServeHTTP(w, r)
			if id := w.Header().Get("Mcp-Session-Id"); id != "" {
				del := httptest.NewRequest(http.MethodDelete, endpointPath, nil)
				del.Header.Set("Mcp-Session-Id", id)
				inner.ServeHTTP(httptest.NewRecorder(), del)
			}
		})
	}
	t.Cleanup(func() { newSDKHandler = old })
}

func TestServeListenFreesTheSlotWhenTheSessionEnds(t *testing.T) {
	for name, c := range map[string]struct {
		idle  time.Duration
		setup func(t *testing.T)
		end   func(url, id string)
	}{
		"the client deletes it": {end: func(url, id string) {
			exchange(http.MethodDelete, url, "Bearer tok", "", "Mcp-Session-Id", id)
		}},
		"it is idle": {idle: 300 * time.Millisecond, end: func(string, string) {}},
		"it is deleted before the slot looks it up": {setup: deleteAtOnce, end: func(string, string) {}},
	} {
		t.Run(name, func(t *testing.T) {
			if c.setup != nil {
				c.setup(t)
			}
			var log sessionLog
			s, _ := serverOf(t, Options{})
			ep := serveListen(t, s, ListenOptions{Addr: "127.0.0.1:0", Token: "tok", IdleTimeout: c.idle, OnSession: log.add})
			status, _, h := exchange(http.MethodPost, ep.URL, "Bearer tok", initFrame)
			idA := h.Get("Mcp-Session-Id")
			if status != http.StatusOK || idA == "" {
				t.Fatalf("A's initialize: %d with session %q", status, idA)
			}
			c.end(ep.URL, idA)
			if !testutil.Within(3*time.Second, func() bool { return len(log.get()) == 2 }) {
				t.Fatalf("OnSession got %v, want A's open and close", log.get())
			}
			status, _, h = exchange(http.MethodPost, ep.URL, "Bearer tok", initFrame)
			idB := h.Get("Mcp-Session-Id")
			// B's own end follows when it is idle too; what precedes it is the point.
			want := []SessionEvent{{idA, true}, {idA, false}, {idB, true}}
			if status != http.StatusOK || !testutil.Within(time.Second, func() bool { got := log.get(); return len(got) >= 3 && slices.Equal(got[:3], want) }) {
				t.Fatalf("B's initialize %d; OnSession got %v, want %v", status, log.get(), want)
			}
		})
	}

	s, _ := serverOf(t, Options{})
	ep := serveListen(t, s, ListenOptions{Addr: "127.0.0.1:0", Token: "tok", IdleTimeout: 300 * time.Millisecond})
	a, err := connectSDK(ep.URL, "tok", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if _, err := a.CallTool(context.Background(), &sdk.CallToolParams{Name: "echo", Arguments: map[string]any{}}); err != nil {
			t.Fatalf("a call of the busy session: %v", err)
		}
	}
	if status, _, _ := exchange(http.MethodPost, ep.URL, "Bearer tok", initFrame); status != http.StatusConflict {
		t.Errorf("a session that makes a request every 100ms lost its slot to an idle timeout of 300ms: %d, want 409", status)
	}
}

func TestServeListenDefaults(t *testing.T) {
	oldListen, oldHandler := listenAddr, newSDKHandler
	defer func() { listenAddr, newSDKHandler = oldListen, oldHandler }()
	var addrs []string
	var built []*sdk.StreamableHTTPOptions
	listenAddr = func(addr string) (net.Listener, error) {
		addrs = append(addrs, addr)
		return net.Listen("tcp", "127.0.0.1:0")
	}
	newSDKHandler = func(srv *sdk.Server, opts *sdk.StreamableHTTPOptions) http.Handler {
		built = append(built, opts)
		return oldHandler(srv, opts)
	}
	s, _ := serverOf(t, Options{})
	for _, c := range []struct {
		opts ListenOptions
		addr string
		idle time.Duration
	}{
		{ListenOptions{}, ":8080", 30 * time.Minute},
		{ListenOptions{Addr: "127.0.0.1:0", IdleTimeout: 2 * time.Second}, "127.0.0.1:0", 2 * time.Second},
	} {
		addrs, built = nil, nil
		_ = serveListen(t, s, c.opts).Close()
		if len(addrs) != 1 || addrs[0] != c.addr || len(built) != 1 || built[0] == nil ||
			built[0].SessionTimeout != c.idle || built[0].MaxRequestBodyBytes != wire.Defaults().MaxMessageBytes {
			t.Errorf("%+v: listened on %v with the SDK options %+v; want %s, a session timeout of %s and the wire body limit", c.opts, addrs, built, c.addr, c.idle)
		}
	}
	built = nil
	_ = serveLoop(t, s).Close()
	if len(built) != 1 || built[0] != nil && (built[0].SessionTimeout != 0 || built[0].MaxRequestBodyBytes != wire.Defaults().MaxMessageBytes) {
		t.Errorf("ServeLoopback built the SDK handler with %+v; want no session timeout and the wire body limit", built)
	}
}

func TestServeListenFailsWhenItCannotListen(t *testing.T) {
	held := must(net.Listen("tcp", "127.0.0.1:0"))
	defer held.Close()
	s, _ := serverOf(t, Options{})
	for _, addr := range []string{held.Addr().String(), "nope"} {
		ep, err := s.ServeListen(context.Background(), ListenOptions{Addr: addr})
		if ep != nil || err == nil || !strings.HasPrefix(err.Error(), "mcpserve: listening on "+addr+": ") {
			t.Errorf("Addr %q: %v, %v; want nil and an error naming the address", addr, ep, err)
		}
	}
	old := listenAddr
	defer func() { listenAddr = old }()
	calls := 0
	listenAddr = func(addr string) (net.Listener, error) { calls++; return old(addr) }
	done, cancel := context.WithCancel(context.Background())
	cancel()
	if ep, err := s.ServeListen(done, listenAt("")); ep != nil || !errors.Is(err, context.Canceled) || calls != 0 {
		t.Errorf("a done ctx: %v, %v after %d listens; want nil, context.Canceled and none", ep, err, calls)
	}
}

func TestServeListenStopsLikeLoopback(t *testing.T) {
	for _, byClose := range []bool{true, false} {
		started, observed := make(chan struct{}, 1), make(chan error, 1)
		s, _ := serverOf(t, Options{}, blockingTool(started, observed))
		var log sessionLog
		ctx, cancel := context.WithCancel(context.Background())
		ep, err := s.ServeListen(ctx, ListenOptions{Addr: "127.0.0.1:0", OnSession: log.add})
		if err != nil {
			t.Fatal(err)
		}
		cs, err := connectSDK(ep.URL, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			_, _ = cs.CallTool(context.Background(), &sdk.CallToolParams{Name: "block", Arguments: map[string]any{}})
		}()
		<-started
		closed := SessionEvent{ID: cs.ID(), Open: false}
		begin := time.Now()
		if byClose {
			_ = ep.Close()
			if !slices.Contains(log.get(), closed) {
				t.Errorf("Close returned before OnSession reported the open session's close: %v", log.get())
			}
		} else {
			cancel()
		}
		if !testutil.Within(3*time.Second, func() bool { return refused(ep.URL) && slices.Contains(log.get(), closed) }) ||
			time.Since(begin) > 3*time.Second || !errors.Is(<-observed, context.Canceled) {
			t.Errorf("by Close %v: the endpoint did not stop within 3s, or the call's context did not end", byClose)
		}
		time.Sleep(time.Second)
		if got := log.get(); len(got) != 2 || got[0] != (SessionEvent{cs.ID(), true}) || got[1] != closed {
			t.Errorf("by Close %v: OnSession got %v, want the session's open and one close", byClose, got)
		}
		_ = cs.Close()
		cancel()
	}
}

func TestServeListenTellsOfASessionBeforeItsClientCanUseIt(t *testing.T) {
	var mu sync.Mutex
	var order []string
	add := func(s string) { mu.Lock(); defer mu.Unlock(); order = append(order, s) }
	s, _ := serverOf(t, Options{}, tool("mark", func(context.Context, json.RawMessage) core.ToolResult {
		add("call")
		return core.OKResult(nil)
	}))
	ep := serveListen(t, s, ListenOptions{Addr: "127.0.0.1:0", OnSession: func(e SessionEvent) {
		if e.Open {
			time.Sleep(300 * time.Millisecond)
			add("open " + e.ID)
		}
	}})
	cs, err := connectSDK(ep.URL, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	if _, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: "mark", Arguments: map[string]any{}}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(order) != 2 || order[0] != "open "+cs.ID() || order[1] != "call" {
		t.Fatalf("order %v, want OnSession told of %s before the session's first call", order, cs.ID())
	}
}

// namedTransport is an SDK transport whose connections carry the session id
// id, as a Streamable HTTP connection does.
type namedTransport struct {
	sdk.Transport
	id string
}

func (n namedTransport) Connect(ctx context.Context) (sdk.Connection, error) {
	c, err := n.Transport.Connect(ctx)
	return namedConn{c, n.id}, err
}

type namedConn struct {
	sdk.Connection
	id string
}

func (c namedConn) SessionID() string { return c.id }

func TestServeListenClosesASessionThatOpensAsItStops(t *testing.T) {
	s, _ := serverOf(t, Options{})
	srv := s.sdkServer(sessionProtocols())
	var log sessionLog
	sl := &slot{srv: srv, onSession: log.add}
	if !sl.take() {
		t.Fatal("a fresh slot is taken")
	}
	sl.closeAll()
	_, st := sdk.NewInMemoryTransports()
	ss, err := srv.Connect(context.Background(), namedTransport{st, "late"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sl.settle("late", false)
	ended := make(chan struct{})
	go func() { _ = ss.Wait(); close(ended) }()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("a session opened after the stop began is still open")
	}
	if !testutil.Within(5*time.Second, func() bool { return len(log.get()) == 2 }) ||
		!slices.Equal(log.get(), []SessionEvent{{ID: "late", Open: true}, {ID: "late", Open: false}}) {
		t.Fatalf("events %v, want late's open and end", log.get())
	}
}
