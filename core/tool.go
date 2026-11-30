package core

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/agent-fox-dev/agentkit-go/schema"
)

type ExecutionMode uint8

const (
	// Parallel is the zero value, so every custom tool defaults correctly with
	// no field set.
	Parallel ExecutionMode = iota
	Sequential
)

// ToolHandler is the plain form of a tool's handler: JSON arguments in, JSON
// result out.
type ToolHandler func(ctx context.Context, input json.RawMessage) (json.RawMessage, error)

// ResultHandler is the richer form. It exists because ToolHandler's signature
// cannot express a full ToolResult: ToolResult.Terminate is `json:"-"` and
// Metadata is stripped by ToLLMMap, so there is no channel through
// json.RawMessage for either. Without it, the tools that end a run (finish,
// submit_answer, exit_plan_mode) are unimplementable by a consumer, and every
// built-in tool that truncates cannot report metadata.
type ResultHandler func(ctx context.Context, input json.RawMessage) ToolResult

// Tool is the registry + loop type. Exactly one of Handler and Execute must
// be set.
type Tool struct {
	Name        string
	Description string
	InputSchema *schema.Schema
	// OutputSchema describes ToolResult.Data on success, for programmatic
	// callers (a script runner binding results, a wrapper tool, generated
	// documentation). It is optional and never enforced at runtime: a nil
	// schema means the tool makes no promise. It is NOT part of ToolWire, so
	// no provider request body carries it.
	OutputSchema *schema.Schema

	// ReachableTools are the tools this tool can call on the model's behalf
	// through CallNested — a wrapper such as a script runner. A tool that
	// declares none reaches none. Every call it makes goes through the same
	// interceptor, audit and event pipeline as a direct call, and only to a
	// tool listed here (after ToolPolicy filtering). Not part of ToolWire.
	ReachableTools []Tool
	// Terminating marks a tool whose purpose is to end the run (finish,
	// submit_answer). No wrapper may reach one: a run ends on a decision the
	// model or the embedder made, never on one a wrapper made for it. Not
	// part of ToolWire.
	Terminating bool

	Handler ToolHandler
	Execute ResultHandler

	Label string // display name, never sent
	// Builtin marks a first-party tool. It exists so ToolPolicy.NoTools can
	// mean "builtin" without the resolver keeping a hardcoded name list that
	// silently stops matching when a tool is renamed.
	Builtin          bool
	ExecutionMode    ExecutionMode
	PrepareArguments func(map[string]any) map[string]any
	PromptGuidelines []string
}

// ToolWire is the projection a provider is allowed to see — the name,
// description and input schema, and nothing else.
//
// It is exported because providers live in their own packages, where an
// unexported projection would be out of reach. Exported, the invariant is
// STRONGER than unexported-ness: Request.Tools is []ToolWire, so no provider
// can name a Handler, PromptGuidelines or PrepareArguments at all, and a new
// Tool field cannot widen a request body without a compile error at the
// boundary.
//
// ToolWire carries no json tags on purpose: each provider encodes it into its
// own dialect (Anthropic input_schema, OpenAI parameters).
type ToolWire struct {
	Name        string
	Description string
	InputSchema *schema.Schema
}

func (t Tool) Wire() ToolWire {
	return ToolWire{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema}
}

func ToolWires(ts []Tool) []ToolWire {
	out := make([]ToolWire, len(ts))
	for i, t := range ts {
		out[i] = t.Wire()
	}
	return out
}

// ToolResult is a tool call's output envelope.
type ToolResult struct {
	OK     bool           `json:"ok"`
	Data   map[string]any `json:"data"`
	Error  string         `json:"error,omitzero"`
	Detail string         `json:"detail,omitzero"`
	// Terminate never reaches the model; it is this result's vote to end the
	// run (see BatchTerminates).
	Terminate bool          `json:"-"`
	Metadata  *ToolMetadata `json:"metadata,omitzero"`
	// Blocks are extra content blocks appended after the text the model
	// reads, each its own block in the result.
	Blocks []ContentBlock `json:"-"`

	// Text is the MODEL-FACING rendering of the result. When non-empty it is
	// the text block the model reads, verbatim, in place of the JSON envelope;
	// Data, Error and Detail stay populated for programmatic consumers
	// (interceptors, the audit trail, an MCP server bridging the tool) and are
	// unaffected.
	//
	// It exists because the envelope is the wrong shape for the results that
	// dominate an agent's context. A source file inside a JSON string pays for
	// every newline, tab and quote twice (`\n`, `\t`, `\"`) — 9–13% more
	// bytes and, because escape sequences tokenize badly, an estimated 15–30%
	// more tokens on indented code — and the model reads code through a layer
	// of escaping it then has to undo when it writes an edit. Every built-in
	// tool sets Text on success; an error result leaves it empty and the
	// envelope is used.
	Text string `json:"-"`
}

func OKResult(data map[string]any) ToolResult { return ToolResult{OK: true, Data: data} }

// LLMText is the text the model sees for this result: Text when the tool
// rendered one, otherwise the envelope (ToLLMMap) as JSON. A marshal failure
// — a Data value that is not JSON-representable — yields a fixed error
// envelope rather than an empty result, so the transcript never carries a
// tool_result with no content.
func (r ToolResult) LLMText() string {
	if r.Text != "" {
		return r.Text
	}
	payload, err := json.Marshal(r.ToLLMMap())
	if err != nil {
		return `{"ok":false,"error":"marshal_failed"}`
	}
	return string(payload)
}

func ErrResult(code, detail string) ToolResult {
	return ToolResult{OK: false, Error: code, Detail: detail}
}

// AbortedErrorCode is the error code of a tool call cut short because its
// context ended.
const AbortedErrorCode = "aborted"

// AbortedResult is the result every built-in tool, and the runner, returns for
// a call cut short because its context ended. The text is visible to the
// model, so it is defined once.
func AbortedResult() ToolResult {
	return ErrResult(AbortedErrorCode, "Operation aborted")
}

// ToLLMMap strips Metadata and Terminate. Providers receive only the payload.
func (r ToolResult) ToLLMMap() map[string]any {
	m := map[string]any{"ok": r.OK}
	if r.Data != nil {
		m["data"] = r.Data
	}
	if r.Error != "" {
		m["error"] = r.Error
	}
	if r.Detail != "" {
		m["detail"] = r.Detail
	}
	return m
}

type ToolMetadata struct {
	Truncated   bool   `json:"truncated,omitzero"`
	TruncatedBy string `json:"truncated_by,omitzero"` // "lines" | "bytes"
	TotalBytes  int64  `json:"total_bytes,omitzero"`
	TotalLines  int64  `json:"total_lines,omitzero"`
	SpillPath   string `json:"spill_path,omitzero"`
	DurationMS  int64  `json:"duration_ms,omitzero"`
	ExitCode    *int   `json:"exit_code,omitzero"`
	Outcome     string `json:"outcome,omitzero"` // ok|exit|signal|timeout|abort
	LineEnding  string `json:"line_ending,omitzero"`
}

// Clone returns a deep copy of m, including a fresh ExitCode pointer. Nil
// returns nil.
func (m *ToolMetadata) Clone() *ToolMetadata {
	if m == nil {
		return nil
	}
	c := *m
	if m.ExitCode != nil {
		v := *m.ExitCode
		c.ExitCode = &v
	}
	return &c
}

// IsEmpty reports whether m is nil or has every field at its zero value
// (including a nil ExitCode pointer). An empty metadata carries no
// information and is treated as nil on the message.
func (m *ToolMetadata) IsEmpty() bool {
	if m == nil {
		return true
	}
	return !m.Truncated &&
		m.TruncatedBy == "" &&
		m.TotalBytes == 0 &&
		m.TotalLines == 0 &&
		m.SpillPath == "" &&
		m.DurationMS == 0 &&
		m.ExitCode == nil &&
		m.Outcome == "" &&
		m.LineEnding == ""
}

// ---------------------------------------------------------- exposure policy

type NoToolsMode string

const (
	NoToolsNone    NoToolsMode = ""
	NoToolsBuiltin NoToolsMode = "builtin"
	NoToolsAll     NoToolsMode = "all"
)

// ToolPolicy is the five-field tool exposure policy Resolve applies,
// uniformly to built-in and caller-supplied tools.
type ToolPolicy struct {
	// Tools, when non-nil (INCLUDING empty), is used verbatim and bypasses
	// everything below. Non-nil-but-empty is distinct from nil.
	Tools        []Tool
	ToolNames    []string // nil means the default built-in set
	ExcludeTools []string
	NoTools      NoToolsMode
	CustomTools  []Tool
}

// ------------------------------------------------------------ interception

// BeforeToolCallContext is handed to the single tool-authorization boundary.
// Arguments are already validated and coerced.
type BeforeToolCallContext struct {
	ToolName  string
	ToolUseID string
	// ParentToolUseID and ParentToolName identify the wrapper call that made
	// this call through CallNested. Both are empty for a call the model made
	// directly.
	ParentToolUseID string
	ParentToolName  string
	Tool            Tool
	Arguments       map[string]any
	// RawInput is the model's own bytes, key order intact.
	RawInput  json.RawMessage
	Assistant *AssistantMessage
	Batch     []ToolUseBlock
	Index     int
	TurnCount int
}

type BeforeToolCallDecision struct {
	Block bool
	// Terminate is honoured ONLY when Block is set.
	Terminate bool
	Reason    string
	// Arguments, when non-nil, replaces Arguments. The interceptor may widen
	// as well as narrow.
	Arguments map[string]any
}

type AfterToolCallContext struct {
	ToolName  string
	ToolUseID string
	// ParentToolUseID and ParentToolName are as in BeforeToolCallContext.
	ParentToolUseID string
	ParentToolName  string
	Arguments       map[string]any
	Result          *ToolResultMessage // mutable in place
	Elapsed         time.Duration
	// ToolResult is the handler's result as returned, after panic and
	// Handler-error conversion, passed by value. It is read-only: changing
	// it (or anything reached through its Metadata pointer) has no effect
	// on the emitted, persisted or stop-policy message. Result remains the
	// one mutable record and already carries Metadata.
	ToolResult ToolResult
}

type AfterToolCallDecision struct {
	// Terminate is *bool because nil means "no opinion".
	Terminate *bool
}

type BeforeToolCall func(ctx context.Context, in BeforeToolCallContext) BeforeToolCallDecision
type AfterToolCall func(ctx context.Context, in AfterToolCallContext) AfterToolCallDecision

const BlockErrorCode = "blocked_by_policy"

// BatchTerminates is a batch's vote to end the run: an AND over finalized
// results. An empty batch never terminates. OR semantics are the
// obvious-but-wrong default: the model emits N parallel calls, and a
// unilateral finish would compute N-1 results it never sees.
func BatchTerminates(votes []bool) bool {
	if len(votes) == 0 {
		return false
	}
	for _, v := range votes {
		if !v {
			return false
		}
	}
	return true
}

// ReachableTools returns tools and everything they reach through
// ReachableTools, transitively, each name once, in order of first appearance
// (depth first). It is the one answer to "what can this tool set call",
// however deeply wrappers nest.
func ReachableTools(tools []Tool) []Tool {
	var out []Tool
	seen := map[string]bool{}
	var walk func([]Tool)
	walk = func(ts []Tool) {
		for _, t := range ts {
			if seen[t.Name] {
				continue
			}
			seen[t.Name] = true
			out = append(out, t)
			walk(t.ReachableTools)
		}
	}
	walk(tools)
	return out
}

// Named returns the tools of ts called names, in the order of names, each a
// value copy: the result shares nothing with ts. It looks only at the
// top-level entries of ts, never at ReachableTools, so a wrapper's tools are
// reached through the wrapper and the policy that prunes them stays in force;
// when ts holds a name twice, the first wins. With no names the result is
// empty and non-nil.
//
// A name that ts does not hold, or one that names repeats, is an error and
// the result is nil. The error for a missing name quotes every missing name,
// in the order of names, and lists the names ts does hold, in ts order,
// because the usual mistake is a typo or a qualified MCP name
// (server__tool) and the set as given fixes it in one step.
func Named(ts []Tool, names ...string) ([]Tool, error) {
	out := make([]Tool, 0, len(names))
	var missing []string
	for _, n := range names {
		i := slices.IndexFunc(ts, func(t Tool) bool { return t.Name == n })
		if i < 0 {
			missing = append(missing, fmt.Sprintf("%q", n))
			continue
		}
		out = append(out, ts[i])
	}
	if len(missing) > 0 {
		held := "the set is empty"
		if len(ts) > 0 {
			have := make([]string, len(ts))
			for i, t := range ts {
				have[i] = t.Name
			}
			held = "the set holds: " + strings.Join(have, ", ")
		}
		return nil, fmt.Errorf("core: no tool named %s; %s", strings.Join(missing, ", "), held)
	}
	seen := make(map[string]bool, len(names))
	for _, n := range names {
		if seen[n] {
			return nil, fmt.Errorf("core: tool %q is named more than once", n)
		}
		seen[n] = true
	}
	return out, nil
}

// ------------------------------------------------------------ nested calls

// NestedCaller runs tool calls on behalf of a wrapper tool — one that
// declares ReachableTools — through the same pipeline as a call the model
// makes: argument preparation and validation, BeforeToolCall, the handler,
// AfterToolCall and the execution events.
//
// Call returns one result per call, in the order of calls. A call that fails
// — unknown to the wrapper, invalid, blocked, aborted, a handler error — is
// a result with OK false, never a Go error. The error is for the wrapper as a
// whole: ErrTerminated when an interceptor voted to end the run.
type NestedCaller interface {
	Call(ctx context.Context, calls ...ToolUseBlock) ([]ToolResult, error)
}

type nestedCallerKey struct{}

// WithNestedCaller attaches c to ctx. An agent run or a Runner does this for
// every tool that declares ReachableTools before calling it, so a tool
// implementation never constructs a NestedCaller itself.
func WithNestedCaller(ctx context.Context, c NestedCaller) context.Context {
	return context.WithValue(ctx, nestedCallerKey{}, c)
}

// CallNested runs calls through the NestedCaller on ctx. With none attached
// — the tool declares no ReachableTools, or is invoked by something that is
// neither an agent run nor a Runner — it runs nothing and returns
// ErrNoNestedCaller.
func CallNested(ctx context.Context, calls ...ToolUseBlock) ([]ToolResult, error) {
	c, ok := ctx.Value(nestedCallerKey{}).(NestedCaller)
	if !ok || c == nil {
		return nil, ErrNoNestedCaller
	}
	return c.Call(ctx, calls...)
}
