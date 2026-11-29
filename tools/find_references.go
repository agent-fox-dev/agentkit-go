package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/agent-fox-dev/agentkit-go/core"
	"github.com/agent-fox-dev/agentkit-go/outline"
	"github.com/agent-fox-dev/agentkit-go/schema"
)

// errResult returns an error ToolResult with both Detail and Text populated.
func errResult(code, detail string) core.ToolResult {
	r := core.ErrResult(code, detail)
	r.Text = detail
	return r
}

// abortedErrResult is core.AbortedResult with Text populated, as errResult
// populates it.
func abortedErrResult() core.ToolResult {
	r := core.AbortedResult()
	r.Text = r.Detail
	return r
}

// ensureSymbolTable builds or refreshes the shared symbol table if needed.
func (f *fileTools) ensureSymbolTable(ctx context.Context) error {
	st := f.table
	if !st.lock(ctx) {
		return ctx.Err()
	}
	defer st.unlock()
	st.ensureFresh(ctx, f, "")
	return nil
}

// referenceTarget picks the declaration name refers to from the symbol
// table, read under its lock: the top-ranked match of kind under the
// workspace-relative directory relPath, the file declaring it, and the
// backend that searches for it. relPath filters candidate declarations the
// same way it later filters reported sites, so a relPath holding only
// callers, not the declaration, finds no candidate here. With no declaration
// the name is searched as text. ok is false when ctx ends waiting for the
// table.
func (f *fileTools) referenceTarget(ctx context.Context, name, kind, relPath string) (target outline.Decl, targetPath, backend string, ok bool) {
	st := f.table
	if !st.lock(ctx) {
		return outline.Decl{}, "", "", false
	}
	candidates := resolveSymbolCandidates(st, name, kind, relPath)
	st.unlock()
	if len(candidates) == 0 {
		return outline.Decl{Name: name}, "", "text", true
	}
	top := disambiguateSymbol(candidates, name)
	backend = "lexical"
	if strings.HasSuffix(top.Path, ".go") {
		backend = "go/types"
	}
	return top.Decl(), top.Path, backend, true
}

// referenceSiteOutputSchema is ReferenceSite as it marshals into Data.
func referenceSiteOutputSchema() *schema.Schema {
	return schema.Object(
		schema.Prop("Path", schema.String()),
		schema.Prop("Line", schema.Int()),
		schema.Prop("Column", schema.Int()),
		schema.Prop("Confidence", schema.String()),
		schema.Prop("Enclosing", declOutputSchema()),
		schema.Prop("Source", schema.String()),
	)
}

// findReferencesTool returns the find_references tool.
func (f *fileTools) findReferencesTool() core.Tool {
	return core.Tool{
		Name: "find_references",
		// ReferenceResult, ReferenceSite and outline.Decl carry no json
		// tags, so their keys are the Go field names.
		OutputSchema: schema.Object(
			schema.Prop("target", declOutputSchema()),
			schema.Prop("sites", schema.Array(referenceSiteOutputSchema())),
			schema.Prop("backend", schema.String()),
			schema.Prop("partial", schema.Bool()),
			schema.Prop("truncated", schema.Bool()),
			schema.Prop("packages_checked", schema.Int()),
			schema.Prop("errors", schema.Int()),
			schema.Prop("result", schema.Object(
				schema.Prop("Target", declOutputSchema()),
				schema.Prop("Sites", schema.Array(referenceSiteOutputSchema())),
				schema.Prop("Backend", schema.String()),
				schema.Prop("Partial", schema.Bool()),
				schema.Prop("PackagesChecked", schema.Int()),
				schema.Prop("Errors", schema.Int()),
				schema.Prop("Truncated", schema.Bool()),
			)),
		),
		Description: "Find references and callers of a declaration across the workspace. " +
			"Returns matching reference sites with file paths, line numbers, and enclosing declarations.",
		Builtin:       true,
		ExecutionMode: core.Parallel,
		InputSchema: schema.Object(
			schema.Prop("name", schema.String("Declaration name to find references for. May be unqualified or qualified with container.")),
			schema.Opt("path", schema.String("Directory path to scope the reference search within. "+
				"Also limits where the declaration itself is looked up: a path holding only callers, "+
				"not the declaration, falls back to a text search")),
			schema.Opt("kind", schema.String("Declaration kind filter (func, method, type, class, interface, enum, trait, const, var, module, macro)")),
			schema.Opt("include_tests", schema.Bool("When false, reference sites in test files are omitted (default true)")),
			schema.Opt("max_results", schema.Int(fmt.Sprintf("Maximum reference sites to return (default %d, cap %d)",
				referenceResultDefault, referenceResultCap))),
		),
		PromptGuidelines: []string{
			"Use find_symbol for where a name is declared, find_references for who uses it, and search_files for text.",
		},
		Execute: func(ctx context.Context, in json.RawMessage) core.ToolResult {
			if ctx.Err() != nil {
				return abortedErrResult()
			}

			var a struct {
				Name         string `json:"name"`
				Path         string `json:"path"`
				Kind         string `json:"kind"`
				IncludeTests *bool  `json:"include_tests"`
				MaxResults   *int   `json:"max_results"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return errResult("invalid_arguments", "Malformed input: "+err.Error())
			}

			// Validate name
			name := strings.TrimSpace(a.Name)
			if name == "" {
				return errResult("invalid_arguments", "name is required and must be non-empty")
			}
			if len(a.Name) > 256 {
				return errResult("invalid_arguments", "name must be at most 256 bytes")
			}

			// Validate kind
			var kind string
			if a.Kind != "" {
				k := strings.TrimSpace(strings.ToLower(a.Kind))
				if !slices.Contains(validKinds, k) {
					return errResult("invalid_arguments",
						fmt.Sprintf("kind must be one of: %s", strings.Join(validKinds, ", ")))
				}
				kind = k
			}

			// Validate path; relPath is its workspace-relative form.
			var relPath string
			if a.Path != "" {
				abs, err := f.ws.Resolve(a.Path)
				if err != nil {
					return errResult("path_not_allowed", err.Error())
				}
				fi, err := os.Stat(abs)
				if err != nil {
					return errResult("invalid_arguments", fmt.Sprintf("directory not found: %s", a.Path))
				}
				if !fi.IsDir() {
					return errResult("invalid_arguments", fmt.Sprintf("path is not a directory: %s", a.Path))
				}
				if relPath = filepath.ToSlash(f.ws.Rel(abs)); relPath == "." {
					relPath = ""
				}
			}

			includeTests := true
			if a.IncludeTests != nil {
				includeTests = *a.IncludeTests
			}

			var maxResults int // clamped by executeReferenceSearch
			if a.MaxResults != nil {
				maxResults = *a.MaxResults
			}

			fail := func(err error) core.ToolResult {
				if ctx.Err() != nil {
					return abortedErrResult()
				}
				return errResult("internal_error", err.Error())
			}

			// Ensure reference cache and symbol table freshness
			rc := f.getRefCache()
			if err := rc.refresh(ctx); err != nil {
				return fail(err)
			}
			if err := f.ensureSymbolTable(ctx); err != nil {
				return fail(err)
			}

			target, targetPath, backend, ok := f.referenceTarget(ctx, a.Name, kind, relPath)
			if !ok {
				return abortedErrResult()
			}

			opts := ReferenceOptions{Path: a.Path, IncludeTests: includeTests, MaxResults: maxResults}
			refRes, err := executeReferenceSearch(ctx, f.ws, target, targetPath, backend, opts, f.symOpts, rc)
			if err != nil {
				return fail(err)
			}
			if backend == "text" {
				refRes.Target = outline.Decl{} // no declaration matched
			}
			return renderReferencesResult(a.Name, refRes)
		},
	}
}
