package tools

import (
	"path/filepath"
	"strings"
)

// Read-only views of the symbol table's and reference cache's state, for
// tests that check what a mark or a refresh did.

// lockBlocking acquires the table lock unconditionally.
func (st *symbolTable) lockBlocking() {
	<-st.mu
}

// needsRefresh returns true if the table needs a build or refresh before
// answering a query.
func (st *symbolTable) needsRefresh() bool {
	st.lockBlocking()
	complete := st.complete
	st.unlock()

	st.markMu.Lock()
	revalAll := st.revalidateAll
	hasDirty := len(st.dirtyPaths) > 0
	st.markMu.Unlock()

	return !complete || revalAll || hasDirty
}

// isPathDirty returns true if the workspace-relative path is flagged dirty.
func (rc *referenceCache) isPathDirty(rel string) bool {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	rel = filepath.ToSlash(filepath.Clean(rel))
	return rc.dirtyPaths[rel]
}

// isPackageDirty returns true if the Go package is flagged dirty.
func (rc *referenceCache) isPackageDirty(pkg string) bool {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if rc.revalidateAll {
		return true
	}
	clean := filepath.ToSlash(filepath.Clean(pkg))
	if strings.HasSuffix(clean, ".go") {
		clean = filepath.Dir(clean)
	}
	clean = strings.TrimPrefix(clean, "./")
	if clean == "." {
		clean = ""
	}
	return rc.dirtyPackages[clean]
}

// needsRevalidateAll returns true if the reference cache is pending
// whole-table revalidation.
func (rc *referenceCache) needsRevalidateAll() bool {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return rc.revalidateAll
}

// hasFile returns true if rel is currently tracked in the cache.
func (rc *referenceCache) hasFile(rel string) bool {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	rel = filepath.ToSlash(filepath.Clean(rel))
	return rc.files[rel]
}
