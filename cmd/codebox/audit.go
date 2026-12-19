package main

import (
	"context"
	"io"
	"log/slog"
	"sync"

	agentkit "github.com/agent-fox-dev/agentkit-go"
	"github.com/agent-fox-dev/agentkit-go/core"
	"github.com/agent-fox-dev/agentkit-go/gittools"
	"github.com/agent-fox-dev/agentkit-go/mcpserve"
)

// maxAuditCode is the longest error code a tool call record carries as it
// is; a longer one, or one with any character but a-z, 0-9 and _, is other.
const maxAuditCode = 40

// auditError is the error a tool call record carries for a tool's error
// code: the code itself when it has the form of one, else other, so that a
// tool that puts text in its code cannot put workspace content in the audit.
func auditError(code string) string {
	if code == "" || len(code) > maxAuditCode {
		return "other"
	}
	for _, r := range code {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return "other"
		}
	}
	return code
}

// An audit writes codebox's records, one JSON object a line on stderr: the
// start record, a session's opening and closing, every tool call, nested
// ones included, and every ref change the git tools make. It records names,
// ids, codes and SHAs, never what a call read, wrote or ran.
type audit struct {
	handler slog.Handler
	log     *slog.Logger

	mu      sync.Mutex
	session string
	// errs are the error codes of failed calls by tool-use id, filled before
	// the call's end event: by After for a call that reached its handler,
	// and by the guard for one it blocked.
	errs map[string]string
}

// newAudit is an audit writing to w, whose calls belong to session until a
// session opens.
func newAudit(w io.Writer, session string) *audit {
	h := slog.NewJSONHandler(w, nil)
	return &audit{handler: h, log: slog.New(h), session: session, errs: map[string]string{}}
}

// current is the session calls run in now.
func (a *audit) current() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.session
}

// start writes the codebox start record.
func (a *audit) start(version, mode, dir string, tools, allow, protected, remotes []string) {
	a.log.Info("codebox start", "version", version, "mode", mode, "dir", dir,
		"tools", nonNil(tools), "allow", nonNil(allow), "protected", nonNil(protected), "remotes", nonNil(remotes))
}

// open writes session open and makes id the session later calls run in.
func (a *audit) open(id, transport string) {
	a.mu.Lock()
	a.session = id
	a.mu.Unlock()
	a.log.Info("session open", "session", id, "transport", transport)
}

// close writes session close.
func (a *audit) close(id string) {
	a.log.Info("session close", "session", id)
}

// event writes a tool call record for each end event: a runner's
// Toolset.Events.
func (a *audit) event(e core.Event) {
	end, ok := e.(core.ToolExecutionEndEvent)
	if !ok {
		return
	}
	a.mu.Lock()
	session, code := a.session, a.errs[end.ToolUseID]
	delete(a.errs, end.ToolUseID)
	a.mu.Unlock()
	attrs := []any{"session", session, "id", end.ToolUseID, "parent", end.ParentToolUseID,
		"tool", end.Name, "duration_ms", end.ElapsedMS, "ok", !end.IsError}
	if end.IsError {
		if code == "" {
			code = "not_run"
		}
		attrs = append(attrs, "error", code)
	}
	a.log.Info("tool call", attrs...)
}

// after stores the error code of a call that reached its handler and
// failed, for its tool call record: a runner's Toolset.After. It casts no
// vote.
func (a *audit) after(_ context.Context, in core.AfterToolCallContext) core.AfterToolCallDecision {
	if !in.ToolResult.OK {
		a.store(in.ToolUseID, auditError(in.ToolResult.Error))
	}
	return core.AfterToolCallDecision{}
}

// guard is g, storing blocked_by_policy for every call it blocks. A nil g
// blocks nothing.
func (a *audit) guard(g core.BeforeToolCall) core.BeforeToolCall {
	if g == nil {
		return nil
	}
	return func(ctx context.Context, in core.BeforeToolCallContext) core.BeforeToolCallDecision {
		d := g(ctx, in)
		if d.Block {
			a.store(in.ToolUseID, core.BlockErrorCode)
		}
		return d
	}
}

func (a *audit) store(id, code string) {
	a.mu.Lock()
	a.errs[id] = code
	a.mu.Unlock()
}

// refChange writes a ref change record: gittools.Options.OnRefChange. It is
// called with the repository's lock held and calls no tool.
func (a *audit) refChange(c gittools.RefChange) {
	attrs := []any{"session", a.current(), "tool", c.Tool, "op", c.Op, "ref", c.Ref, "old", c.Old, "new", c.New}
	if c.Op == "push" {
		attrs = append(attrs, "remote", c.Remote, "forced", c.Forced)
	}
	a.log.Info("ref change", attrs...)
}

// serverLogger is the Logger for mcpserve: the audit's handler, passing only
// records of level WARN and above, so a refused request is recorded and
// mcpserve's own record of each call is not.
func (a *audit) serverLogger() *slog.Logger {
	return slog.New(minLevel{a.handler, slog.LevelWarn})
}

// minLevel is a handler that drops the records below min.
type minLevel struct {
	slog.Handler
	min slog.Level
}

func (h minLevel) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= h.min && h.Handler.Enabled(ctx, l)
}

func (h minLevel) WithAttrs(attrs []slog.Attr) slog.Handler {
	return minLevel{h.Handler.WithAttrs(attrs), h.min}
}

func (h minLevel) WithGroup(name string) slog.Handler {
	return minLevel{h.Handler.WithGroup(name), h.min}
}

// toolset is the runner's Toolset over tools behind the guard g, recording
// every call: Events writes the tool call records, After and the guard store
// the error codes they carry.
func (a *audit) toolset(tools []core.Tool, g core.BeforeToolCall) agentkit.Toolset {
	return agentkit.Toolset{Tools: tools, Guard: a.guard(g), After: a.after, Events: a.event}
}

// sessionOf is the session a mode's calls run in before any session opens:
// call for codebox call, none for the others.
func sessionOf(mode string) string {
	if mode == "call" {
		return "call"
	}
	return ""
}

// onSession records serve's sessions: mcpserve.ListenOptions.OnSession.
func (a *audit) onSession(e mcpserve.SessionEvent) {
	if e.Open {
		a.open(e.ID, "http")
	} else {
		a.close(e.ID)
	}
}

// nonNil is s, or an empty list, so that a record lists [] and not null.
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
