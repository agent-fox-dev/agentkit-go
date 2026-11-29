package provider

import (
	"strings"

	"github.com/agent-fox-dev/agentkit-go/core"
)

// AbortText is the ErrorMessage of a turn the caller cancelled, the same on
// every wire. It is matched by text because it has to survive a round trip
// through an AssistantMessage's ErrorMessage.
const AbortText = "Request was aborted"

// SystemText joins the non-empty text blocks of a system prompt with a blank
// line, for a wire that carries the system prompt as one string.
func SystemText(blocks []core.ContentBlock) string {
	var parts []string
	for _, blk := range blocks {
		if t, ok := blk.(core.TextBlock); ok && t.Text != "" {
			parts = append(parts, t.Text)
		}
	}
	return strings.Join(parts, "\n\n")
}

// ToolResultText renders a tool result as the single string a wire with no
// is_error flag carries — the OpenAI Chat Completions and Responses wires.
// An error result is marked in the text, because the model is the only
// consumer that can act on it and the wire gives it nothing else to tell a
// failed tool from one that printed the same words. It is the rule the
// Ollama adapter applies for the same reason.
func ToolResultText(v core.ToolResultMessage) string {
	text := v.Content.Text()
	if v.IsError && text != "" {
		return "Error: " + text
	}
	return text
}
