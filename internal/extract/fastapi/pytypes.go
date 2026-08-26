package fastapi

import (
	"strings"

	"github.com/venkatofl/scribe/internal/ir"
)

// scalarTypes maps Python builtin and stdlib types to JSON Schema types/formats.
var scalarTypes = map[string][2]string{
	"str":            {"string", ""},
	"int":            {"integer", ""},
	"float":          {"number", "double"},
	"bool":           {"boolean", ""},
	"bytes":          {"string", "byte"},
	"UUID":           {"string", "uuid"},
	"datetime":       {"string", "date-time"},
	"date":           {"string", "date"},
	"time":           {"string", "time"},
	"Decimal":        {"string", "decimal"},
	"EmailStr":       {"string", "email"},
	"AnyUrl":         {"string", "uri"},
	"HttpUrl":        {"string", "uri"},
	"Any":            {"", ""},
	"None":           {"null", ""},
	"NoneType":       {"null", ""},
	"Path":           {"string", "path"},
	"FileResponse":   {"string", "binary"},
	"StreamingBody":  {"string", "binary"},
	"JSONResponse":   {"object", ""},
	"Response":       {"", ""},
	"HTMLResponse":   {"string", ""},
	"PlainTextResp":  {"string", ""},
	"RedirectResult": {"string", ""},
}

// frameworkParams are handler arguments injected by FastAPI, not part of the API surface.
var frameworkParams = map[string]bool{
	"Request": true, "Response": true, "BackgroundTasks": true,
	"WebSocket": true, "SecurityScopes": true, "UploadFile": true,
}

// parseType converts a Python type annotation's source text into a Schema.
// It handles Optional/Union, containers, and PEP 604 unions.
func parseType(ann string, prov ir.Provenance) *ir.Schema {
	ann = strings.TrimSpace(ann)
	ann = strings.Trim(ann, `"'`) // string-literal forward references
	if ann == "" {
		s := &ir.Schema{}
		s.Attribute(prov, ir.Unknown)
		return s
	}

	// PEP 604: `Item | None`
	if parts := splitTop(ann, '|'); len(parts) > 1 {
		return unionSchema(parts, prov)
	}

	base, inner, ok := splitSubscript(ann)
	if !ok {
		return namedSchema(ann, prov)
	}

	switch shortName(base) {
	case "Optional":
		s := parseType(inner, prov)
		s.Nullable = true
		return s
	case "Union":
		return unionSchema(splitTop(inner, ','), prov)
	case "List", "list", "Sequence", "Iterable", "Set", "set", "Tuple", "tuple", "FrozenSet":
		s := &ir.Schema{Type: "array", Items: parseType(firstArg(inner), prov)}
		s.Attribute(prov, ir.Strong)
		return s
	case "Dict", "dict", "Mapping", "DefaultDict":
		s := &ir.Schema{Type: "object"}
		if args := splitTop(inner, ','); len(args) == 2 {
			s.Properties = nil
			s.Items = parseType(args[1], prov) // value type, carried for emitters
		}
		s.Attribute(prov, ir.Strong)
		return s
	case "Annotated":
		return parseType(firstArg(inner), prov)
	case "Literal":
		s := &ir.Schema{Type: "string"}
		for _, v := range splitTop(inner, ',') {
			s.Enum = append(s.Enum, strings.Trim(strings.TrimSpace(v), `"'`))
		}
		s.Attribute(prov, ir.Strong)
		return s
	default:
		return namedSchema(base, prov)
	}
}

func unionSchema(parts []string, prov ir.Provenance) *ir.Schema {
	var nullable bool
	var kept []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "None" || p == "NoneType" {
			nullable = true
			continue
		}
		kept = append(kept, p)
	}
	if len(kept) == 0 {
		s := &ir.Schema{Type: "null"}
		s.Attribute(prov, ir.Strong)
		return s
	}
	s := parseType(kept[0], prov)
	s.Nullable = s.Nullable || nullable
	if len(kept) > 1 {
		// A true multi-type union needs human review to model properly.
		s.Confidence = ir.Weak
	}
	return s
}

func namedSchema(name string, prov ir.Provenance) *ir.Schema {
	n := shortName(strings.TrimSpace(name))
	if t, ok := scalarTypes[n]; ok {
		s := &ir.Schema{Type: t[0], Format: t[1]}
		s.Attribute(prov, ir.Strong)
		return s
	}
	// Unknown identifier: assume a user-defined model and emit a component ref.
	s := &ir.Schema{Ref: n}
	s.Attribute(prov, ir.Strong)
	return s
}

// shortName strips module qualifiers: `typing.List` -> `List`.
func shortName(s string) string {
	if i := strings.LastIndex(s, "."); i >= 0 {
		return s[i+1:]
	}
	return s
}

// splitSubscript separates `List[int]` into ("List", "int").
func splitSubscript(s string) (base, inner string, ok bool) {
	open := strings.Index(s, "[")
	if open < 0 || !strings.HasSuffix(s, "]") {
		return "", "", false
	}
	return s[:open], s[open+1 : len(s)-1], true
}

func firstArg(s string) string {
	parts := splitTop(s, ',')
	if len(parts) == 0 {
		return ""
	}
	return strings.TrimSpace(parts[0])
}

// splitTop splits on sep, ignoring separators nested inside brackets.
func splitTop(s string, sep rune) []string {
	var out []string
	depth := 0
	start := 0
	for i, r := range s {
		switch r {
		case '[', '(', '{':
			depth++
		case ']', ')', '}':
			depth--
		case sep:
			if depth == 0 {
				out = append(out, strings.TrimSpace(s[start:i]))
				start = i + len(string(sep))
			}
		}
	}
	out = append(out, strings.TrimSpace(s[start:]))
	var kept []string
	for _, p := range out {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return kept
}

// isModelRef reports whether the schema points at a user-defined component.
func isModelRef(s *ir.Schema) bool {
	if s == nil {
		return false
	}
	if s.Ref != "" {
		return true
	}
	return s.Type == "array" && isModelRef(s.Items)
}
