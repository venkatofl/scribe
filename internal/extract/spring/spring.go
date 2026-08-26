package spring

// Package spring extracts API operations from Spring MVC and Spring Boot
// controllers.

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"
	java "github.com/tree-sitter/tree-sitter-java/bindings/go"

	"github.com/venkatofl/scribe/internal/extract"
	"github.com/venkatofl/scribe/internal/ir"
	"github.com/venkatofl/scribe/internal/tsutil"
)

func init() { extract.Register(&Extractor{}) }

type Extractor struct{}

func (e *Extractor) Name() string         { return "spring" }
func (e *Extractor) Extensions() []string { return []string{".java"} }

func (e *Extractor) Detect(files []extract.File) float64 {
	switch {
	case extract.Contains(files, "org.springframework.web.bind.annotation"):
		return 1.0
	case extract.Contains(files, "@RestController"), extract.Contains(files, "@RequestMapping"):
		return 0.8
	}
	return 0
}

var mappingAnnotations = map[string]string{
	"GetMapping": "GET", "PostMapping": "POST", "PutMapping": "PUT",
	"PatchMapping": "PATCH", "DeleteMapping": "DELETE",
}

var pathVarRe = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_]*)(?::[^}]+)?\}`)

type extraction struct {
	ops      []ir.Operation
	schemas  map[string]*ir.Schema
	findings []ir.Finding
}

func (e *Extractor) Extract(ctx context.Context, files []extract.File) (*extract.Result, error) {
	p := ts.NewParser()
	defer p.Close()
	if err := p.SetLanguage(ts.NewLanguage(java.Language())); err != nil {
		return nil, fmt.Errorf("load java grammar: %w", err)
	}

	x := &extraction{schemas: map[string]*ir.Schema{}}
	type parsed struct {
		file extract.File
		tree *ts.Tree
	}
	var all []parsed
	defer func() {
		for _, p := range all {
			p.tree.Close()
		}
	}()

	for _, f := range files {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		tree := p.Parse(f.Src, nil)
		if tree == nil {
			continue
		}
		all = append(all, parsed{f, tree})
	}

	for _, p := range all {
		x.collectModels(p.tree.RootNode(), p.file)
	}
	for _, p := range all {
		x.collectControllers(p.tree.RootNode(), p.file)
	}

	return &extract.Result{Framework: e.Name(), Operations: x.ops, Schemas: x.schemas, Findings: x.findings}, nil
}

// collectModels turns records and plain DTO classes into component schemas.
func (x *extraction) collectModels(root *ts.Node, f extract.File) {
	for _, rec := range tsutil.FindKind(root, "record_declaration") {
		name := tsutil.Text(tsutil.Field(rec, "name"), f.Src)
		prov := ir.Provenance{Source: ir.SourceAST, File: f.Path, Line: tsutil.Line(rec), Detail: "java record"}
		schema := &ir.Schema{Type: "object", Properties: map[string]*ir.Schema{}}
		schema.Attribute(prov, ir.Strong)

		for _, p := range tsutil.NamedChildren(tsutil.Field(rec, "parameters")) {
			if p.Kind() != "formal_parameter" {
				continue
			}
			field := tsutil.Text(tsutil.Field(p, "name"), f.Src)
			fs := javaType(tsutil.Text(tsutil.Field(p, "type"), f.Src), prov)
			schema.Properties[field] = fs
			if !fs.Nullable {
				schema.Required = append(schema.Required, field)
			}
		}
		x.schemas[name] = schema
	}

	for _, class := range tsutil.FindKind(root, "class_declaration") {
		if hasAnnotation(class, f.Src, "RestController") || hasAnnotation(class, f.Src, "Controller") {
			continue
		}
		name := tsutil.Text(tsutil.Field(class, "name"), f.Src)
		if !isModelName(name) {
			continue
		}
		prov := ir.Provenance{Source: ir.SourceAST, File: f.Path, Line: tsutil.Line(class), Detail: "java dto"}
		schema := &ir.Schema{Type: "object", Properties: map[string]*ir.Schema{}}
		schema.Attribute(prov, ir.Strong)

		for _, member := range tsutil.NamedChildren(tsutil.Field(class, "body")) {
			if member.Kind() != "field_declaration" {
				continue
			}
			typeText := tsutil.Text(tsutil.Field(member, "type"), f.Src)
			for _, d := range tsutil.NamedChildren(member) {
				if d.Kind() != "variable_declarator" {
					continue
				}
				field := tsutil.Text(tsutil.Field(d, "name"), f.Src)
				fs := javaType(typeText, prov)
				schema.Properties[field] = fs
				if !fs.Nullable {
					schema.Required = append(schema.Required, field)
				}
			}
		}
		if len(schema.Properties) > 0 {
			x.schemas[name] = schema
		}
	}
}

func isModelName(name string) bool {
	for _, suffix := range []string{"Dto", "DTO", "Request", "Response", "Entity", "Model", "Payload"} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

func (x *extraction) collectControllers(root *ts.Node, f extract.File) {
	for _, class := range tsutil.FindKind(root, "class_declaration") {
		if !hasAnnotation(class, f.Src, "RestController") && !hasAnnotation(class, f.Src, "Controller") {
			continue
		}
		prefix := ""
		if args := annotationArgs(class, f.Src, "RequestMapping"); args != nil {
			prefix = strings.TrimSuffix(firstPath(args), "/")
		}
		className := tsutil.Text(tsutil.Field(class, "name"), f.Src)

		for _, member := range tsutil.NamedChildren(tsutil.Field(class, "body")) {
			if member.Kind() != "method_declaration" {
				continue
			}
			x.buildOperation(member, prefix, className, f)
		}
	}
}

func (x *extraction) buildOperation(method *ts.Node, prefix, className string, f extract.File) {
	var httpMethod, route string

	for name, verb := range mappingAnnotations {
		args := annotationArgs(method, f.Src, name)
		if args == nil {
			continue
		}
		httpMethod, route = verb, firstPath(args)
		break
	}
	if httpMethod == "" {
		// @RequestMapping(method = RequestMethod.POST, path = "/x")
		args := annotationArgs(method, f.Src, "RequestMapping")
		if args == nil {
			return
		}
		httpMethod = requestMethodOf(args)
		route = firstPath(args)
		if httpMethod == "" {
			return
		}
	}

	prov := ir.Provenance{Source: ir.SourceAST, File: f.Path, Line: tsutil.Line(method), Detail: "spring mapping annotation"}
	op := ir.Operation{
		Method:      httpMethod,
		Path:        extract.JoinPath(prefix, route),
		OperationID: tsutil.Text(tsutil.Field(method, "name"), f.Src),
		Tags:        []string{strings.TrimSuffix(className, "Controller")},
	}
	op.Attribute(prov, ir.Certain)
	if hasAnnotation(method, f.Src, "Deprecated") {
		op.Deprecated = true
	}

	x.readParams(&op, method, f, prov)

	status := 200
	if args := annotationArgs(method, f.Src, "ResponseStatus"); len(args) > 0 {
		if code := statusValue(args["value"]); code > 0 {
			status = code
		}
	}
	resp := ir.Response{Status: status, Description: extract.StatusText(status)}
	ret := tsutil.Text(tsutil.Field(method, "type"), f.Src)
	if ret != "" && ret != "void" {
		resp.Schema = javaType(unwrapContainer(ret), prov)
		resp.Attribute(prov, ir.Strong)
	} else {
		resp.Attribute(prov, ir.Unknown)
	}
	op.Responses = append(op.Responses, resp)
	x.ops = append(x.ops, op)
}

func (x *extraction) readParams(op *ir.Operation, method *ts.Node, f extract.File, prov ir.Provenance) {
	declared := map[string]bool{}

	for _, p := range tsutil.NamedChildren(tsutil.Field(method, "parameters")) {
		if p.Kind() != "formal_parameter" {
			continue
		}
		name := tsutil.Text(tsutil.Field(p, "name"), f.Src)
		schema := javaType(tsutil.Text(tsutil.Field(p, "type"), f.Src), prov)
		pprov := prov
		pprov.Line = tsutil.Line(p)

		switch {
		case hasAnnotation(p, f.Src, "RequestBody"):
			op.RequestBody = schema

		case hasAnnotation(p, f.Src, "PathVariable"):
			key := annotationName(p, f.Src, "PathVariable", name)
			par := ir.Param{Name: key, In: ir.InPath, Required: true, Schema: schema}
			par.Attribute(pprov, ir.Certain)
			op.Params = append(op.Params, par)
			declared[key] = true

		case hasAnnotation(p, f.Src, "RequestParam"):
			key := annotationName(p, f.Src, "RequestParam", name)
			args := annotationArgs(p, f.Src, "RequestParam")
			required := args["required"] != "false" && args["defaultValue"] == ""
			par := ir.Param{Name: key, In: ir.InQuery, Required: required, Schema: schema}
			par.Attribute(pprov, ir.Strong)
			op.Params = append(op.Params, par)

		case hasAnnotation(p, f.Src, "RequestHeader"):
			key := annotationName(p, f.Src, "RequestHeader", name)
			par := ir.Param{Name: key, In: ir.InHeader, Schema: schema}
			par.Attribute(pprov, ir.Strong)
			op.Params = append(op.Params, par)
		}
	}

	for _, m := range pathVarRe.FindAllStringSubmatch(op.Path, -1) {
		if declared[m[1]] {
			continue
		}
		s := &ir.Schema{Type: "string"}
		s.Attribute(prov, ir.Weak)
		par := ir.Param{Name: m[1], In: ir.InPath, Required: true, Schema: s}
		par.Attribute(prov, ir.Weak)
		op.Params = append(op.Params, par)
		x.findings = append(x.findings, ir.Finding{
			Kind: "unbound_path_param", Severity: ir.SeverityWarn, Operation: op.Key(),
			Message: fmt.Sprintf("path declares {%s} but no @PathVariable binds it", m[1]), At: prov,
		})
	}
}

// --- annotation helpers -----------------------------------------------------

// annotationArgs returns the named arguments of @name(...) on n, with the sole
// positional argument stored under "value". A bare @name returns an empty map.
func annotationArgs(n *ts.Node, src []byte, name string) map[string]string {
	for _, ann := range annotationsOf(n) {
		if tsutil.Text(tsutil.Field(ann, "name"), src) != name {
			continue
		}
		out := map[string]string{}
		args := tsutil.Field(ann, "arguments")
		if args == nil {
			return out
		}
		for _, a := range tsutil.NamedChildren(args) {
			if a.Kind() == "element_value_pair" {
				out[tsutil.Text(tsutil.Field(a, "key"), src)] = strings.TrimSpace(tsutil.Text(tsutil.Field(a, "value"), src))
				continue
			}
			out["value"] = strings.TrimSpace(tsutil.Text(a, src))
		}
		return out
	}
	return nil
}

func annotationsOf(n *ts.Node) []*ts.Node {
	var out []*ts.Node
	for _, c := range tsutil.NamedChildren(n) {
		switch c.Kind() {
		case "annotation", "marker_annotation":
			out = append(out, c)
		case "modifiers":
			for _, m := range tsutil.NamedChildren(c) {
				if m.Kind() == "annotation" || m.Kind() == "marker_annotation" {
					out = append(out, m)
				}
			}
		}
	}
	return out
}

func hasAnnotation(n *ts.Node, src []byte, name string) bool {
	return annotationArgs(n, src, name) != nil
}

// annotationName resolves @PathVariable("id") and @RequestParam(name = "q").
func annotationName(n *ts.Node, src []byte, ann, fallback string) string {
	args := annotationArgs(n, src, ann)
	for _, key := range []string{"value", "name"} {
		if v := tsutil.Unquote(args[key]); v != "" {
			return v
		}
	}
	return fallback
}

// firstPath reads the route from either the positional value or path/value keys.
func firstPath(args map[string]string) string {
	for _, key := range []string{"value", "path"} {
		if v := args[key]; v != "" {
			// Spring allows arrays: @GetMapping({"/a", "/b"})
			v = strings.Trim(strings.TrimSpace(v), "{}")
			if i := strings.Index(v, ","); i >= 0 {
				v = v[:i]
			}
			return tsutil.Unquote(v)
		}
	}
	return ""
}

func requestMethodOf(args map[string]string) string {
	v := args["method"]
	if v == "" {
		return ""
	}
	if i := strings.LastIndex(v, "."); i >= 0 {
		v = v[i+1:]
	}
	v = strings.Trim(strings.TrimSpace(v), "{}")
	if _, ok := map[string]bool{"GET": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true}[v]; ok {
		return v
	}
	return ""
}

func statusValue(v string) int {
	if v == "" {
		return 0
	}
	if i := strings.LastIndex(v, "."); i >= 0 {
		v = v[i+1:]
	}
	if code, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
		return code
	}
	return httpStatusNames[strings.TrimSpace(v)]
}

var httpStatusNames = map[string]int{
	"OK": 200, "CREATED": 201, "ACCEPTED": 202, "NO_CONTENT": 204,
	"BAD_REQUEST": 400, "UNAUTHORIZED": 401, "FORBIDDEN": 403, "NOT_FOUND": 404,
	"CONFLICT": 409, "UNPROCESSABLE_ENTITY": 422, "INTERNAL_SERVER_ERROR": 500,
}

var javaScalars = map[string][2]string{
	"String": {"string", ""}, "CharSequence": {"string", ""},
	"int": {"integer", "int32"}, "Integer": {"integer", "int32"},
	"long": {"integer", "int64"}, "Long": {"integer", "int64"},
	"short": {"integer", ""}, "Short": {"integer", ""},
	"double": {"number", "double"}, "Double": {"number", "double"},
	"float": {"number", "float"}, "Float": {"number", "float"},
	"boolean": {"boolean", ""}, "Boolean": {"boolean", ""},
	"BigDecimal": {"string", "decimal"}, "UUID": {"string", "uuid"},
	"Instant": {"string", "date-time"}, "LocalDateTime": {"string", "date-time"},
	"LocalDate": {"string", "date"}, "OffsetDateTime": {"string", "date-time"},
	"Object": {"", ""}, "void": {"null", ""}, "Void": {"null", ""},
}

func javaType(t string, prov ir.Provenance) *ir.Schema {
	t = strings.TrimSpace(t)
	s := &ir.Schema{}
	if t == "" {
		s.Attribute(prov, ir.Unknown)
		return s
	}

	if base, inner, ok := generic(t); ok {
		switch base {
		case "Optional":
			s = javaType(inner, prov)
			s.Nullable = true
			return s
		case "List", "Set", "Collection", "Iterable", "Flux", "Page":
			s.Type = "array"
			s.Items = javaType(inner, prov)
			s.Attribute(prov, ir.Strong)
			return s
		case "Map":
			s.Type = "object"
			s.Attribute(prov, ir.Strong)
			return s
		case "ResponseEntity", "Mono", "CompletableFuture", "Callable":
			return javaType(inner, prov)
		}
	}
	if strings.HasSuffix(t, "[]") {
		s.Type = "array"
		s.Items = javaType(strings.TrimSuffix(t, "[]"), prov)
		s.Attribute(prov, ir.Strong)
		return s
	}
	if v, ok := javaScalars[shortName(t)]; ok {
		s.Type, s.Format = v[0], v[1]
		s.Attribute(prov, ir.Strong)
		return s
	}
	s.Ref = shortName(t)
	s.Attribute(prov, ir.Strong)
	return s
}

// unwrapContainer removes ResponseEntity/Mono wrappers from a return type.
func unwrapContainer(t string) string {
	if base, inner, ok := generic(t); ok {
		switch base {
		case "ResponseEntity", "Mono", "CompletableFuture", "Callable", "HttpEntity":
			return inner
		}
	}
	return t
}

// generic splits `List<Order>` into ("List", "Order").
func generic(t string) (base, inner string, ok bool) {
	open := strings.Index(t, "<")
	if open < 0 || !strings.HasSuffix(t, ">") {
		return "", "", false
	}
	return shortName(t[:open]), strings.TrimSpace(t[open+1 : len(t)-1]), true
}

func shortName(t string) string {
	t = strings.TrimSpace(t)
	if i := strings.LastIndex(t, "."); i >= 0 {
		return t[i+1:]
	}
	return t
}
