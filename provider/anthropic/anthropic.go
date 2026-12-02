// Package anthropic implements the Anthropic Messages wire API.
//
// It is keyed by WIRE API, not by vendor: the same implementation serves
// Anthropic direct and any gateway that speaks Messages.
package anthropic

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/agent-fox-dev/agentkit-go/core"
	"github.com/agent-fox-dev/agentkit-go/provider"
	"github.com/agent-fox-dev/agentkit-go/schema"
)

// API is the wire API id.
const API core.API = "anthropic-messages"

// DefaultMaxTokens is sent when neither the request nor the model bounds the
// output. max_tokens is REQUIRED on this wire and 0 is rejected, so a
// hand-built Model with no output cap still needs a positive number; this one
// is sized so a normal answer fits.
const DefaultMaxTokens = 4096

// ---------------------------------------------------------------- wire types
//
// Every struct below uses `omitzero` with pointers for optional scalars, never
// `omitempty` on a bare value. The difference is not cosmetic:
// `omitempty` on a bare float64 DROPS an explicit temperature of 0, turning
// "be deterministic" into "use the provider default".

type request struct {
	// Model is omitzero because the Vertex deployment names the model in the
	// URL and REJECTS the body field. Every direct request sets it, so the
	// key never disappears from a request that needs it.
	Model string `json:"model,omitzero"`
	// AnthropicVersion is the Vertex deployment's version, which lives in the
	// body where the direct API's lives in the anthropic-version header. It is
	// empty — and therefore absent — on every direct request.
	AnthropicVersion string      `json:"anthropic_version,omitzero"`
	MaxTokens        int         `json:"max_tokens"`
	System           []sysBlock  `json:"system,omitzero"`
	Messages         []message   `json:"messages"`
	Tools            []tool      `json:"tools,omitzero"`
	ToolChoice       *toolChoice `json:"tool_choice,omitzero"`
	Temperature      *float64    `json:"temperature,omitzero"`
	TopP             *float64    `json:"top_p,omitzero"`
	// StopSequences is core.Request.StopSequences. Dropping it silently, as
	// this did until the request golden test showed the field missing
	// from the body, means a caller's stop condition never takes effect and
	// nothing says so.
	StopSequences []string  `json:"stop_sequences,omitzero"`
	Stream        bool      `json:"stream"`
	Thinking      *thinking `json:"thinking,omitzero"`
	// OutputConfig carries the effort level for a row whose thinking ladder
	// speaks effort tokens. It is emitted alongside {"type":"adaptive"} and
	// never alongside a budget: the two are different generations of the
	// same control, and a model accepts one or the other.
	OutputConfig *outputConfig `json:"output_config,omitzero"`
	// ContextManagement asks the API to clear old tool results before the
	// model reads the transcript (Options.ClearToolUses).
	ContextManagement *contextManagement `json:"context_management,omitzero"`
	// immediateTools is the count of leading non-deferred tools. It is
	// unexported and therefore never marshalled; StampCacheControl reads it to
	// find the last tool eligible for a breakpoint.
	immediateTools int
	// prefixEnd locates the last block of the encoded prefix (message and
	// block index), or is {-1, -1} with no prefix. StampCacheControl puts a
	// breakpoint there.
	prefixEnd [2]int
	// betas are the anthropic-beta values this body needs. They travel in a
	// header, not in the body, so the field is unexported and never
	// marshalled; Stream sends them beside Options.Betas.
	betas []string
}

// BetaContextManagement is the beta server-side context editing needs
// (Options.ClearToolUses).
const BetaContextManagement = "context-management-2025-06-27"

// contextManagement is the request's context_management object.
type contextManagement struct {
	Edits []contextEdit `json:"edits"`
}

// contextEdit is one context-editing strategy. An absent key leaves the
// API's default for it.
type contextEdit struct {
	Type            string     `json:"type"` // "clear_tool_uses_20250919"
	Trigger         *editCount `json:"trigger,omitzero"`
	Keep            *editCount `json:"keep,omitzero"`
	ClearAtLeast    *editCount `json:"clear_at_least,omitzero"`
	ExcludeTools    []string   `json:"exclude_tools,omitzero"`
	ClearToolInputs bool       `json:"clear_tool_inputs,omitzero"`
}

// editCount is a threshold of a context edit: a number of input tokens or of
// tool uses.
type editCount struct {
	Type  string `json:"type"` // "input_tokens" | "tool_uses"
	Value int    `json:"value"`
}

// ClearToolUses configures server-side clearing of old tool results (the
// clear_tool_uses_20250919 context edit). Past the trigger the API replaces
// the oldest tool results with a placeholder before the model reads the
// transcript; the transcript the embedder holds, and sends, is unchanged, so
// nothing is lost from the session log and the edit is not one the API holds
// against replayed thinking blocks. A zero field leaves the API's default.
//
// Clearing rewrites the prompt cache from the first cleared result on, so
// ClearAtLeastInputTokens is how an embedder makes each clearing worth the
// cache it costs.
type ClearToolUses struct {
	// TriggerInputTokens is the input size past which clearing starts.
	TriggerInputTokens int
	// KeepToolUses is how many of the most recent tool uses keep their
	// results.
	KeepToolUses int
	// ClearAtLeastInputTokens is the least a clearing must free; one that
	// would free less is not made.
	ClearAtLeastInputTokens int
	// ExcludeTools names tools whose results are never cleared.
	ExcludeTools []string
	// ClearToolInputs also clears the arguments of the cleared calls.
	ClearToolInputs bool
}

// wire is c as the request's context_management object.
func (c *ClearToolUses) wire() *contextManagement {
	count := func(typ string, n int) *editCount {
		if n <= 0 {
			return nil
		}
		return &editCount{Type: typ, Value: n}
	}
	return &contextManagement{Edits: []contextEdit{{
		Type:            "clear_tool_uses_20250919",
		Trigger:         count("input_tokens", c.TriggerInputTokens),
		Keep:            count("tool_uses", c.KeepToolUses),
		ClearAtLeast:    count("input_tokens", c.ClearAtLeastInputTokens),
		ExcludeTools:    c.ExcludeTools,
		ClearToolInputs: c.ClearToolInputs,
	}}}
}

// BetaInlineTools is the beta a tool defined in a message needs: the
// tool_addition block a late-added tool is declared with (see
// Options.InlineToolChanges).
const BetaInlineTools = "inline-tools-2026-09-15"

// bodyOptions are what the provider's configuration, and the deployment a
// request goes to, add to a request body.
type bodyOptions struct {
	retention core.CacheRetention
	prefix    *provider.ToolPrefix
	nonStrict []string
	// inlineTools declares a late-added tool in a message instead of in
	// tools.
	inlineTools bool
	// eagerInput streams every tool's arguments as they are generated.
	eagerInput bool
	// clearToolUses turns on server-side clearing of old tool results.
	clearToolUses *ClearToolUses
}

type thinking struct {
	// Type is "enabled" (with a budget), "adaptive" (with an effort in
	// output_config, or none), "disabled", or "between_tools" (thinking off on
	// models that reject "disabled").
	Type         string `json:"type"`
	BudgetTokens *int   `json:"budget_tokens,omitzero"`
}

type outputConfig struct {
	Effort string `json:"effort,omitzero"` // low | medium | high | xhigh | max
}

type sysBlock struct {
	Type         string        `json:"type"`
	Text         string        `json:"text"`
	CacheControl *cacheControl `json:"cache_control,omitzero"`
}

type cacheControl struct {
	Type string `json:"type"`         // "ephemeral"
	TTL  string `json:"ttl,omitzero"` // "1h" for long retention
}

type message struct {
	// Role is "user" or "assistant", or "system" for the message a tool
	// defined mid-conversation is declared in.
	Role    string  `json:"role"`
	Content []block `json:"content"`
}

// block is the wire content block. It is a single struct with omitted fields
// rather than a union, because that is the shape Anthropic accepts and the
// canonical union has already been resolved by the time we get here.
type block struct {
	Type string `json:"type"`

	Text string `json:"text,omitzero"`

	// tool_use
	ID    string          `json:"id,omitzero"`
	Name  string          `json:"name,omitzero"`
	Input json.RawMessage `json:"input,omitzero"`

	// tool_result
	ToolUseID string  `json:"tool_use_id,omitzero"`
	Content   []block `json:"content,omitzero"`
	IsError   bool    `json:"is_error,omitzero"`

	// thinking. Thinking and Data are pointers because they are REQUIRED on
	// the block types that carry them, and an empty one is a value the model
	// really sends: a thinking block whose summary came out empty still
	// arrives signed and still has to be replayed. A plain string would be
	// dropped by omitzero and produce `{"type":"thinking","signature":"…"}`,
	// which the Messages API rejects with
	// `content.0.thinking.thinking: Field required` — the same shape of 400
	// an empty tool_result placeholder used to cause. A nil pointer omits the
	// key; a pointer to "" writes it.
	Thinking  *string `json:"thinking,omitzero"`
	Signature string  `json:"signature,omitzero"`
	Data      *string `json:"data,omitzero"` // redacted_thinking

	// tool_addition
	Tool *toolChange `json:"tool,omitzero"`

	CacheControl *cacheControl `json:"cache_control,omitzero"`
}

// toolChange is what a tool_addition block adds: a tool defined by value,
// its definition being the same object a tools entry holds.
type toolChange struct {
	Type       string `json:"type"` // "tool_definition"
	Definition *tool  `json:"definition"`
}

type tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitzero"`
	InputSchema json.RawMessage `json:"input_schema"`
	// Strict is true for every tool that fits strict mode's limits and is not
	// named in Options.NonStrictTools: the API then guarantees the model's
	// arguments match the input schema (see strictTools for the limits). A
	// tool's output schema, reachable tools and terminating flag are not on
	// core.ToolWire, so they cannot reach this struct.
	Strict bool `json:"strict"`
	// EagerInputStreaming has the API stream the tool's arguments as the
	// model writes them instead of buffering each parameter until it is
	// whole: the first fragment of a long argument (a file body) arrives at
	// once instead of after the model has finished it. The API then no longer
	// checks the arguments are valid JSON, so the decoder does: arguments it
	// had to repair are never run (see decodeState.finish).
	EagerInputStreaming bool          `json:"eager_input_streaming,omitzero"`
	CacheControl        *cacheControl `json:"cache_control,omitzero"`
	// There is deliberately no defer_loading here. `defer_loading: true`
	// HIDES the tool from the model until a tool-search server tool or a
	// tool_addition by reference surfaces it, and sending it without either
	// made every late-added tool invisible for the rest of the session. A
	// tool that appeared mid-session is declared one of two ways instead; see
	// buildRequest.
}

// wireSchema marshals a tool's schema for the wire: in the strict subset
// when the schema has one, since the API refuses a strict tool whose object
// schemas do not set additionalProperties to false and list every property
// as required, and as written when it has none. The rewritten form is also
// what a tool strictTools leaves non-strict is sent with, so whether a tool
// is strict never changes its schema bytes. StrictSubset works on a clone, so
// the schema the validator reads is intact.
func wireSchema(s *schema.Schema) (json.RawMessage, error) {
	c, err := schema.StrictSubset(s)
	if err != nil {
		var rw *schema.StrictRewriteError
		if errors.As(err, &rw) {
			return json.Marshal(s)
		}
		return nil, err
	}
	dropUnsupportedBounds(c)
	return json.Marshal(c)
}

// Strict mode's limits, totalled over every strict tool in one request. A
// request over any of them is refused with a 400, whatever the tools are.
// There is no optional-parameter count to keep: the strict rewrite lists
// every property as required, and widens each formerly optional one into a
// union with null, which maxStrictUnions counts.
const (
	maxStrictTools  = 20
	maxStrictUnions = 16
)

// strictTools decides which tools are declared strict: each, in the order
// they are sent, whose schema has a strict form, that is not named in
// nonStrict (Options.NonStrictTools), and that still fits the limits beside
// the tools before it. A tool that does not is sent without the flag, and one
// named in nonStrict spends none of the limits.
//
// The limits counted here are the API's tool and union limits. The API also
// refuses a request whose strict tools compile to too large a grammar, and
// publishes no number for that: a complex schema can be refused beside tools
// that are small alone. An embedder whose request is refused for it names the
// simple tools in Options.NonStrictTools, to leave the budget to the complex
// ones.
//
// A tool sent without the flag still has its arguments validated against its
// schema when they arrive, so what it loses is the API's guarantee that the
// first attempt is valid, not the validation. The order makes the choice
// stable from turn to turn, which keeps the cached tool prefix
// byte-identical, and puts an embedder's own tools, declared first, ahead of
// the built-in ones.
func strictTools(ts []core.ToolWire, nonStrict []string) map[string]bool {
	strict := make(map[string]bool, len(ts))
	unions := 0
	for _, t := range ts {
		if len(strict) == maxStrictTools {
			break
		}
		if slices.Contains(nonStrict, t.Name) || !schema.StrictSubsetOK(t.InputSchema) {
			continue
		}
		n := strictUnions(t.InputSchema)
		if unions+n > maxStrictUnions {
			continue
		}
		unions += n
		strict[t.Name] = true
	}
	return strict
}

// strictUnions counts the parameters of s that are a union once s is in the
// strict subset: every anyOf and every nullable type, and every optional
// property the rewrite widens into a union with null. It reads s as written,
// mirroring the rewrite instead of running it, so a turn does not pay for a
// clone of every schema to learn a number that did not change.
func strictUnions(s *schema.Schema) int {
	if s == nil {
		return 0
	}
	n := 0
	if s.Nullable || len(s.AnyOf) > 0 {
		n++
	}
	object := s.Type == schema.TypeObject || (s.Type == schema.TypeNone && len(s.Properties) > 0)
	for _, name := range s.PropertyList() {
		p := s.Properties[name]
		if object && p != nil && !p.Nullable && !s.IsRequired(name) {
			n++
		}
		n += strictUnions(p)
	}
	n += strictUnions(s.Items)
	for _, a := range s.AnyOf {
		n += strictUnions(a)
	}
	return n
}

// supportedFormats is the closed list of string formats strict mode accepts.
var supportedFormats = map[string]bool{"date-time": true, "time": true, "date": true,
	"duration": true, "email": true, "hostname": true, "uri": true,
	"ipv4": true, "ipv6": true, "uuid": true}

// dropUnsupportedBounds removes the constraints strict mode answers 400 to
// (numeric bounds, string lengths, array sizes beyond minItems 0 or 1, a
// format off the supported list) from a schema StrictSubset already cloned.
// Each is appended to the description, the way Anthropic's own SDKs do, so the
// model still reads the limit. The tool's schema is the validator's and keeps
// every bound: a call that breaks one comes back as an error the model fixes.
func dropUnsupportedBounds(s *schema.Schema) {
	if s == nil {
		return
	}
	var notes []string
	num := func(name string, v **float64) {
		if *v != nil {
			notes = append(notes, name+": "+strconv.FormatFloat(**v, 'g', -1, 64))
			*v = nil
		}
	}
	size := func(name string, v **int) {
		if *v != nil {
			notes = append(notes, name+": "+strconv.Itoa(**v))
			*v = nil
		}
	}
	num("minimum", &s.Minimum)
	num("maximum", &s.Maximum)
	num("exclusiveMinimum", &s.ExclusiveMinimum)
	num("exclusiveMaximum", &s.ExclusiveMaximum)
	num("multipleOf", &s.MultipleOf)
	size("minLength", &s.MinLength)
	size("maxLength", &s.MaxLength)
	size("maxItems", &s.MaxItems)
	if s.MinItems != nil && *s.MinItems > 1 {
		size("minItems", &s.MinItems)
	}
	if s.UniqueItems != nil {
		notes = append(notes, "uniqueItems: "+strconv.FormatBool(*s.UniqueItems))
		s.UniqueItems = nil
	}
	if s.Format != "" && !supportedFormats[s.Format] {
		notes = append(notes, "format: "+s.Format)
		s.Format = ""
	}
	if len(notes) > 0 {
		if s.Description != "" {
			s.Description += "\n\n"
		}
		s.Description += "{" + strings.Join(notes, ", ") + "}"
	}
	for _, p := range s.Properties {
		dropUnsupportedBounds(p)
	}
	dropUnsupportedBounds(s.Items)
	for _, a := range s.AnyOf {
		dropUnsupportedBounds(a)
	}
}

// nameSchemaFailure says which tool's schema could not be marshalled, which
// the marshaller, given only a schema, cannot.
func nameSchemaFailure(tools []core.ToolWire, err error) error {
	for _, t := range tools {
		if _, serr := wireSchema(t.InputSchema); serr != nil {
			return fmt.Errorf("anthropic: tool %q: %w", t.Name, serr)
		}
	}
	return err
}

type toolChoice struct {
	Type string `json:"type"` // "auto" | "none"
}

// ------------------------------------------------------------ id normalization

// NormalizeToolCallID rewrites an id into Anthropic's accepted shape:
// characters outside [A-Za-z0-9_-] become '_', truncated to 64. It is the
// function RepairTranscript's rule 5 uses when replaying a transcript produced
// by another provider.
func NormalizeToolCallID(s string) string {
	if s == "" {
		return s
	}
	out := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			return r
		}
		return '_'
	}, s)
	if len(out) > 64 {
		out = out[:64]
	}
	return out
}

// ------------------------------------------------------------ request building

// BuildRequestJSON is the request body for req on m, byte for byte as it is
// sent, with the short cache retention. Replayed tool_use input and replayed
// raw blocks keep the exact bytes they arrived with; json.Marshal of a
// BuildRequest result would compact them.
func BuildRequestJSON(req core.Request, m core.Model) ([]byte, error) {
	return BuildRequestJSONWith(req, m, Options{})
}

// BuildRequestJSONWith is BuildRequestJSON for a provider configured with
// opts: the options that shape the request body (CacheRetention,
// NonStrictTools, InlineToolChanges, EagerToolInput, ClearToolUses) apply, and
// the rest are not read. The body is the one sent to the Anthropic API itself,
// which is what an option left to follow the deployment (InlineToolChanges,
// EagerToolInput) is decided by.
func BuildRequestJSONWith(req core.Request, m core.Model, opts Options) ([]byte, error) {
	body, _, _, err := buildRequest(&m, req, opts.bodyOptions(&m, nil, SourceDirect, true))
	if err != nil {
		return nil, err
	}
	return encodeExact(body)
}

// encodeExact marshals r, splicing every tool_use input's raw bytes back in
// after marshalling: encoding/json compacts the output of a json.RawMessage,
// and those bytes must reach the wire unchanged. r is not modified.
func encodeExact(r *request) ([]byte, error) {
	var nonce [8]byte
	_, _ = rand.Read(nonce[:])
	tag := hex.EncodeToString(nonce[:])
	var raws [][]byte
	placeholder := func(raw []byte) json.RawMessage {
		raws = append(raws, raw)
		return json.RawMessage(fmt.Sprintf(`"agentkit-raw-%s-%d"`, tag, len(raws)-1))
	}
	cp := *r
	cp.Messages = make([]message, len(r.Messages))
	for i, msg := range r.Messages {
		cp.Messages[i] = msg
		cp.Messages[i].Content = make([]block, len(msg.Content))
		for j, b := range msg.Content {
			if b.Type == "tool_use" && len(b.Input) > 0 {
				b.Input = placeholder(b.Input)
			}
			cp.Messages[i].Content[j] = b
		}
	}
	out, err := json.Marshal(&cp)
	if err != nil {
		return nil, err
	}
	for i, raw := range raws {
		out = bytes.Replace(out, []byte(fmt.Sprintf(`"agentkit-raw-%s-%d"`, tag, i)), raw, 1)
	}
	return out, nil
}

// BuildRequest converts a canonical request into the Anthropic wire body. It
// is exported so the golden tests can capture the exact bytes without a
// network call or an API key; BuildRequestJSON returns them as sent.
//
// It runs the transcript repair pass (RepairTranscript) first — that is part
// of the provider contract, not the loop's, because the loop is not running
// when a transcript is loaded from disk.
func BuildRequest(m *core.Model, req core.Request, retention core.CacheRetention) (*request, RepairReport, error) {
	out, rep, _, err := BuildRequestCached(m, req, retention, nil)
	return out, rep, err
}

// BuildRequestCached is BuildRequest with a per-session schema cache
// attached. A nil prefix marshals every schema, which is what BuildRequest
// does and what a one-shot caller wants.
//
// It exists rather than being an internal detail because tool schema
// serialization must be computed once per session and cached, not recomputed
// on every model call: at 128 tools that recomputation is ~0.9 ms of the
// ~1.5 ms it takes to build a request — the dominant term, paid on every
// turn, for bytes that did not change.
func BuildRequestCached(m *core.Model, req core.Request, retention core.CacheRetention,
	prefix *provider.ToolPrefix) (*request, RepairReport, provider.SyncReport, error) {
	return buildRequest(m, req, bodyOptions{retention: retention, prefix: prefix})
}

// buildRequest is BuildRequestCached with the provider's configuration
// applied.
//
// # Tools added mid-session
//
// The wire renders tools, then system, then messages, and a cache entry
// covers everything rendered before its breakpoint. So ANY change to the
// tools array, an appended tool included, rewrites the cache of the system
// prompt and of the whole transcript; and on the models that bind a thinking
// block to the tools it was produced with, it makes every earlier thinking
// block invalid, which is a 400 when one is replayed.
//
// With bo.inlineTools a late-added tool therefore never enters tools: it is
// declared by a tool_addition block in a system message at the point of the
// transcript where it appeared, and tools stays byte-identical for the
// session. Without it (a model or a deployment that has no such block) the
// tool is appended after the established ones, which keeps only the cached
// tool list up to the breakpoint on the last of those.
func buildRequest(m *core.Model, req core.Request, bo bodyOptions) (*request, RepairReport, provider.SyncReport, error) {
	var sync provider.SyncReport
	repaired, rep := RepairTranscript(req.Messages, TargetFor(m, NormalizeToolCallID))

	out := &request{
		Model:         m.ID,
		prefixEnd:     [2]int{-1, -1},
		Temperature:   req.Temperature,
		TopP:          req.TopP,
		StopSequences: req.StopSequences,
		Stream:        true,
	}
	// The current generation rejects temperature and top_p outright (a 400
	// naming the field), and the catalog row records that as
	// compat.supports_sampling: false. Dropping them is the only request that
	// is not an error; the caller's knob simply has no counterpart on this
	// model.
	if !parseCompat(m).supportsSampling() {
		out.Temperature, out.TopP = nil, nil
	}

	// The caller's max_tokens is an UPPER BOUND, capped at the model's output
	// cap from its catalog row. The wire requires the field, so an absent
	// request value falls back to that cap and never to 0.
	requested := 0
	if req.MaxTokens != nil {
		requested = *req.MaxTokens
	}
	out.MaxTokens = requested
	if out.MaxTokens <= 0 || (m.MaxOutputTokens > 0 && out.MaxTokens > m.MaxOutputTokens) {
		out.MaxTokens = m.MaxOutputTokens
	}
	if out.MaxTokens <= 0 {
		out.MaxTokens = DefaultMaxTokens
	}

	for _, b := range req.System {
		if tb, ok := b.(core.TextBlock); ok {
			out.System = append(out.System, sysBlock{Type: "text", Text: tb.Text})
		}
	}

	// Immediate tools first, deferred tools after or, with bo.inlineTools,
	// not in tools at all.
	split := provider.SplitDeferredTools(req.Tools, req.Messages)
	out.immediateTools = len(split.Immediate)
	// ONE Sync over the whole tool list, before the split. Syncing the two
	// halves separately would make each call see the other half as removed —
	// reporting a prefix invalidation on every turn and evicting the very
	// entries the cache exists to keep.
	schemas, srep, err := bo.prefix.SyncWith(req.Tools, wireSchema)
	if err != nil {
		return nil, rep, sync, nameSchemaFailure(req.Tools, err)
	}
	sync = srep
	byName := make(map[string]json.RawMessage, len(req.Tools))
	for i, tw := range req.Tools {
		byName[tw.Name] = schemas[i]
	}
	// Both halves are ordinary, model-visible tools, and whether one is strict
	// does not depend on where it is declared.
	strict := strictTools(append(slices.Clone(split.Immediate), split.Deferred...), bo.nonStrict)
	wireTool := func(tw core.ToolWire) tool {
		return tool{Name: tw.Name, Description: tw.Description,
			InputSchema: byName[tw.Name], Strict: strict[tw.Name], EagerInputStreaming: bo.eagerInput}
	}
	for _, tw := range split.Immediate {
		out.Tools = append(out.Tools, wireTool(tw))
	}
	var additions map[string]tool
	if bo.inlineTools {
		out.betas = append(out.betas, BetaInlineTools)
		additions = make(map[string]tool, len(split.Deferred))
		for _, tw := range split.Deferred {
			additions[tw.Name] = wireTool(tw)
		}
	}

	var declared map[string]bool
	out.Messages, out.prefixEnd, declared = encodeWithPrefix(req.Prefix, repaired, m, additions)
	// A nil messages array is not an empty one on the wire: `"messages":null`
	// is a 400 where `[]` is merely an empty (also rejected, but by a message
	// that says so) transcript.
	if out.Messages == nil {
		out.Messages = []message{}
	}
	// A deferred tool no message declared goes after the established ones:
	// every one of them without bo.inlineTools, and otherwise one whose marker
	// the repair pass dropped with its result, which must not lose the tool.
	for _, tw := range split.Deferred {
		if !declared[tw.Name] {
			out.Tools = append(out.Tools, wireTool(tw))
		}
	}

	// ToolChoice absent is NOT auto: a provider must not invent a selection
	// when the field is empty. A forced choice — any, or one named tool — is
	// never sent: current models reject it with a 400, so only auto and none
	// reach the wire.
	switch req.ToolChoice {
	case core.ToolChoiceAuto:
		out.ToolChoice = &toolChoice{Type: "auto"}
	case core.ToolChoiceNone:
		out.ToolChoice = &toolChoice{Type: "none"}
	}

	if bo.clearToolUses != nil {
		out.ContextManagement = bo.clearToolUses.wire()
		out.betas = append(out.betas, BetaContextManagement)
	}

	StampCacheControl(out, bo.retention, m)
	// Thinking is part of the request body, not the deployment, so it is
	// applied here — where BuildRequest, the goldens' and the differential
	// harness's capture point, sees it — rather than in Stream.
	applyThinking(out, m, req.Effort)
	return out, rep, sync, nil
}

// encodeWithPrefix encodes the prefix ahead of the history and reports where
// the prefix's last block landed. The two are encoded separately, so no block
// moves between them; when the prefix ends and the history begins with the
// same role, the history's first message is joined onto the prefix's last,
// because consecutive turns of one role are one turn on the wire.
//
// additions are the tools the history declares in a message (see
// encodeHistory), and the third result names the ones it did declare.
func encodeWithPrefix(prefix, history core.Messages, m *core.Model,
	additions map[string]tool) ([]message, [2]int, map[string]bool) {
	end := [2]int{-1, -1}
	rest, declared := encodeHistory(history, additions)
	if len(prefix) == 0 {
		return rest, end, declared
	}
	repairedPrefix, _ := RepairTranscript(prefix, TargetFor(m, NormalizeToolCallID))
	out := encodeMessages(repairedPrefix)
	if n := len(out); n > 0 && len(out[n-1].Content) > 0 {
		end = [2]int{n - 1, len(out[n-1].Content) - 1}
	}
	if n := len(out); n > 0 && len(rest) > 0 && out[n-1].Role == rest[0].Role {
		out[n-1].Content = append(out[n-1].Content, rest[0].Content...)
		rest = rest[1:]
	}
	return append(out, rest...), end, declared
}

// StampCacheControl places the prompt-cache breakpoints.
//
// Three placements, and a fourth when the request carries a Prefix, all
// recomputed on EVERY request:
//
//  1. the LAST system block only — a marker caches everything rendered
//     before it, and the wire renders tools, then system, then messages, so
//     one breakpoint here covers the tool list and the whole system prompt
//     together. Stamping every system block spent one of the four
//     breakpoints per block, and a prompt with three or more blocks pushed
//     the request over the limit;
//  2. the last IMMEDIATE tool — the marker covers all preceding tools, so
//     one breakpoint suffices and the budget is not spent on the tool list;
//  3. the last content block of the last message, when that message is a user
//     message and the block is text, image or tool_result.
//
// The fourth is the last block of the encoded Prefix: the prefix is the same
// on every request, so its end is a stable breakpoint.
//
// Placement 3 is a ROLLING breakpoint: it moves forward every turn, extending
// the cached prefix to include the previous turn's tool results. That is the
// whole point. The "optimization" of recomputing only when the system prompt
// or tool list changes produces a static prefix-only breakpoint, which re-pays
// full input price on the entire growing transcript — the dominant cost in
// exactly the multi-turn agent workload this SDK exists for.
//
// Under CacheRetentionLong the 1h TTL goes on every placement but the rolling
// one. The rolling breakpoint stays at the default 5-minute TTL: it is
// rewritten every turn anyway, a 1h write bills at twice the 5m rate, and the
// wire requires every 1h entry to precede every 5m one — which tools ->
// system -> messages order satisfies exactly when the last breakpoint is the
// short one.
func StampCacheControl(r *request, retention core.CacheRetention, m *core.Model) {
	if retention == core.CacheRetentionNone {
		return
	}
	short := &cacheControl{Type: "ephemeral"}
	prefix := short
	if retention == core.CacheRetentionLong && supportsLongRetention(m) {
		prefix = &cacheControl{Type: "ephemeral", TTL: "1h"}
	}

	if n := len(r.System); n > 0 {
		r.System[n-1].CacheControl = prefix
	}
	// The breakpoint goes on the last IMMEDIATE tool, not the last tool.
	// A deferred tool sits after the prefix by construction;
	// stamping it would place the breakpoint past the very content the
	// deferral exists to keep cached.
	if n := r.immediateTools; n > 0 && n <= len(r.Tools) {
		r.Tools[n-1].CacheControl = prefix
	}
	if i, j := r.prefixEnd[0], r.prefixEnd[1]; i >= 0 && i < len(r.Messages) && j < len(r.Messages[i].Content) {
		// The prefix is the same on every request, so its end is a stable
		// breakpoint the rolling one below moves away from.
		r.Messages[i].Content[j].CacheControl = prefix
	}
	// A system message declaring a late-added tool may follow the final user
	// turn; the rolling breakpoint stays on that turn, and the declaration is
	// covered from the next request on.
	n := len(r.Messages)
	for n > 0 && r.Messages[n-1].Role == "system" {
		n--
	}
	if n > 0 {
		last := &r.Messages[n-1]
		if last.Role == "user" && len(last.Content) > 0 {
			lb := &last.Content[len(last.Content)-1]
			switch lb.Type {
			case "text", "image", "tool_result":
				lb.CacheControl = short
			}
		}
	}
}

// compat is the subset of a catalog row's compat object this adapter reads.
// Absent keys take the conservative default; an unparseable object reads as
// wholly absent rather than failing the request.
type compat struct {
	SupportsLongCacheRetention *bool `json:"supports_long_cache_retention"`
	// SupportsSampling is false on rows whose model rejects temperature and
	// top_p (the Claude 4.7+ generation). Absent means true.
	SupportsSampling *bool `json:"supports_sampling"`
	// SupportsToolChanges is true on rows whose model takes a tool_addition
	// block in a system message. Absent means false.
	SupportsToolChanges bool `json:"supports_tool_changes"`
}

func parseCompat(m *core.Model) compat {
	var c compat
	if m == nil || len(m.Compat) == 0 {
		return c
	}
	if err := json.Unmarshal(m.Compat, &c); err != nil {
		return compat{}
	}
	return c
}

func (c compat) supportsSampling() bool {
	return c.SupportsSampling == nil || *c.SupportsSampling
}

func supportsLongRetention(m *core.Model) bool {
	c := parseCompat(m)
	return c.SupportsLongCacheRetention == nil || *c.SupportsLongCacheRetention
}

// encodeMessages converts the canonical transcript into this wire's messages.
//
// Consecutive ToolResultMessages are COALESCED into ONE {"role":"user"}
// message holding all their tool_result blocks. Splitting them across messages
// silently degrades parallel tool call quality. That is a wire rule, not a
// loop invariant: true here and false for OpenAI, which mandates one message
// per result.
//
// Consecutive USER messages are also coalesced, because compaction produces
// them: it prepends a summary UserMessage to a suffix that, when the cut lands
// on a user message (which compaction's turn splitting actively tries to
// produce), begins with another UserMessage. Anthropic rejects two adjacent
// user turns, so without this the first compacted request 400s.
func encodeMessages(ms core.Messages) []message {
	out, _ := encodeHistory(ms, nil)
	return out
}

// encodeHistory is encodeMessages for a history that declares tools in
// messages: additions holds the late-added tools by name, and each is
// declared where the tool result that marked it (AddedToolNames) sits, by a
// tool_addition block in a system message. The second result names the tools
// declared.
//
// A system message must follow a user message and be the last message or be
// followed by an assistant one. A marker is on a tool result, which is a user
// block, so the declarations it starts are held until the user turn is
// complete (later results and user messages join it) and written just before
// the next assistant message, or at the end.
func encodeHistory(ms core.Messages, additions map[string]tool) ([]message, map[string]bool) {
	var out []message
	var pending []block
	declared := map[string]bool{}
	flush := func() {
		if len(pending) > 0 {
			out = append(out, message{Role: "system", Content: pending})
			pending = nil
		}
	}

	appendTo := func(role string, blocks ...block) {
		if n := len(out); n > 0 && out[n-1].Role == role {
			out[n-1].Content = append(out[n-1].Content, blocks...)
			return
		}
		out = append(out, message{Role: role, Content: blocks})
	}

	for _, m := range ms {
		switch v := m.(type) {
		case core.UserMessage:
			b := encodeBlocks(v.Content)
			if len(b) == 0 {
				// Every block was dropped (empty text, unmodelled raw), and
				// `"content":[]` is a 400. A skipped user turn keeps role
				// alternation intact whenever the neighbours already
				// alternated, which is the only way the transcript could
				// have been valid before the message was emptied.
				continue
			}
			appendTo("user", b...)

		case core.AssistantMessage:
			b := encodeBlocks(v.Content)
			if len(b) == 0 {
				// Anthropic rejects an assistant turn with empty content.
				continue
			}
			flush()
			appendTo("assistant", b...)

		case core.ToolResultMessage:
			// A tool result is a USER-role block on this wire.
			//
			// Ordinary content on the result nests inside the tool_result
			// block when it is text or image, and is displaced into siblings
			// positioned AFTER every tool_result block otherwise — Anthropic
			// rejects the interleaved mix.
			inner, displaced := splitResultContent(v.Content)
			tr := block{
				Type:      "tool_result",
				ToolUseID: v.ToolUseID,
				Content:   inner,
				IsError:   v.IsError,
			}
			appendTo("user", tr)
			// Displaced blocks must come after ALL tool_result blocks in the
			// message, and a later result of the same run is appended after
			// an earlier result's displaced blocks, so the message is put
			// back in that order after every result, not only after one that
			// displaced something. For a message of results alone it is the
			// identity.
			n := len(out) - 1
			out[n].Content = reorderToolResultsFirst(append(out[n].Content, displaced...))
			for _, name := range v.AddedToolNames {
				if t, ok := additions[name]; ok && !declared[name] {
					declared[name] = true
					pending = append(pending, block{Type: "tool_addition",
						Tool: &toolChange{Type: "tool_definition", Definition: &t}})
				}
			}
		}
	}
	flush()
	return out, declared
}

// splitResultContent separates content that may nest inside a tool_result from
// content that must be displaced into siblings.
func splitResultContent(c core.Content) (inner []block, displaced []block) {
	for _, b := range c {
		switch v := b.(type) {
		case core.TextBlock:
			if v.Text == "" {
				// Text is omitzero, so this would serialize as {"type":"text"}
				// — a text block with no text key, which is a 400 — and the
				// block carries nothing the model could read anyway.
				continue
			}
			inner = append(inner, block{Type: "text", Text: v.Text})
		default:
			displaced = append(displaced, encodeBlock(b))
		}
	}
	// An empty result stays EMPTY: content is optional on a tool_result, and
	// the block's own omitzero drops the key. The previous placeholder,
	// {Type:"text", Text:""}, serialized as {"type":"text"} — Text is omitzero
	// too — and a text block with no text key is a 400 on every empty tool
	// output, which is what a successful `rm` produces.
	return inner, displaced
}

// reorderToolResultsFirst is a stable partition: every tool_result block
// first, in order, then everything else, in order.
func reorderToolResultsFirst(bs []block) []block {
	out := make([]block, 0, len(bs))
	for _, b := range bs {
		if b.Type == "tool_result" {
			out = append(out, b)
		}
	}
	for _, b := range bs {
		if b.Type != "tool_result" {
			out = append(out, b)
		}
	}
	return out
}

func encodeBlocks(c core.Content) []block {
	out := make([]block, 0, len(c))
	for _, b := range c {
		if eb := encodeBlock(b); eb.Type != "" {
			out = append(out, eb)
		}
	}
	return out
}

func encodeBlock(b core.ContentBlock) block {
	switch v := b.(type) {
	case core.TextBlock:
		if v.Text == "" {
			return block{}
		}
		return block{Type: "text", Text: v.Text}
	case core.ThinkingBlock:
		if v.Redacted {
			return block{Type: "redacted_thinking", Data: &v.Signature}
		}
		return block{Type: "thinking", Thinking: &v.Thinking, Signature: v.Signature}
	case core.ToolUseBlock:
		// The model's own argument bytes are written into the input position
		// UNCHANGED — no decode-and-re-encode round trip, which would sort the
		// keys and shift the prompt-cache prefix.
		return block{Type: "tool_use", ID: v.ID, Name: v.Name, Input: v.Input}
	}
	return block{}
}

// MapStopReason normalizes an Anthropic stop_reason. The provider's own string
// is preserved verbatim by the caller in RawStopReason; this mapping is lossy
// on purpose and never drives control flow.
func MapStopReason(s string) core.StopReason {
	switch s {
	case "end_turn":
		return core.StopReasonStop
	case "max_tokens":
		return core.StopReasonLength
	case "tool_use":
		return core.StopReasonToolUse
	case "stop_sequence":
		return core.StopReasonStopSequence
	case "refusal":
		return core.StopReasonRefusal
	}
	// "pause_turn" lands here on purpose. It is the server pausing a long
	// server-tool turn, not the model finishing, and the canonical vocabulary
	// has no stop reason for it; mapping it to Stop ends the turn cleanly
	// while RawStopReason keeps the vendor's own word for a caller that wants
	// to resume by re-sending the transcript. Inventing a Continue reason
	// would be a loop-level contract change, not a wire mapping.
	return core.StopReasonStop
}
