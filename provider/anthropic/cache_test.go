package anthropic_test

import (
	"encoding/json"
	sdk "github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"strings"
	"testing"

	"github.com/agent-fox-dev/agentkit-go/core"
	"github.com/agent-fox-dev/agentkit-go/provider"
	"github.com/agent-fox-dev/agentkit-go/provider/anthropic"
	"github.com/agent-fox-dev/agentkit-go/schema"
)

func namedTool(name string) core.ToolWire {
	return core.ToolWire{Name: name, InputSchema: schema.Object(schema.Opt("x", schema.String()))}
}

// ttls renders every breakpoint of a body, "-" for none: the system blocks,
// the tools, then each message's blocks, separated by " / ".
func ttls(body map[string]any) string {
	mark := func(bs []map[string]any) string {
		var out []string
		for _, b := range bs {
			out = append(out, ttl(b))
		}
		return strings.Join(out, ",")
	}
	parts := []string{mark(objects(body["system"])), mark(objects(body["tools"]))}
	for _, bs := range blocks(body) {
		parts = append(parts, mark(bs))
	}
	return strings.Join(parts, " / ")
}

// One breakpoint each sits on the last system block, the last tool, the
// prefix's last block and a final user turn's last block, with the hour TTL
// only on the stable ones and only where the row supports it.
func TestBreakpointsSitAtTheEndOfEachCachedSection(t *testing.T) {
	req := core.Request{
		System: []core.ContentBlock{core.TextBlock{Text: "one"}, core.TextBlock{Text: "two"}, core.TextBlock{Text: "three"}},
		Tools:  []core.ToolWire{namedTool("a"), namedTool("b")},
		Prefix: core.Messages{user("brief", "spec"), reply(core.TextBlock{Text: "understood"})},
		Messages: core.Messages{
			user("q"), reply(toolUse("c1", "a", `{}`)), result("c1", "ok"), user("first", "last"),
		},
	}
	const layout = "-,-,P / -,P / -,- / P / - / - / -,-,R"
	noLong := testModel()
	noLong.Compat = json.RawMessage(`{"supports_long_cache_retention": false}`)
	cases := []struct {
		retention       core.CacheRetention
		model           *core.Model
		prefix, rolling string
	}{
		{core.CacheRetentionShort, testModel(), "5m", "5m"},
		{core.CacheRetentionLong, testModel(), "1h", "5m"},
		{core.CacheRetentionLong, noLong, "5m", "5m"},
		{core.CacheRetentionNone, testModel(), "-", "-"},
	}
	for _, c := range cases {
		want := strings.NewReplacer("P", c.prefix, "R", c.rolling).Replace(layout)
		if got := ttls(wireBody(t, c.model, req, anthropic.Options{CacheRetention: c.retention})); got != want {
			t.Errorf("%s (compat %s): breakpoints\n got %s\nwant %s", c.retention, c.model.Compat, got, want)
		}
	}

	// The rolling breakpoint is for a user turn's text or result; an
	// assistant turn at the end carries none.
	body := wireBody(t, testModel(), core.Request{Messages: core.Messages{user("q"), reply(core.TextBlock{Text: "a"})}},
		anthropic.Options{})
	if got := ttls(body); got != " /  / - / -" {
		t.Errorf("breakpoints = %q", got)
	}
}

// A prefix that ends on the role the history starts with is joined to it, and
// the breakpoint stays on the prefix's own last block.
func TestAPrefixJoinsAHistoryThatStartsWithItsLastRole(t *testing.T) {
	body := wireBody(t, testModel(), core.Request{
		Prefix:   core.Messages{user("brief")},
		Messages: core.Messages{user("question"), reply(core.TextBlock{Text: "answer"})},
	}, anthropic.Options{})
	if got := blockTypes(body); got != "user:text,text assistant:text" {
		t.Fatalf("messages = %s", got)
	}
	if got := ttls(body); got != " /  / 5m,- / -" {
		t.Errorf("breakpoints = %q, want one on the prefix's last block", got)
	}
}

// Where a tool cannot be declared in a message, one that appeared mid-session
// goes after the established ones with no breakpoint, so the cached tool list
// up to the breakpoint is byte-identical to the last turn's, and stays visible
// to the model: no defer_loading.
func TestALateAddedToolIsAppendedAfterTheCachedTools(t *testing.T) {
	history := core.Messages{
		user("go"), reply(toolUse("c1", "read_file", `{}`)),
		core.ToolResultMessage{ToolUseID: "c1", ToolName: "read_file", Content: core.Content{core.TextBlock{Text: "ok"}},
			AddedToolNames: []string{"mcp__db__query"}},
	}
	for _, c := range []struct {
		name    string
		history core.Messages
		want    string
	}{
		{"a late tool", history, "read_file:5m mcp__db__query:-"},
		{"nothing deferred", nil, "mcp__db__query:- read_file:5m"},
	} {
		body := wireBody(t, testModel(), core.Request{
			Tools: []core.ToolWire{namedTool("mcp__db__query"), namedTool("read_file")}, Messages: c.history,
		}, anthropic.Options{})
		var got []string
		for _, tl := range objects(body["tools"]) {
			if _, ok := tl["defer_loading"]; ok {
				t.Errorf("%s: %v carries defer_loading, which hides it from the model", c.name, tl["name"])
			}
			got = append(got, tl["name"].(string)+":"+ttl(tl))
		}
		if strings.Join(got, " ") != c.want {
			t.Errorf("%s: tools = %s, want %s", c.name, strings.Join(got, " "), c.want)
		}
	}
}

// toolChanges is testModel with a row that takes a tool declared in a message.
func toolChanges() *core.Model {
	m := testModel()
	m.Compat = json.RawMessage(`{"supports_tool_changes": true}`)
	return m
}

// lateTool is a history in which mcp__db__query appeared with c1's result,
// followed by more.
func lateTool(more ...core.Message) core.Messages {
	return append(core.Messages{
		user("go"), reply(toolUse("c1", "read_file", `{}`), toolUse("c2", "read_file", `{}`)),
		core.ToolResultMessage{ToolUseID: "c1", ToolName: "read_file", Content: core.Content{core.TextBlock{Text: "ok"}},
			AddedToolNames: []string{"mcp__db__query"}},
		result("c2", "ok"),
	}, more...)
}

// On a model that takes it, a tool that appeared mid-session is declared in
// a system message where it appeared: after the user turn its marker is in
// and before the next assistant turn. The tools array stays as the session
// started with it, so nothing cached ahead of the declaration is rewritten,
// and the rolling breakpoint stays on the user turn.
func TestALateAddedToolIsDeclaredInAMessage(t *testing.T) {
	tools := []core.ToolWire{namedTool("mcp__db__query"), namedTool("read_file")}
	for _, c := range []struct {
		name            string
		history         core.Messages
		messages, marks string
	}{
		{"the marker ends the transcript", lateTool(),
			"user:text assistant:tool_use,tool_use user:tool_result,tool_result system:tool_addition",
			" / 5m / - / -,- / -,5m / -"},
		{"the session went on", lateTool(reply(toolUse("c3", "mcp__db__query", `{}`)), result("c3", "rows")),
			"user:text assistant:tool_use,tool_use user:tool_result,tool_result system:tool_addition " +
				"assistant:tool_use user:tool_result",
			" / 5m / - / -,- / -,- / - / - / 5m"},
	} {
		body := wireBody(t, toolChanges(), core.Request{Tools: tools, Messages: c.history}, anthropic.Options{})
		if got := blockTypes(body); got != c.messages {
			t.Errorf("%s: messages = %s, want %s", c.name, got, c.messages)
		}
		if got := ttls(body); got != c.marks {
			t.Errorf("%s: breakpoints = %q, want %q", c.name, got, c.marks)
		}
		if ts := objects(body["tools"]); len(ts) != 1 || ts[0]["name"] != "read_file" {
			t.Errorf("%s: tools = %v, want read_file alone", c.name, body["tools"])
		}
		added, _ := blocks(body)[3][0]["tool"].(map[string]any)
		def, _ := added["definition"].(map[string]any)
		if added["type"] != "tool_definition" || def["name"] != "mcp__db__query" || def["input_schema"] == nil || def["strict"] != true {
			t.Errorf("%s: tool_addition = %v", c.name, blocks(body)[3][0])
		}
	}

	// Options.InlineToolChanges decides either way, whatever the row says.
	for _, c := range []struct {
		model  *core.Model
		inline bool
	}{{toolChanges(), false}, {testModel(), true}} {
		body := wireBody(t, c.model, core.Request{Tools: tools, Messages: lateTool()},
			anthropic.Options{InlineToolChanges: &c.inline})
		if got := len(objects(body["tools"])) == 1; got != c.inline {
			t.Errorf("InlineToolChanges %v: tools = %v", c.inline, body["tools"])
		}
	}

	// A marker the repair pass dropped with its orphaned result declares
	// nothing, and the tool is not lost: it is appended to the tools.
	orphaned := core.Messages{user("go"),
		core.ToolResultMessage{ToolUseID: "gone", ToolName: "read_file", AddedToolNames: []string{"mcp__db__query"}}}
	body := wireBody(t, toolChanges(), core.Request{Tools: tools, Messages: orphaned}, anthropic.Options{})
	if len(objects(body["tools"])) != 2 || blockTypes(body) != "user:text" {
		t.Errorf("orphaned marker: tools = %v, messages = %s", body["tools"], blockTypes(body))
	}
}

// The beta a declaration needs is sent on every request that may carry one,
// beside the configured betas, and only where the provider resolved the
// Anthropic API itself: a gateway behind a base URL, Vertex AI and a caller's
// own client get the tools array as before, and no beta.
func TestInlineToolChangesFollowTheDeployment(t *testing.T) {
	req := core.Request{Tools: []core.ToolWire{namedTool("mcp__db__query"), namedTool("read_file")}, Messages: lateTool()}
	key := option.WithAPIKey("k")
	own := sdk.NewClient(option.WithoutEnvironmentDefaults(), key, option.WithMaxRetries(0))
	for _, c := range []struct {
		name  string
		model *core.Model
		opts  anthropic.Options
		beta  string
	}{
		{"the Anthropic API", toolChanges(), anthropic.Options{}, anthropic.BetaInlineTools},
		{"beside configured betas", toolChanges(), anthropic.Options{Betas: []string{"x-2026-01-01"}},
			"x-2026-01-01," + anthropic.BetaInlineTools},
		{"a beta already configured", toolChanges(), anthropic.Options{Betas: []string{anthropic.BetaInlineTools}},
			anthropic.BetaInlineTools},
		{"a row without it", testModel(), anthropic.Options{}, ""},
		{"a base URL", toolChanges(), anthropic.Options{BaseURL: "https://gw.internal"}, ""},
		{"Vertex AI", toolChanges(), anthropic.Options{VertexProject: "proj-1"}, ""},
		{"a caller's client", toolChanges(), anthropic.Options{Client: &own}, ""},
	} {
		x := run(t, c.model, req, c.opts, 200, streamFixture())
		if x.req == nil {
			t.Fatalf("%s: nothing sent: %v", c.name, x.err)
		}
		if got := strings.Join(x.req.Header.Values("anthropic-beta"), ","); got != c.beta {
			t.Errorf("%s: anthropic-beta = %q, want %q", c.name, got, c.beta)
		}
		if got := len(objects(x.sent(t)["tools"])) == 1; got != (c.beta != "") {
			t.Errorf("%s: tools = %v", c.name, x.sent(t)["tools"])
		}
	}
}

// The tool schemas are serialized once per session: a steady-state turn
// marshals none, and each reconciliation is reported to the embedder.
func TestToolSchemasAreSerializedOncePerSession(t *testing.T) {
	req := core.Request{Messages: core.Messages{user("hi")}, Tools: []core.ToolWire{namedTool("a"), namedTool("b")}}
	var prefix provider.ToolPrefix
	for turn, want := range []int{2, 0} {
		_, _, rep, err := anthropic.BuildRequestCached(testModel(), req, core.CacheRetentionShort, &prefix)
		if err != nil || rep.Marshalled != want {
			t.Fatalf("turn %d: report %+v, %v; want %d marshalled", turn, rep, err, want)
		}
	}

	var reports []provider.SyncReport
	opts := anthropic.Options{ToolPrefix: &provider.ToolPrefix{},
		OnToolPrefixSync: func(r provider.SyncReport) { reports = append(reports, r) }}
	run(t, testModel(), req, opts, 200, streamFixture())
	run(t, testModel(), req, opts, 200, streamFixture())
	if len(reports) != 2 || len(reports[0].Added) != 2 || reports[1].Marshalled != 0 {
		t.Fatalf("reports = %+v, want both tools added and then none marshalled", reports)
	}
}
