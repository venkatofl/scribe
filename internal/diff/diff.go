// Package diff compares a committed OpenAPI baseline against a spec derived
// from source, classifying each difference by client impact.
package diff

import (
	"fmt"
	"sort"
	"strings"

	"github.com/venkatofl/scribe/internal/ir"
)

// Class describes the impact of a change on existing API clients.
type Class string

const (
	// Breaking means an existing client can stop working.
	Breaking Class = "breaking"
	// Additive means new surface area that existing clients can ignore.
	Additive Class = "additive"
	// Drift means code and spec disagree without a direct client impact.
	Drift Class = "drift"
)

// Change is a single difference between baseline and code.
type Change struct {
	Class     Class  `json:"class"`
	Kind      string `json:"kind"`
	Operation string `json:"operation,omitempty"`
	Subject   string `json:"subject,omitempty"`
	Message   string `json:"message"`
	At        string `json:"at,omitempty"`
}

// Result is the full comparison outcome.
type Result struct {
	Changes []Change `json:"changes"`
}

// Options tunes comparison sensitivity.
type Options struct {
	// MinConfidence ignores facts derived from code below this score, so that
	// low-confidence inferences do not produce noisy CI failures.
	MinConfidence ir.Confidence
}

// Count returns how many changes fall into class c.
func (r Result) Count(c Class) int {
	n := 0
	for _, ch := range r.Changes {
		if ch.Class == c {
			n++
		}
	}
	return n
}

// HasBreaking reports whether any change would break existing clients.
func (r Result) HasBreaking() bool { return r.Count(Breaking) > 0 }

// Empty reports whether baseline and code agree.
func (r Result) Empty() bool { return len(r.Changes) == 0 }

// Compare diffs a baseline spec against the spec derived from source code.
// `code` is treated as the truth; `baseline` is what clients currently rely on.
func Compare(baseline, code *ir.API, opts Options) Result {
	var r Result

	baseOps := index(baseline)
	codeOps := index(code)

	for _, key := range sortedKeys(baseOps) {
		codeOp, ok := codeOps[key]
		if !ok {
			r.add(Breaking, "removed_operation", key, "", "documented operation no longer exists in code", loc(baseOps[key]))
			continue
		}
		r.compareOperation(baseOps[key], codeOp, opts)
	}

	for _, key := range sortedKeys(codeOps) {
		if _, ok := baseOps[key]; !ok {
			r.add(Additive, "undocumented_operation", key, "", "operation exists in code but is missing from the spec", loc(codeOps[key]))
		}
	}

	r.compareComponents(baseline, code)
	r.sort()
	return r
}

func (r *Result) compareOperation(base, code *ir.Operation, opts Options) {
	key := base.Key()

	baseParams := paramIndex(base.Params)
	codeParams := paramIndex(code.Params)

	for name, bp := range baseParams {
		cp, ok := codeParams[name]
		if !ok {
			class, kind := Drift, "removed_optional_param"
			if bp.Required {
				class, kind = Breaking, "removed_required_param"
			}
			r.add(class, kind, key, name,
				fmt.Sprintf("%s parameter %q is documented but the handler no longer accepts it", bp.In, name), loc(base))
			continue
		}
		if cp.Confidence < opts.MinConfidence {
			continue // inference too weak to assert a difference
		}
		if !bp.Required && cp.Required {
			r.add(Breaking, "param_now_required", key, name,
				fmt.Sprintf("parameter %q changed from optional to required", name), loc(code))
		}
		if bp.Required && !cp.Required {
			r.add(Additive, "param_now_optional", key, name,
				fmt.Sprintf("parameter %q changed from required to optional", name), loc(code))
		}
		if bp.In != cp.In {
			r.add(Breaking, "param_moved", key, name,
				fmt.Sprintf("parameter %q moved from %s to %s", name, bp.In, cp.In), loc(code))
		}
		if t := typeChange(bp.Schema, cp.Schema); t != "" {
			r.add(Breaking, "param_type_changed", key, name,
				fmt.Sprintf("parameter %q type changed %s", name, t), loc(code))
		}
	}

	for name, cp := range codeParams {
		if _, ok := baseParams[name]; ok {
			continue
		}
		if cp.Confidence < opts.MinConfidence {
			continue
		}
		class, kind := Additive, "added_optional_param"
		if cp.Required {
			class, kind = Breaking, "added_required_param"
		}
		r.add(class, kind, key, name,
			fmt.Sprintf("%s parameter %q exists in code but is not documented", cp.In, name), loc(code))
	}

	baseStatuses := statusSet(base.Responses)
	codeStatuses := statusSet(code.Responses)
	for status := range baseStatuses {
		if _, ok := codeStatuses[status]; !ok {
			r.add(Breaking, "removed_response", key, fmt.Sprint(status),
				fmt.Sprintf("documented response %d is no longer produced", status), loc(base))
		}
	}
	for status, resp := range codeStatuses {
		if _, ok := baseStatuses[status]; ok {
			continue
		}
		if resp.Confidence < opts.MinConfidence {
			continue
		}
		r.add(Additive, "added_response", key, fmt.Sprint(status),
			fmt.Sprintf("code returns %d but the spec does not document it", status), loc(code))
	}

	if base.RequestBody == nil && code.RequestBody != nil && code.RequestBody.Confidence >= opts.MinConfidence {
		r.add(Breaking, "added_request_body", key, "", "handler now reads a request body that the spec does not document", loc(code))
	}
	if base.RequestBody != nil && code.RequestBody == nil {
		r.add(Drift, "removed_request_body", key, "", "spec documents a request body that the handler no longer reads", loc(base))
	}
	if base.RequestBody != nil && code.RequestBody != nil {
		if t := typeChange(base.RequestBody, code.RequestBody); t != "" {
			r.add(Breaking, "request_body_changed", key, "", "request body schema changed "+t, loc(code))
		}
	}

	if !base.Deprecated && code.Deprecated {
		r.add(Drift, "newly_deprecated", key, "", "operation is marked deprecated in code but not in the spec", loc(code))
	}
}

// compareComponents diffs shared model schemas, where field removals are the
// most common silent break.
func (r *Result) compareComponents(baseline, code *ir.API) {
	for name, bs := range baseline.Components {
		cs, ok := code.Components[name]
		if !ok {
			r.add(Drift, "removed_model", "", name, fmt.Sprintf("model %q is documented but was not found in code", name), "")
			continue
		}
		baseRequired := set(bs.Required)
		codeRequired := set(cs.Required)

		for field, bf := range bs.Properties {
			cf, ok := cs.Properties[field]
			if !ok {
				r.add(Breaking, "removed_field", "", name+"."+field,
					fmt.Sprintf("field %q was removed from model %q", field, name), "")
				continue
			}
			if t := typeChange(bf, cf); t != "" {
				r.add(Breaking, "field_type_changed", "", name+"."+field,
					fmt.Sprintf("field %q on model %q changed %s", field, name, t), "")
			}
			if !baseRequired[field] && codeRequired[field] {
				r.add(Breaking, "field_now_required", "", name+"."+field,
					fmt.Sprintf("field %q on model %q became required", field, name), "")
			}
		}
		for field := range cs.Properties {
			if _, ok := bs.Properties[field]; !ok {
				class, kind := Additive, "added_field"
				if codeRequired[field] {
					class, kind = Breaking, "added_required_field"
				}
				r.add(class, kind, "", name+"."+field,
					fmt.Sprintf("field %q on model %q is not documented", field, name), "")
			}
		}
	}
	for name := range code.Components {
		if _, ok := baseline.Components[name]; !ok {
			r.add(Additive, "undocumented_model", "", name,
				fmt.Sprintf("model %q exists in code but is missing from the spec", name), "")
		}
	}
}

// typeChange returns a human-readable description of an incompatible schema
// change, or "" when the schemas are compatible.
func typeChange(base, code *ir.Schema) string {
	if base == nil || code == nil {
		return ""
	}
	if base.Ref != "" || code.Ref != "" {
		if base.Ref != code.Ref {
			return fmt.Sprintf("from %s to %s", orAny(base.Ref), orAny(code.Ref))
		}
		return ""
	}
	// An unknown type on either side means we cannot assert a change.
	if base.Type == "" || code.Type == "" {
		return ""
	}
	if base.Type != code.Type {
		return fmt.Sprintf("from %s to %s", base.Type, code.Type)
	}
	if base.Format != code.Format && base.Format != "" && code.Format != "" {
		return fmt.Sprintf("format from %s to %s", base.Format, code.Format)
	}
	if base.Type == "array" {
		return typeChange(base.Items, code.Items)
	}
	return ""
}

func (r *Result) add(class Class, kind, op, subject, msg, at string) {
	r.Changes = append(r.Changes, Change{
		Class: class, Kind: kind, Operation: op, Subject: subject, Message: msg, At: at,
	})
}

func (r *Result) sort() {
	rank := map[Class]int{Breaking: 0, Drift: 1, Additive: 2}
	sort.SliceStable(r.Changes, func(i, j int) bool {
		a, b := r.Changes[i], r.Changes[j]
		if rank[a.Class] != rank[b.Class] {
			return rank[a.Class] < rank[b.Class]
		}
		if a.Operation != b.Operation {
			return a.Operation < b.Operation
		}
		return a.Subject < b.Subject
	})
}

func index(api *ir.API) map[string]*ir.Operation {
	out := map[string]*ir.Operation{}
	for i := range api.Operations {
		out[api.Operations[i].Key()] = &api.Operations[i]
	}
	return out
}

func paramIndex(ps []ir.Param) map[string]ir.Param {
	out := make(map[string]ir.Param, len(ps))
	for _, p := range ps {
		out[p.Name] = p
	}
	return out
}

func statusSet(rs []ir.Response) map[int]ir.Response {
	out := make(map[int]ir.Response, len(rs))
	for _, r := range rs {
		out[r.Status] = r
	}
	return out
}

func set(in []string) map[string]bool {
	out := make(map[string]bool, len(in))
	for _, v := range in {
		out[v] = true
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func loc(op *ir.Operation) string {
	if op == nil || len(op.From) == 0 {
		return ""
	}
	return op.From[0].Location()
}

func orAny(ref string) string {
	if ref == "" {
		return "inline schema"
	}
	return ref
}

// Summary renders a one-line tally, e.g. "2 breaking, 1 drift, 3 additive".
func (r Result) Summary() string {
	if r.Empty() {
		return "no differences"
	}
	var parts []string
	for _, c := range []Class{Breaking, Drift, Additive} {
		if n := r.Count(c); n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, c))
		}
	}
	return strings.Join(parts, ", ")
}
