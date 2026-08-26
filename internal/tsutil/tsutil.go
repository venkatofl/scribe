// Package tsutil holds small helpers for navigating tree-sitter syntax trees.
package tsutil

import (
	"strconv"
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"
)

// Text returns the source text covered by n.
func Text(n *ts.Node, src []byte) string {
	if n == nil {
		return ""
	}
	return n.Utf8Text(src)
}

// Line returns the 1-based start line of n.
func Line(n *ts.Node) int {
	if n == nil {
		return 0
	}
	return int(n.StartPosition().Row) + 1
}

// Field returns the named child under fieldName, or nil.
func Field(n *ts.Node, fieldName string) *ts.Node {
	if n == nil {
		return nil
	}
	return n.ChildByFieldName(fieldName)
}

// NamedChildren returns all named children of n.
func NamedChildren(n *ts.Node) []*ts.Node {
	if n == nil {
		return nil
	}
	out := make([]*ts.Node, 0, n.NamedChildCount())
	for i := uint(0); i < n.NamedChildCount(); i++ {
		out = append(out, n.NamedChild(i))
	}
	return out
}

// Walk visits every named node in the tree. Returning false from fn skips the
// subtree beneath the current node.
func Walk(n *ts.Node, fn func(*ts.Node) bool) {
	if n == nil {
		return
	}
	if !fn(n) {
		return
	}
	for _, c := range NamedChildren(n) {
		Walk(c, fn)
	}
}

// FindKind returns every named descendant whose kind matches one of kinds.
func FindKind(n *ts.Node, kinds ...string) []*ts.Node {
	want := make(map[string]bool, len(kinds))
	for _, k := range kinds {
		want[k] = true
	}
	var out []*ts.Node
	Walk(n, func(c *ts.Node) bool {
		if want[c.Kind()] {
			out = append(out, c)
		}
		return true
	})
	return out
}

// Unquote strips surrounding quotes from a string literal node's text,
// including Python/JS prefixes such as f, r, b and template backticks.
func Unquote(s string) string {
	s = strings.TrimSpace(s)
	for len(s) > 0 && strings.ContainsRune("furbFURB", rune(s[0])) && len(s) > 1 && (s[1] == '"' || s[1] == '\'') {
		s = s[1:]
	}
	if len(s) >= 2 {
		first, last := s[0], s[len(s)-1]
		if first == last && (first == '"' || first == '\'' || first == '`') {
			inner := s[1 : len(s)-1]
			if unq, err := strconv.Unquote(`"` + strings.ReplaceAll(inner, `"`, `\"`) + `"`); err == nil {
				return unq
			}
			return inner
		}
	}
	return s
}
