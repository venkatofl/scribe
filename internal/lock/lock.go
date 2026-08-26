package lock

// Package lock applies human corrections from a scribe.lock file. Human input
// is the highest-precedence source: once a reviewer fixes a fact, re-scanning
// must never silently clobber it.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strconv"

	"gopkg.in/yaml.v3"

	"github.com/venkatofl/scribe/internal/ir"
)

// DefaultName is the conventional filename at the root of a scanned project.
const DefaultName = "scribe.lock"

// File is the on-disk override document.
type File struct {
	Version    int                  `yaml:"version"`
	Ignore     []string             `yaml:"ignore,omitempty"`
	Operations map[string]Operation `yaml:"operations,omitempty"`
	Models     map[string]Model     `yaml:"models,omitempty"`
}

// Operation overrides facts on a single "METHOD /path" operation.
type Operation struct {
	Summary     *string          `yaml:"summary,omitempty"`
	Description *string          `yaml:"description,omitempty"`
	Tags        []string         `yaml:"tags,omitempty"`
	Deprecated  *bool            `yaml:"deprecated,omitempty"`
	Params      map[string]Param `yaml:"params,omitempty"`
	Responses   map[string]Resp  `yaml:"responses,omitempty"`
	RequestBody *Field           `yaml:"requestBody,omitempty"`
}

// Param overrides a single parameter.
type Param struct {
	Description *string  `yaml:"description,omitempty"`
	Required    *bool    `yaml:"required,omitempty"`
	In          *string  `yaml:"in,omitempty"`
	Type        *string  `yaml:"type,omitempty"`
	Format      *string  `yaml:"format,omitempty"`
	Enum        []string `yaml:"enum,omitempty"`
	Example     *string  `yaml:"example,omitempty"`
}

// Resp overrides a single response.
type Resp struct {
	Description *string `yaml:"description,omitempty"`
	Type        *string `yaml:"type,omitempty"`
	Ref         *string `yaml:"ref,omitempty"`
}

// Model overrides a component schema.
type Model struct {
	Properties map[string]Field `yaml:"properties,omitempty"`
	Required   []string         `yaml:"required,omitempty"`
}

// Field overrides a schema field.
type Field struct {
	Type     *string  `yaml:"type,omitempty"`
	Format   *string  `yaml:"format,omitempty"`
	Ref      *string  `yaml:"ref,omitempty"`
	Nullable *bool    `yaml:"nullable,omitempty"`
	Enum     []string `yaml:"enum,omitempty"`
	Example  *string  `yaml:"example,omitempty"`
}

// Load reads a lock file. A missing file is not an error: it simply means no
// human corrections exist yet.
func Load(path string) (*File, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return &File{Version: 1}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var f File
	if err := yaml.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if f.Version == 0 {
		f.Version = 1
	}
	if f.Version != 1 {
		return nil, fmt.Errorf("%s: unsupported version %d", path, f.Version)
	}
	return &f, nil
}

// Apply overlays human corrections onto a scanned API.
func (f *File) Apply(api *ir.API, path string) {
	if f == nil {
		return
	}
	prov := ir.Provenance{Source: ir.SourceHuman, File: path, Detail: "reviewed override"}

	ignored := map[string]bool{}
	for _, key := range f.Ignore {
		ignored[key] = true
	}

	var kept []ir.Operation
	for i := range api.Operations {
		op := api.Operations[i]
		if ignored[op.Key()] {
			continue
		}
		if o, ok := f.Operations[op.Key()]; ok {
			applyOperation(&op, o, prov)
		}
		kept = append(kept, op)
	}
	api.Operations = kept

	for name, m := range f.Models {
		schema, ok := api.Components[name]
		if !ok {
			schema = &ir.Schema{Type: "object", Properties: map[string]*ir.Schema{}}
			api.Components[name] = schema
		}
		applyModel(schema, m, prov)
	}

	// Corrections resolve findings, so drop the ones the reviewer has answered.
	api.Findings = filterFindings(api.Findings, f, ignored)
	api.Sort()
}

func applyOperation(op *ir.Operation, o Operation, prov ir.Provenance) {
	if o.Summary != nil {
		op.Summary = *o.Summary
	}
	if o.Description != nil {
		op.Description = *o.Description
	}
	if o.Deprecated != nil {
		op.Deprecated = *o.Deprecated
	}
	if len(o.Tags) > 0 {
		op.Tags = o.Tags
	}
	if o.Summary != nil || o.Description != nil || len(o.Tags) > 0 || o.Deprecated != nil {
		op.Attribute(prov, ir.Certain)
	}

	for name, po := range o.Params {
		idx := paramIndex(op.Params, name)
		if idx < 0 {
			p := ir.Param{Name: name, In: ir.InQuery, Schema: &ir.Schema{}}
			op.Params = append(op.Params, p)
			idx = len(op.Params) - 1
		}
		applyParam(&op.Params[idx], po, prov)
	}

	for code, ro := range o.Responses {
		status, err := strconv.Atoi(code)
		if err != nil {
			continue
		}
		idx := responseIndex(op.Responses, status)
		if idx < 0 {
			op.Responses = append(op.Responses, ir.Response{Status: status})
			idx = len(op.Responses) - 1
		}
		r := &op.Responses[idx]
		if ro.Description != nil {
			r.Description = *ro.Description
		}
		if ro.Type != nil || ro.Ref != nil {
			if r.Schema == nil {
				r.Schema = &ir.Schema{}
			}
			if ro.Type != nil {
				r.Schema.Type = *ro.Type
			}
			if ro.Ref != nil {
				r.Schema.Ref = *ro.Ref
			}
			r.Schema.Attribute(prov, ir.Certain)
		}
		r.Attribute(prov, ir.Certain)
	}

	if o.RequestBody != nil {
		if op.RequestBody == nil {
			op.RequestBody = &ir.Schema{}
		}
		applyField(op.RequestBody, *o.RequestBody, prov)
	}
}

func applyParam(p *ir.Param, o Param, prov ir.Provenance) {
	if o.Description != nil {
		p.Description = *o.Description
	}
	if o.Required != nil {
		p.Required = *o.Required
	}
	if o.In != nil {
		p.In = ir.In(*o.In)
	}
	if p.Schema == nil {
		p.Schema = &ir.Schema{}
	}
	applyField(p.Schema, Field{Type: o.Type, Format: o.Format, Enum: o.Enum, Example: o.Example}, prov)
	p.Attribute(prov, ir.Certain)
}

func applyModel(s *ir.Schema, m Model, prov ir.Provenance) {
	if s.Properties == nil {
		s.Properties = map[string]*ir.Schema{}
	}
	for name, fo := range m.Properties {
		field, ok := s.Properties[name]
		if !ok {
			field = &ir.Schema{}
			s.Properties[name] = field
		}
		applyField(field, fo, prov)
	}
	if len(m.Required) > 0 {
		s.Required = append([]string(nil), m.Required...)
		sort.Strings(s.Required)
	}
	s.Attribute(prov, ir.Certain)
}

func applyField(s *ir.Schema, o Field, prov ir.Provenance) {
	if o.Type != nil {
		s.Type = *o.Type
	}
	if o.Format != nil {
		s.Format = *o.Format
	}
	if o.Ref != nil {
		s.Ref = *o.Ref
	}
	if o.Nullable != nil {
		s.Nullable = *o.Nullable
	}
	if len(o.Enum) > 0 {
		s.Enum = o.Enum
	}
	if o.Example != nil {
		s.Example = *o.Example
	}
	s.Attribute(prov, ir.Certain)
}

// filterFindings drops findings for operations the reviewer has ignored or
// explicitly corrected.
func filterFindings(in []ir.Finding, f *File, ignored map[string]bool) []ir.Finding {
	var out []ir.Finding
	for _, fi := range in {
		if fi.Operation != "" && ignored[fi.Operation] {
			continue
		}
		if o, ok := f.Operations[fi.Operation]; ok && resolves(fi, o) {
			continue
		}
		out = append(out, fi)
	}
	return out
}

func resolves(fi ir.Finding, o Operation) bool {
	switch fi.Kind {
	case "unknown_response":
		return len(o.Responses) > 0
	case "untyped_body", "unknown_request_body":
		return o.RequestBody != nil
	case "untyped_param", "unbound_path_param":
		return len(o.Params) > 0
	}
	return false
}

func paramIndex(ps []ir.Param, name string) int {
	for i := range ps {
		if ps[i].Name == name {
			return i
		}
	}
	return -1
}

func responseIndex(rs []ir.Response, status int) int {
	for i := range rs {
		if rs[i].Status == status {
			return i
		}
	}
	return -1
}
