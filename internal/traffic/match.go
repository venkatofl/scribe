package traffic

import (
	"strings"

	"github.com/venkatofl/scribe/internal/ir"
)

// Match finds the operation whose path template covers a concrete observed
// path, returning the values bound to each template variable.
//
// When several templates match, the one with the fewest wildcards wins, so
// /users/me is preferred over /users/{id}.
func Match(ops []ir.Operation, method, path string) (index int, bindings map[string]string) {
	observed := segments(path)
	best, bestWildcards := -1, 1<<30

	for i := range ops {
		if !strings.EqualFold(ops[i].Method, method) {
			continue
		}
		binds, wildcards, ok := bind(segments(ops[i].Path), observed)
		if !ok || wildcards >= bestWildcards {
			continue
		}
		best, bestWildcards, bindings = i, wildcards, binds
	}
	return best, bindings
}

// bind walks a template against an observed path segment by segment.
func bind(template, observed []string) (map[string]string, int, bool) {
	if len(template) != len(observed) {
		return nil, 0, false
	}
	binds := map[string]string{}
	wildcards := 0

	for i, seg := range template {
		if name, ok := templateVar(seg); ok {
			binds[name] = observed[i]
			wildcards++
			continue
		}
		if seg != observed[i] {
			return nil, 0, false
		}
	}
	return binds, wildcards, true
}

func templateVar(seg string) (string, bool) {
	if len(seg) > 2 && strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") {
		return seg[1 : len(seg)-1], true
	}
	return "", false
}

func segments(path string) []string {
	trimmed := strings.Trim(path, "/")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "/")
}

// Templatize turns a concrete observed path into a plausible template by
// replacing segments that look like identifiers. It is only used for endpoints
// that no operation matched, so the result is always low confidence.
func Templatize(path string) string {
	segs := segments(path)
	for i, s := range segs {
		if looksLikeID(s) {
			segs[i] = "{id}"
		}
	}
	if len(segs) == 0 {
		return "/"
	}
	return "/" + strings.Join(segs, "/")
}

func looksLikeID(s string) bool {
	if s == "" {
		return false
	}
	digits := 0
	for _, r := range s {
		if r >= '0' && r <= '9' {
			digits++
		}
	}
	// Numeric ids, and uuid-shaped segments.
	if digits == len(s) {
		return true
	}
	return len(s) == 36 && strings.Count(s, "-") == 4
}
