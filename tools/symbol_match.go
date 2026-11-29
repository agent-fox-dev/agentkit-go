package tools

import (
	"strings"
	"unicode"

	"github.com/agent-fox-dev/agentkit-go/outline"
)

// SymbolMatch is one match from find_symbol.
type SymbolMatch struct {
	Path      string `json:"path"`
	Backend   string `json:"backend"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Container string `json:"container"`
	Signature string `json:"signature"`
	Exported  bool   `json:"exported"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
}

// symbolMatchOf is the SymbolMatch of declaration d in the file rel, outlined
// by backend.
func symbolMatchOf(rel string, backend outline.Backend, d outline.Decl) SymbolMatch {
	return SymbolMatch{
		Path:      rel,
		Backend:   string(backend),
		Kind:      string(d.Kind),
		Name:      d.Name,
		Container: d.Container,
		Signature: d.Signature,
		Exported:  d.Exported,
		StartLine: d.StartLine,
		EndLine:   d.EndLine,
	}
}

// AppendSymbolMatches appends to dst the declarations of the file rel,
// outlined as f, that match q under find_symbol's rules: the kind filter,
// then the name as a smart-case prefix (case-sensitive only when it has an
// uppercase letter), an exact match when q.Exact, and a dotted name compared
// with Container.Name. q.Path is not applied: the caller chooses the files.
//
// It is exported so that an Index answers Symbols with the same rules as the
// built-in symbol table.
func AppendSymbolMatches(dst []SymbolMatch, q SymbolQuery, rel string, f outline.File) []SymbolMatch {
	qualified := strings.Contains(q.Name, ".")
	caseSensitive := hasUppercase(q.Name)
	for _, d := range f.Decls {
		if q.Kind != "" && string(d.Kind) != q.Kind {
			continue
		}
		if matchDecl(q.Name, d, q.Exact, qualified, caseSensitive) {
			dst = append(dst, symbolMatchOf(rel, f.Backend, d))
		}
	}
	return dst
}

// matchSymbols searches the symbol table for declarations matching the query.
// It applies name matching (prefix/exact, smart-case, qualified), kind filter
// and path filter, returning all matches.
func matchSymbols(st *symbolTable, name, kind, scopePrefix string, exact bool) []SymbolMatch {
	q := SymbolQuery{Name: name, Kind: kind, Exact: exact}
	var matches []SymbolMatch
	for rel, entry := range st.entries {
		// Path filter: only files under the scope directory.
		if scopePrefix != "" && !strings.HasPrefix(rel, scopePrefix) {
			continue
		}
		matches = AppendSymbolMatches(matches, q, rel, entry.file)
	}
	return matches
}

// matchDecl checks whether a single declaration matches the query.
func matchDecl(name string, d outline.Decl, exact, qualified, caseSensitive bool) bool {
	if qualified {
		return matchQualified(name, d, exact, caseSensitive)
	}
	return matchName(name, d.Name, exact, caseSensitive)
}

// matchQualified compares name against Container+"."+Name for declarations
// that have a container. A dotted name never matches a declaration without a
// container.
func matchQualified(name string, d outline.Decl, exact, caseSensitive bool) bool {
	if d.Container == "" {
		return false
	}
	qualifiedName := d.Container + "." + d.Name
	return matchName(name, qualifiedName, exact, caseSensitive)
}

// matchName performs the actual string comparison: exact or prefix, with
// case sensitivity determined by smart-case rules.
func matchName(query, target string, exact, caseSensitive bool) bool {
	if exact {
		// Exact match is always case-sensitive.
		return query == target
	}
	if caseSensitive {
		return strings.HasPrefix(target, query)
	}
	// Case-insensitive prefix.
	return len(target) >= len(query) &&
		strings.EqualFold(target[:len(query)], query)
}

// hasUppercase returns true if s contains any uppercase rune.
func hasUppercase(s string) bool {
	return strings.ContainsFunc(s, unicode.IsUpper)
}
