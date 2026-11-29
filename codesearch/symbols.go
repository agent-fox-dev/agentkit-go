//go:build !windows

package codesearch

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/agent-fox-dev/agentkit-go/outline"
	"github.com/agent-fox-dev/agentkit-go/tools"
)

// maxSymbolMatches is the maximum number of matches Symbols will return
// with ok=true. Above this threshold it returns ok=false so find_symbol
// falls back to its own table.
const maxSymbolMatches = 1000

// Symbols implements tools.Index. It answers from the per-file outline.File
// data collected by the build, using the matching rules of
// 02_symbol_navigation_tools Requirement 2 (smart-case prefix, exact,
// qualified names, kind, path). It returns ok=true only when the index has
// been built by an earlier code_search, or, with Options.IndexDir, loaded from
// a complete stored index, and is not partial and not closed, and the
// matches number at most 1000. It never starts a build.
func (idx *Index) Symbols(ctx context.Context, q tools.SymbolQuery) (tools.SymbolAnswer, bool, error) {
	// Check context first.
	if ctx.Err() != nil {
		return tools.SymbolAnswer{}, false, ctx.Err()
	}

	idx.mu.RLock()
	closed := idx.closed
	built := idx.built
	partial := idx.partialReason != ""
	idx.mu.RUnlock()

	if closed {
		return tools.SymbolAnswer{}, false, nil
	}
	if !built {
		// A complete stored index answers without a code_search first; it is
		// loaded, never built.
		if idx.opts.IndexDir == "" {
			return tools.SymbolAnswer{}, false, nil
		}
		if err := idx.loadStored(ctx); err != nil {
			if ctx.Err() != nil {
				return tools.SymbolAnswer{}, false, ctx.Err()
			}
			return tools.SymbolAnswer{}, false, nil
		}
		idx.mu.RLock()
		partial = idx.partialReason != ""
		idx.mu.RUnlock()
	}

	// A query of a live index keeps its run directory young for a sibling
	// index's sweep, whether or not this one is answered from the outlines.
	idx.touchRunDir()

	if partial {
		return tools.SymbolAnswer{}, false, nil
	}

	// Run any pending revalidation and re-outline dirty files before answering.
	if err := idx.symbolsHandleDirty(ctx); err != nil {
		return tools.SymbolAnswer{}, false, err
	}

	// Check context again after dirty handling.
	if ctx.Err() != nil {
		return tools.SymbolAnswer{}, false, ctx.Err()
	}

	// Collect matches from the outline data.
	idx.mu.RLock()
	outlineFiles := idx.outlineFiles
	indexedFiles := idx.indexedFiles
	idx.mu.RUnlock()

	// Get the current dirty set to apply overlays.
	dirtySet := idx.dirty.dirtyPathSet()

	// Build the scope prefix from the query path.
	scopePrefix := q.Path
	if scopePrefix != "" && !strings.HasSuffix(scopePrefix, "/") {
		scopePrefix += "/"
	}

	var matches []tools.SymbolMatch

	// The files and backends of the queried scope, as find_symbol's table
	// counts them: only the files under path.
	filesIndexed := 0
	backends := make(map[string]int)

	// Search indexed (non-dirty) outline files.
	for rel, of := range outlineFiles {
		if dirtySet[rel] {
			continue // skip dirty files; they'll be re-outlined below
		}
		if scopePrefix != "" && !strings.HasPrefix(rel, scopePrefix) {
			continue
		}
		if indexedFiles[rel] {
			filesIndexed++
			backends[string(of.Backend)]++
		}
		matches = tools.AppendSymbolMatches(matches, q, rel, of)
	}

	// Re-outline dirty files in scope and search them.
	if len(dirtySet) > 0 {
		for rel := range dirtySet {
			if idx.dirty.isGone(rel) {
				continue
			}
			if scopePrefix != "" && !strings.HasPrefix(rel, scopePrefix) {
				continue
			}

			abs := filepath.Join(idx.ws.Root(), filepath.FromSlash(rel))
			fi, err := os.Stat(abs)
			if err != nil || !fi.Mode().IsRegular() {
				continue
			}

			of, err := outline.Outline(ctx, abs, nil, outline.Options{Root: idx.ws.Root()})
			if err != nil {
				if ctx.Err() != nil {
					return tools.SymbolAnswer{}, false, ctx.Err()
				}
				continue
			}

			filesIndexed++
			backends[string(of.Backend)]++
			matches = tools.AppendSymbolMatches(matches, q, rel, of)
		}
	}

	// If more than maxSymbolMatches, return ok=false.
	if len(matches) > maxSymbolMatches {
		return tools.SymbolAnswer{}, false, nil
	}

	return tools.SymbolAnswer{
		Matches:      matches,
		FilesIndexed: filesIndexed,
		Backends:     backends,
	}, true, nil
}

// symbolsHandleDirty runs revalidation if needed before answering a Symbols
// query. It mirrors handleDirty but respects the caller's context.
func (idx *Index) symbolsHandleDirty(ctx context.Context) error {
	if !idx.dirty.hasDirty() {
		return nil
	}

	idx.mu.RLock()
	indexedFiles := idx.indexedFiles
	fileInfos := idx.fileInfos
	idx.mu.RUnlock()

	if idx.dirty.needsRevalidation(indexedFiles) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if idx.testRevalHook != nil {
			idx.testRevalHook()
		}
		if err := idx.dirty.revalidate(ctx, idx.ws, indexedFiles, fileInfos); err != nil {
			return err
		}
		idx.revalCount.Add(1)
	}

	return nil
}
