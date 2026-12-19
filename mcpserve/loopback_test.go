package mcpserve

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/agent-fox-dev/agentkit-go/internal/testutil"
)

func TestServeLoopbackListensOnNothingWhenItsContextIsDoneOrItsListenOrTokenFails(t *testing.T) {
	oldListen, oldRand := listenLoopback, randomSource
	defer func() { listenLoopback, randomSource = oldListen, oldRand }()
	s, _ := serverOf(t, Options{})
	var listened []string
	listenLoopback = func() (net.Listener, error) {
		l, err := oldListen()
		listened = append(listened, l.Addr().String())
		return l, err
	}
	done, cancel := context.WithCancel(context.Background())
	cancel()
	if ep, err := s.ServeLoopback(done); ep != nil || err != context.Canceled || len(listened) != 0 {
		t.Errorf("a done ctx: %v, %v after %d listens; want nil, context.Canceled and none", ep, err, len(listened))
	}
	randomSource = iotest.ErrReader(errors.New("no entropy today"))
	if ep, err := s.ServeLoopback(context.Background()); ep != nil || err == nil || !strings.HasPrefix(err.Error(), "mcpserve: ") || len(listened) != 1 || !refused(listened[0]) {
		t.Errorf("a failed token: %v, %v, and %v left listening; want nil, an mcpserve error and the listener closed", ep, err, listened)
	}
	listenLoopback = func() (net.Listener, error) { return nil, errors.New("no sockets today") }
	if ep, err := s.ServeLoopback(context.Background()); ep != nil || err == nil || !strings.HasPrefix(err.Error(), "mcpserve: ") {
		t.Errorf("a failed listen: %v, %v; want nil and an mcpserve error", ep, err)
	}
}

// The endpoint has a standalone event stream open, which never ends on its
// own, and a call in flight, which sees its context end.
func TestCloseOrTheEndOfTheContextStopsTheEndpointAndCancelsItsCalls(t *testing.T) {
	for _, byClose := range []bool{true, false} {
		started, observed := make(chan struct{}, 1), make(chan error, 1)
		s, rec := serverOf(t, Options{}, blockingTool(started, observed))
		ctx, cancel := context.WithCancel(context.Background())
		ep := must(s.ServeLoopback(ctx))
		auth := "Bearer " + ep.Token
		id := post(ep.URL, auth, initFrame).Header.Get("Mcp-Session-Id")
		post(ep.URL, auth, readyFrame, "Mcp-Session-Id", id)
		get, _ := http.NewRequest(http.MethodGet, ep.URL, nil)
		get.Header = http.Header{"Authorization": {auth}, "Mcp-Session-Id": {id}, "Accept": {"text/event-stream"}}
		stream := must(httpClient.Do(get))
		defer stream.Body.Close()
		go dial(t, ep)[0].Execute(context.Background(), json.RawMessage(`{}`))
		<-started
		if byClose {
			_ = ep.Close()
		} else {
			cancel()
		}
		if !testutil.Within(3*time.Second, func() bool { return refused(ep.URL) }) || <-observed == nil || stream.StatusCode != http.StatusOK {
			t.Errorf("by Close %v: with a stream open (%d), the port still accepts connections or the call's context did not end", byClose, stream.StatusCode)
		}
		testutil.Eventually(t, "the runner's result", func() bool { return len(rec.results()) == 1 })
		if got := rec.results()[0].Error; got != "aborted" {
			t.Errorf("by Close %v: the runner answered %q, want aborted", byClose, got)
		}
		cancel()
	}
}

func TestEndpointsAreOnLoopbackWithTheirOwnTokenAndCloseIdempotently(t *testing.T) {
	s, _ := serverOf(t, Options{})
	a, b := serveLoop(t, s), must(s.ServeLoopback(context.Background()))
	re := regexp.MustCompile(`^http://127\.0\.0\.1:[0-9]+/mcp [0-9a-f]{48}$`)
	if !re.MatchString(a.URL+" "+a.Token) || a.URL == b.URL || a.Token == b.Token || post(b.URL, "Bearer "+a.Token, initFrame).StatusCode != http.StatusUnauthorized {
		t.Fatalf("endpoints %+v and %+v share a port or a token, or are not on loopback", a, b)
	}
	for range 16 {
		go func() { _ = b.Close() }()
	}
	for _, e := range []*Endpoint{b, {}, {URL: "x", Token: "y"}, nil} {
		if err := e.Close(); err != nil {
			t.Errorf("Close on %+v returned %v", e, err)
		}
	}
	if !refused(b.URL) || post(a.URL, "Bearer "+a.Token, initFrame).StatusCode != http.StatusOK {
		t.Error("B still accepts connections, or A stopped serving when B closed")
	}
}
