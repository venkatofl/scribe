// Package openapi renders Scribe's IR as an OpenAPI 3.1 document.
// Confidence and provenance survive as x-scribe-* extensions so downstream
// tools and human reviewers can see how much of the spec is actually known.
package openapi

import (
	"encoding/json"
	"sort"
	"strconv"

	"gopkg.in/yaml.v3"

	"github.com/venkatofl/scribe/internal/ir"
)

// Options controls rendering.
type Options struct {
	// MinConfidence drops facts scored below this threshold from the document.
	MinConfidence ir.Confidence
	// Annotate includes x-scribe-confidence and x-scribe-source extensions.
	Annotate bool
}

type object = map[string]any

// Render converts the IR into an OpenAPI 3.1 document tree.
func Render(api *ir.API, opts Options) object {
	doc := object{
		"openapi": "3.1.0",
		"info": object{
			"title":   api.Title,
			"version": api.Version,
		},
		"paths": renderPaths(api, opts),
	}

	if len(api.Servers) > 0 {
		servers := make([]any, 0, len(api.Servers))
		for _, s := range api.Servers {
			servers = append(servers, object{"url": s})
		}
		doc["servers"] = servers
	}

	if len(api.Components) > 0 {
		schemas := object{}
		for name, s := range api.Components {
			schemas[name] = renderSchema(s, api, opts)
		}
		doc["components"] = object{"schemas": schemas}
	}

	if opts.Annotate {
		info := doc["info"].(object)
		info["x-scribe-confidence"] = round(float64(api.MeanConfidence()))
		if len(api.Findings) > 0 {
			doc["x-scribe-findings"] = renderFindings(api.Findings)
		}
	}
	return doc
}

func renderPaths(api *ir.API, opts Options) object {
	paths := object{}
	for i := range api.Operations {
		op := &api.Operations[i]
		if op.Confidence < opts.MinConfidence {
			continue
		}
		item, ok := paths[op.Path].(object)
		if !ok {
			item = object{}
			paths[op.Path] = item
		}
		item[lower(op.Method)] = renderOperation(op, api, opts)
	}
	return paths
}

func renderOperation(op *ir.Operation, api *ir.API, opts Options) object {
	out := object{"responses": renderResponses(op, api, opts)}

	if op.OperationID != "" {
		out["operationId"] = op.OperationID
	}
	if op.Summary != "" {
		out["summary"] = op.Summary
	}
	if op.Description != "" {
		out["description"] = op.Description
	}
	if len(op.Tags) > 0 {
		out["tags"] = toAnySlice(op.Tags)
	}
	if op.Deprecated {
		out["deprecated"] = true
	}

	var params []any
	for i := range op.Params {
		p := &op.Params[i]
		if p.Confidence < opts.MinConfidence {
			continue
		}
		entry := object{
			"name":     p.Name,
			"in":       string(p.In),
			"required": p.Required || p.In == ir.InPath,
			"schema":   renderSchema(p.Schema, api, opts),
		}
		if p.Description != "" {
			entry["description"] = p.Description
		}
		annotate(entry, &p.Tracked, opts)
		params = append(params, entry)
	}
	if len(params) > 0 {
		out["parameters"] = params
	}

	if op.RequestBody != nil && op.RequestBody.Confidence >= opts.MinConfidence {
		out["requestBody"] = object{
			"required": true,
			"content": object{
				"application/json": object{"schema": renderSchema(op.RequestBody, api, opts)},
			},
		}
	}

	annotate(out, &op.Tracked, opts)
	return out
}

func renderResponses(op *ir.Operation, api *ir.API, opts Options) object {
	out := object{}
	for i := range op.Responses {
		r := &op.Responses[i]
		entry := object{"description": orDefault(r.Description, "Response")}
		if r.Schema != nil {
			entry["content"] = object{
				"application/json": object{"schema": renderSchema(r.Schema, api, opts)},
			}
		}
		annotate(entry, &r.Tracked, opts)
		out[strconv.Itoa(r.Status)] = entry
	}
	if len(out) == 0 {
		out["200"] = object{"description": "Response"}
	}
	return out
}

func renderSchema(s *ir.Schema, api *ir.API, opts Options) object {
	if s == nil {
		return object{}
	}
	if s.Ref != "" {
		if _, ok := api.Components[s.Ref]; ok {
			return object{"$ref": "#/components/schemas/" + s.Ref}
		}
		// Referenced model was never found in the scanned source.
		out := object{}
		if opts.Annotate {
			out["x-scribe-unresolved-ref"] = s.Ref
		}
		return out
	}

	out := object{}
	if s.Type != "" {
		if s.Nullable {
			out["type"] = []any{s.Type, "null"}
		} else {
			out["type"] = s.Type
		}
	}
	if s.Format != "" {
		out["format"] = s.Format
	}
	if len(s.Enum) > 0 {
		out["enum"] = toAnySlice(s.Enum)
	}
	if s.Items != nil && s.Type == "array" {
		out["items"] = renderSchema(s.Items, api, opts)
	}
	if len(s.Properties) > 0 {
		props := object{}
		for name, p := range s.Properties {
			props[name] = renderSchema(p, api, opts)
		}
		out["properties"] = props
	}
	if len(s.Required) > 0 {
		req := append([]string(nil), s.Required...)
		sort.Strings(req)
		out["required"] = toAnySlice(req)
	}
	if s.Example != "" {
		out["examples"] = []any{s.Example}
	}
	annotate(out, &s.Tracked, opts)
	return out
}

func renderFindings(fs []ir.Finding) []any {
	out := make([]any, 0, len(fs))
	for _, f := range fs {
		entry := object{
			"kind":     f.Kind,
			"severity": string(f.Severity),
			"message":  f.Message,
		}
		if f.Operation != "" {
			entry["operation"] = f.Operation
		}
		if f.At.File != "" {
			entry["at"] = f.At.Location()
		}
		out = append(out, entry)
	}
	return out
}

func annotate(target object, t *ir.Tracked, opts Options) {
	if !opts.Annotate {
		return
	}
	target["x-scribe-confidence"] = round(float64(t.Confidence))
	if len(t.From) > 0 {
		srcs := make([]any, 0, len(t.From))
		for _, p := range t.From {
			e := object{"source": string(p.Source)}
			if p.File != "" {
				e["file"] = p.Location()
			}
			if p.Detail != "" {
				e["detail"] = p.Detail
			}
			srcs = append(srcs, e)
		}
		target["x-scribe-source"] = srcs
	}
}

// MarshalJSON renders the document as indented JSON.
func MarshalJSON(doc object) ([]byte, error) {
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// MarshalYAML renders the document as YAML.
func MarshalYAML(doc object) ([]byte, error) {
	return yaml.Marshal(doc)
}

func lower(s string) string {
	b := []byte(s)
	for i := range b {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}
	return string(b)
}

func toAnySlice(in []string) []any {
	out := make([]any, len(in))
	for i, v := range in {
		out[i] = v
	}
	return out
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func round(f float64) float64 {
	return float64(int(f*100+0.5)) / 100
}
