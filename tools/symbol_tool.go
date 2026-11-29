package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/agent-fox-dev/agentkit-go/core"
	"github.com/agent-fox-dev/agentkit-go/schema"
)

// findSymbolTool returns the find_symbol tool.
func (f *fileTools) findSymbolTool() core.Tool {
	// The symbol table is shared with write_file, edit_file and the shell
	// tool wrappers so they can mark it dirty.
	st := f.table

	return core.Tool{
		Name: "find_symbol",
		OutputSchema: schema.Object(
			schema.Prop("symbols", schema.Array(schema.Object(
				schema.Prop("path", schema.String()),
				schema.Prop("backend", schema.String()),
				schema.Prop("kind", schema.String()),
				schema.Prop("name", schema.String()),
				schema.Prop("container", schema.String()),
				schema.Prop("signature", schema.String()),
				schema.Prop("exported", schema.Bool()),
				schema.Prop("start_line", schema.Int()),
				schema.Prop("end_line", schema.Int()),
			))),
			schema.Prop("truncated", schema.Bool()),
			// The number of matches each backend produced, by backend name.
			schema.Prop("backends", &schema.Schema{Type: schema.TypeObject,
				AdditionalProperties: &schema.AdditionalProperties{Allowed: true, Schema: schema.Int()}}),
			schema.Prop("files_indexed", schema.Int()),
			schema.Opt("note", schema.String()),
			schema.Opt("partial", schema.Bool()),
			schema.Opt("partial_reason", schema.String()),
		),
		Description: "Find declarations by name across the workspace. " +
			"Returns matching symbols with file paths and line ranges.",
		Builtin: true,
		InputSchema: schema.Object(
			schema.Prop("name", schema.String("Symbol name to search for")),
			schema.Opt("kind", schema.String("Declaration kind filter (func, method, type, class, interface, enum, trait, const, var, module, macro)")),
			schema.Opt("path", schema.String("Directory to search within")),
			schema.Opt("exact", schema.Bool("Require exact name match (default false)")),
			schema.Opt("max_results", schema.Int(fmt.Sprintf("Maximum results (default %d, at most %d)",
				SymbolResultDefault, SymbolResultCap))),
		),
		PromptGuidelines: []string{
			"Use find_symbol to locate a declaration; search_files for usages and text.",
		},
		Execute: func(ctx context.Context, in json.RawMessage) core.ToolResult {
			// Check context cancellation first.
			if ctx.Err() != nil {
				return core.AbortedResult()
			}

			var a struct {
				Name       string `json:"name"`
				Kind       string `json:"kind"`
				Path       string `json:"path"`
				Exact      bool   `json:"exact"`
				MaxResults int    `json:"max_results"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return core.ErrResult("invalid_arguments", err.Error())
			}

			// Validate name.
			name := strings.TrimSpace(a.Name)
			if name == "" {
				return core.ErrResult("invalid_arguments", "name is required and must be non-empty")
			}
			if len(name) > 256 {
				return core.ErrResult("invalid_arguments", "name must be at most 256 bytes")
			}

			// Validate kind.
			kind := strings.TrimSpace(strings.ToLower(a.Kind))
			if kind != "" && !slices.Contains(validKinds, kind) {
				return core.ErrResult("invalid_arguments",
					fmt.Sprintf("kind must be one of: %s", strings.Join(validKinds, ", ")))
			}

			// Validate path. scopePrefix is its workspace-relative slash
			// form, ending in "/", and filters the paths searched.
			var scopePrefix string
			if a.Path != "" {
				abs, err := f.ws.Resolve(a.Path)
				if err != nil {
					return core.ErrResult("path_not_allowed", err.Error())
				}
				fi, err := os.Stat(abs)
				if err != nil {
					return core.ErrResult("read_failed", err.Error())
				}
				if !fi.IsDir() {
					return core.ErrResult("invalid_arguments",
						fmt.Sprintf("%s is a file; use file_outline for a single file", f.ws.Rel(abs)))
				}
				scopePrefix = filepath.ToSlash(f.ws.Rel(abs))
				if scopePrefix != "" && !strings.HasSuffix(scopePrefix, "/") {
					scopePrefix += "/"
				}
			}

			// --- Index branch: try the codesearch index first. ---
			// When Options.Index is set, call Index.Symbols.
			// On ok=true, rank and truncate with find_symbol's own code
			// and name the index in the header. On ok=false, fall back
			// to the symbol table. find_symbol never triggers a build.
			if f.index != nil {
				q := SymbolQuery{
					Name:  name,
					Kind:  kind,
					Path:  scopePrefix,
					Exact: a.Exact,
				}
				ans, ok, err := f.index.Symbols(ctx, q)
				if err != nil {
					return core.AbortedResult()
				}
				if ok {
					return renderSymbolResult(symbolAnswer{
						matches:      ans.Matches,
						filesIndexed: ans.FilesIndexed,
						backends:     ans.Backends,
						fromIndex:    true,
					}, name, a.MaxResults)
				}
				// ok=false: fall through to the symbol table.
			}

			// Build or refresh the symbol table.
			// Acquire the context-abandonable lock; a waiter whose ctx
			// ends returns aborted without waiting for the build.
			if !st.lock(ctx) {
				return core.AbortedResult()
			}
			br := st.ensureFresh(ctx, f, scopePrefix)
			st.unlock()

			if ctx.Err() != nil {
				return core.AbortedResult()
			}

			if !st.lock(ctx) {
				return core.AbortedResult()
			}
			matches := matchSymbols(st, name, kind, scopePrefix, a.Exact)
			st.unlock()

			return renderSymbolResult(symbolAnswer{
				matches:       matches,
				filesIndexed:  br.filesIndexed,
				backends:      br.backends,
				partialReason: br.partialReason,
			}, name, a.MaxResults)
		},
	}
}

// validKinds is the list of valid symbol kinds, matching outline.Kind constants.
var validKinds = []string{
	"func", "method", "type", "class", "interface",
	"enum", "trait", "const", "var", "module", "macro",
}

// renderIndexLine builds the header line for find_symbol results answered
// from the symbol table.
func renderIndexLine(matchCount int, name string, filesIndexed int, backends map[string]int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d symbols matching %q  (index: %d files", matchCount, name, filesIndexed)
	if len(backends) > 0 {
		// Sort backend names for deterministic output.
		b.WriteString("; ")
		for i, k := range slices.Sorted(maps.Keys(backends)) {
			if i > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "%s %d", k, backends[k])
		}
	}
	b.WriteString(")")
	return b.String()
}

// renderMatchLine builds one match line for find_symbol results.
// Format: <path>:<start>-<end>  <kind>  <signature>
func renderMatchLine(m SymbolMatch) string {
	path := sanitizePath(m.Path)
	var lineRange string
	if m.EndLine == 0 || m.EndLine == m.StartLine {
		lineRange = fmt.Sprintf("%d", m.StartLine)
	} else {
		lineRange = fmt.Sprintf("%d-%d", m.StartLine, m.EndLine)
	}
	return fmt.Sprintf("%s:%s  %s  %s", path, lineRange, m.Kind, m.Signature)
}

// symbolAnswer is what find_symbol renders: the matches for the query and
// the metrics of the index that produced them.
type symbolAnswer struct {
	matches      []SymbolMatch
	filesIndexed int
	// backends counts matches by backend; nil leaves them to be counted
	// from the matches returned.
	backends map[string]int
	// fromIndex names the codesearch index, not the symbol table, as the
	// source in the header.
	fromIndex bool
	// partialReason is why the table pass that answered stopped at a
	// bound, or empty.
	partialReason string
}

// renderSymbolResult ranks, truncates and renders a find_symbol result, from
// the symbol table or from the codesearch index, so both answer under one
// contract.
func renderSymbolResult(ans symbolAnswer, name string, maxResults int) core.ToolResult {
	matches := ans.matches
	rankSymbols(matches, name, strings.Contains(name, "."), hasUppercase(name))

	// Apply limit.
	limit := clampLimit(maxResults, SymbolResultDefault, SymbolResultCap)
	truncated := len(matches) > limit
	if truncated {
		matches = matches[:limit]
	}

	// Ensure symbols is never nil.
	if matches == nil {
		matches = []SymbolMatch{}
	}

	// An Index that reports no backends for the scope leaves them to be
	// counted from the matches.
	backends := ans.backends
	if backends == nil {
		backends = make(map[string]int)
		for _, m := range matches {
			if m.Backend != "" {
				backends[m.Backend]++
			}
		}
	}

	// Build Data.
	data := map[string]any{
		"symbols":       matches,
		"truncated":     truncated,
		"backends":      backends,
		"files_indexed": ans.filesIndexed,
	}

	// Build Text, starting with the header line.
	var textParts []string
	if ans.fromIndex {
		textParts = append(textParts, fmt.Sprintf("%d symbols matching %q  (codesearch index: %d files)",
			len(matches), name, ans.filesIndexed))
	} else {
		textParts = append(textParts, renderIndexLine(len(matches), name, ans.filesIndexed, backends))
	}

	// No-match message.
	if len(matches) == 0 {
		textParts = append(textParts, "no symbols matched")
	}

	// Match lines.
	for _, m := range matches {
		textParts = append(textParts, renderMatchLine(m))
	}

	// Truncation marker.
	if truncated {
		marker := SymbolMarker(limit)
		data["note"] = marker
		textParts = append(textParts, marker)
	}

	// Partial note; the note field keeps the truncation marker when both apply.
	if ans.partialReason != "" {
		partialNote := SymbolPartialMarker(ans.partialReason)
		data["partial"] = true
		data["partial_reason"] = ans.partialReason
		if !truncated {
			data["note"] = partialNote
		}
		textParts = append(textParts, partialNote)
	}

	r := core.OKResult(data)
	if truncated {
		r.Metadata = &core.ToolMetadata{
			Truncated:   true,
			TruncatedBy: string(TruncatedByLines),
		}
	}
	r.Text = strings.Join(textParts, "\n")
	return r
}
