package traffic

import (
	"encoding/json"
	"math"
	"regexp"
	"sort"

	"github.com/venkatofl/scribe/internal/ir"
)

// InferOptions tunes how aggressively shapes are generalized from samples.
type InferOptions struct {
	// MinEnumSamples is how many observations are required before a set of
	// repeated string values is proposed as an enum.
	MinEnumSamples int
	// MaxEnumValues caps enum cardinality; wider sets are treated as free text.
	MaxEnumValues int
}

func (o InferOptions) withDefaults() InferOptions {
	if o.MinEnumSamples <= 0 {
		o.MinEnumSamples = 5
	}
	if o.MaxEnumValues <= 0 {
		o.MaxEnumValues = 8
	}
	return o
}

// maxTrackedStrings bounds memory when a field holds unbounded free text.
const maxTrackedStrings = 64

// Node accumulates every value seen at one position in a JSON document.
type Node struct {
	samples int
	nulls   int
	kinds   map[string]int
	strings map[string]int
	fields  map[string]*Node
	items   *Node

	nonIntegral bool
}

// NewNode returns an empty accumulator.
func NewNode() *Node {
	return &Node{kinds: map[string]int{}, strings: map[string]int{}, fields: map[string]*Node{}}
}

// Samples reports how many values were observed at this position.
func (n *Node) Samples() int { return n.samples }

// ObserveJSON decodes a JSON document and folds it into the accumulator.
// Non-JSON payloads are ignored rather than treated as evidence.
func (n *Node) ObserveJSON(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return false
	}
	n.Observe(v)
	return true
}

// Observe folds one decoded JSON value into the accumulator.
func (n *Node) Observe(v any) {
	n.samples++

	switch t := v.(type) {
	case nil:
		n.nulls++

	case bool:
		n.kinds["boolean"]++

	case float64:
		n.kinds["number"]++
		if t != math.Trunc(t) || math.Abs(t) > 1<<53 {
			n.nonIntegral = true
		}

	case string:
		n.kinds["string"]++
		if len(n.strings) < maxTrackedStrings {
			n.strings[t]++
		} else {
			n.strings["\x00overflow"]++
		}

	case []any:
		n.kinds["array"]++
		if n.items == nil {
			n.items = NewNode()
		}
		for _, e := range t {
			n.items.Observe(e)
		}

	case map[string]any:
		n.kinds["object"]++
		for key, val := range t {
			child, ok := n.fields[key]
			if !ok {
				child = NewNode()
				n.fields[key] = child
			}
			child.Observe(val)
		}
	}
}

// Schema converts the accumulated observations into a schema.
func (n *Node) Schema(prov ir.Provenance, opts InferOptions) *ir.Schema {
	opts = opts.withDefaults()
	s := &ir.Schema{}
	s.Attribute(prov, n.confidence())

	if n.samples == 0 {
		return s
	}
	// A value seen only as null tells us nothing but its nullability.
	if n.nulls > 0 {
		s.Nullable = true
	}

	switch n.dominantKind() {
	case "boolean":
		s.Type = "boolean"

	case "number":
		if n.nonIntegral {
			s.Type = "number"
		} else {
			s.Type = "integer"
		}

	case "string":
		s.Type = "string"
		s.Format = n.stringFormat()
		if enum := n.enumValues(opts); enum != nil {
			s.Enum = enum
		}

	case "array":
		s.Type = "array"
		if n.items != nil {
			s.Items = n.items.Schema(prov, opts)
		}

	case "object":
		s.Type = "object"
		s.Properties = map[string]*ir.Schema{}
		present := n.samples - n.nulls
		for name, child := range n.fields {
			s.Properties[name] = child.Schema(prov, opts)
			// A field seen in every observed object is treated as required.
			if present > 0 && child.samples == present {
				s.Required = append(s.Required, name)
			}
		}
		sort.Strings(s.Required)
	}
	return s
}

// dominantKind returns the most frequently observed JSON type.
func (n *Node) dominantKind() string {
	best, bestCount := "", 0
	for kind, count := range n.kinds {
		if count > bestCount || (count == bestCount && kind < best) {
			best, bestCount = kind, count
		}
	}
	return best
}

// enumValues proposes an enum when a small set of values repeats often enough.
func (n *Node) enumValues(opts InferOptions) []string {
	if n.kinds["string"] < opts.MinEnumSamples {
		return nil
	}
	if _, overflowed := n.strings["\x00overflow"]; overflowed {
		return nil
	}
	if len(n.strings) > opts.MaxEnumValues || len(n.strings) == 0 {
		return nil
	}
	// Every value appearing exactly once looks like free text, not an enum.
	if len(n.strings) == n.kinds["string"] {
		return nil
	}
	out := make([]string, 0, len(n.strings))
	for v := range n.strings {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

var stringFormats = []struct {
	name string
	re   *regexp.Regexp
}{
	{"uuid", regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)},
	{"date-time", regexp.MustCompile(`^\d{4}-\d{2}-\d{2}[Tt ]\d{2}:\d{2}:\d{2}`)},
	{"date", regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)},
	{"email", regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)},
	{"uri", regexp.MustCompile(`^https?://\S+$`)},
}

// stringFormat returns a format only when every observed value matches it.
func (n *Node) stringFormat() string {
	if len(n.strings) == 0 {
		return ""
	}
	for _, f := range stringFormats {
		all := true
		for v := range n.strings {
			if !f.re.MatchString(v) {
				all = false
				break
			}
		}
		if all {
			return f.name
		}
	}
	return ""
}

// confidence scales with sample count: one request proves far less than twenty.
func (n *Node) confidence() ir.Confidence {
	switch {
	case n.samples >= 5:
		return ir.Strong
	case n.samples >= 2:
		return ir.Moderate
	case n.samples == 1:
		return 0.5
	}
	return ir.Unknown
}
