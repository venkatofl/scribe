// Package spec loads an existing OpenAPI document back into Scribe's IR so it
// can be compared against a freshly scanned source tree.
package spec

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/venkatofl/scribe/internal/ir"
)

const componentPrefix = "#/components/schemas/"

// Load reads an OpenAPI 3.x document in JSON or YAML form.
func Load(path string) (*ir.API, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read baseline: %w", err)
	}
	return Parse(data, path)
}

// Parse decodes an OpenAPI document. JSON is accepted because it is valid YAML.
func Parse(data []byte, path string) (*ir.API, error) {
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if doc == nil {
		return nil, fmt.Errorf("parse %s: document is empty", path)
	}
	if _, ok := doc["paths"]; !ok {
		return nil, fmt.Errorf("parse %s: no paths object; is this an OpenAPI document?", path)
	}

	l := &loader{path: path}
	api := &ir.API{Components: map[string]*ir.Schema{}}

	if info := mapAt(doc, "info"); info != nil {
		api.Title = str(info["title"])
		api.Version = str(info["version"])
	}
	for _, s := range slice(doc["servers"]) {
		if m, ok := s.(map[string]any); ok {
			if url := str(m["url"]); url != "" {
				api.Servers = append(api.Servers, url)
			}
		}
	}
	if comps := mapAt(doc, "components"); comps != nil {
		for name, raw := range mapAt(comps, "schemas") {
			api.Components[name] = l.schema(raw)
		}
	}

	for path, raw := range mapAt(doc, "paths") {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		for method, rawOp := range item {
			upper := strings.ToUpper(method)
			if !isHTTPMethod(upper) {
				continue
			}
			opMap, ok := rawOp.(map[string]any)
			if !ok {
				continue
			}
			api.Operations = append(api.Operations, l.operation(path, upper, opMap))
		}
	}

	api.Sort()
	return api, nil
}

type loader struct{ path string }

func (l *loader) prov() ir.Provenance {
	return ir.Provenance{Source: ir.SourceDoc, File: l.path, Detail: "openapi baseline"}
}

func (l *loader) operation(path, method string, m map[string]any) ir.Operation {
	op := ir.Operation{
		Method:      method,
		Path:        path,
		OperationID: str(m["operationId"]),
		Summary:     str(m["summary"]),
		Description: str(m["description"]),
		Deprecated:  boolean(m["deprecated"]),
	}
	op.Attribute(l.prov(), ir.Certain)

	for _, t := range slice(m["tags"]) {
		if s := str(t); s != "" {
			op.Tags = append(op.Tags, s)
		}
	}

	for _, raw := range slice(m["parameters"]) {
		pm, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		p := ir.Param{
			Name:        str(pm["name"]),
			In:          ir.In(str(pm["in"])),
			Required:    boolean(pm["required"]),
			Description: str(pm["description"]),
			Schema:      l.schema(pm["schema"]),
		}
		if p.In == ir.InPath {
			p.Required = true
		}
		p.Attribute(l.prov(), ir.Certain)
		op.Params = append(op.Params, p)
	}

	if rb := mapAt(m, "requestBody"); rb != nil {
		op.RequestBody = l.contentSchema(rb)
		if op.RequestBody != nil && !boolean(rb["required"]) {
			op.RequestBody.Confidence = ir.Strong
		}
	}

	for code, raw := range mapAt(m, "responses") {
		rm, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		status, err := strconv.Atoi(code)
		if err != nil {
			continue // ranges like "2XX" and "default" have no single status
		}
		r := ir.Response{
			Status:      status,
			Description: str(rm["description"]),
			Schema:      l.contentSchema(rm),
		}
		r.Attribute(l.prov(), ir.Certain)
		op.Responses = append(op.Responses, r)
	}
	return op
}

// contentSchema pulls the JSON media type's schema out of a content object,
// falling back to whichever media type is present.
func (l *loader) contentSchema(m map[string]any) *ir.Schema {
	content := mapAt(m, "content")
	if content == nil {
		return nil
	}
	if jsonMedia := mapAt(content, "application/json"); jsonMedia != nil {
		return l.schema(jsonMedia["schema"])
	}
	for _, raw := range content {
		if media, ok := raw.(map[string]any); ok {
			return l.schema(media["schema"])
		}
	}
	return nil
}

func (l *loader) schema(raw any) *ir.Schema {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	s := &ir.Schema{}
	s.Attribute(l.prov(), ir.Certain)

	if ref := str(m["$ref"]); ref != "" {
		s.Ref = strings.TrimPrefix(ref, componentPrefix)
		return s
	}

	// OpenAPI 3.1 expresses nullability as a type array: ["string","null"].
	switch t := m["type"].(type) {
	case string:
		s.Type = t
	case []any:
		for _, v := range t {
			if str(v) == "null" {
				s.Nullable = true
				continue
			}
			s.Type = str(v)
		}
	}
	if boolean(m["nullable"]) {
		s.Nullable = true
	}
	s.Format = str(m["format"])

	for _, e := range slice(m["enum"]) {
		s.Enum = append(s.Enum, str(e))
	}
	for _, r := range slice(m["required"]) {
		if v := str(r); v != "" {
			s.Required = append(s.Required, v)
		}
	}
	if items, ok := m["items"]; ok {
		s.Items = l.schema(items)
	}
	if props := mapAt(m, "properties"); props != nil {
		s.Properties = map[string]*ir.Schema{}
		for name, raw := range props {
			s.Properties[name] = l.schema(raw)
		}
	}
	return s
}

// --- untyped tree accessors -------------------------------------------------

func mapAt(m map[string]any, key string) map[string]any {
	if m == nil {
		return nil
	}
	out, _ := m[key].(map[string]any)
	return out
}

func slice(v any) []any {
	out, _ := v.([]any)
	return out
}

func str(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case int:
		return strconv.Itoa(t)
	case float64:
		return strconv.FormatFloat(t, 'g', -1, 64)
	case bool:
		return strconv.FormatBool(t)
	}
	return ""
}

func boolean(v any) bool {
	b, _ := v.(bool)
	return b
}

func isHTTPMethod(m string) bool {
	switch m {
	case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS", "TRACE":
		return true
	}
	return false
}
