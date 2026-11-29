// Package pathutil holds the path-containment helpers shared by the
// workspace, codesearch and the agentkit-tools command.
package pathutil

import (
	"os"
	"path/filepath"
	"strings"
)

// Within reports whether target is root or is inside it. It compares path
// SEGMENTS, never string prefixes: a prefix test says /work/space is inside
// /work/s.
func Within(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// ResolveExisting is abs with the symbolic links of its longest existing
// prefix resolved, and the rest appended as it is.
func ResolveExisting(abs string) string {
	rest := ""
	for p := abs; ; p = filepath.Dir(p) {
		if _, err := os.Lstat(p); err == nil {
			if r, err := filepath.EvalSymlinks(p); err == nil {
				return filepath.Join(r, rest)
			}
			return abs
		}
		if filepath.Dir(p) == p {
			return abs
		}
		rest = filepath.Join(filepath.Base(p), rest)
	}
}
