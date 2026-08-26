package nestjs

// Package nestjs extracts API operations from NestJS controllers.

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"
	typescript "github.com/tree-sitter/tree-sitter-typescript/bindings/go"

	"github.com/venkatofl/scribe/internal/extract"
	"github.com/venkatofl/scribe/internal/ir"
	"github.com/venkatofl/scribe/internal/tsutil"
)

func init() { extract.Register(&Extractor{}) }

type Extractor struct{}

func (e *Extractor) Name() string         { return "nestjs" }
func (e *Extractor) Extensions() []string { return []string{".ts"} }

func (e *Extractor) Detect(files []extract.File) float64 {
	if extract.Contains(files, "@nestjs/common") {
		return 1.0
	}
	if extract.Contains(files, "@Controller(") {
		return 0.8
	}
	return 0
}

var httpDecorators = map[string]string{
	"Get": "GET", "Post": "POST", "Put": "PUT", "Patch": "PATCH",
	"Delete": "DELETE", "Head": "HEAD", "Options": "OPTIONS", "All": "GET",
}

// defaultStatus mirrors Nest's convention that POST returns 201.
func defaultStatus(method string) int {
	if method == "POST" {
		return 201
	}
	return 200
}

type extraction struct {
	ops      []ir.Operation
	schemas  map[string]*ir.Schema
	findings []ir.Finding
}

func (e *Extractor) Extract(ctx context.Context, files []extract.File) (*extract.Result, error) {
	p := ts.NewParser()
	defer p.Close()
	if err := p.SetLanguage(ts.NewLanguage(typescript.LanguageTypescript())); err != nil {
		return nil, fmt.Errorf("load typescript grammar: %w", err)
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

// collectModels turns DTO and entity classes into component schemas.
func (x *extraction) collectModels(root *ts.Node, f extract.File) {
	for _, class := range tsutil.FindKind(root, "class_declaration") {
		name := tsutil.Text(tsutil.Field(class, "name"), f.Src)
		if !isModelName(name) || decoratorArgs(class, f.Src, "Controller") != nil {
			continue
		}
		prov := ir.Provenance{Source: ir.SourceAST, File: f.Path, Line: tsutil.Line(class), Detail: "nest dto"}
		schema := &ir.Schema{Type: "object", Properties: map[string]*ir.Schema{}}
		schema.Attribute(prov, ir.Strong)

		for _, member := range tsutil.NamedChildren(tsutil.Field(class, "body")) {
			if member.Kind() != "public_field_definition" && member.Kind() != "property_signature" {
				continue
			}
			field := tsutil.Text(tsutil.Field(member, "name"), f.Src)
			if field == "" {
				continue
			}
			fprov := prov
			fprov.Line = tsutil.Line(member)
			ann := typeText(member, f.Src)
			fs := tsType(ann, fprov)
			schema.Properties[field] = fs
			// `name?: string` and `name!: string` differ only in optionality.
			if !strings.Contains(tsutil.Text(member, f.Src), field+"?") && !fs.Nullable {
				schema.Required = append(schema.Required, field)
			}
		}
		if len(schema.Properties) > 0 {
			x.schemas[name] = schema
		}
	}
}

func isModelName(name string) bool {
	for _, suffix := range []string{"Dto", "DTO", "Entity", "Model", "Response", "Request", "Payload"} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

func (x *extraction) collectControllers(root *ts.Node, f extract.File) {
	for _, class := range tsutil.FindKind(root, "class_declaration") {
		args := decoratorArgs(class, f.Src, "Controller")
		if args == nil {
			continue
		}
		prefix := ""
		if len(args) > 0 {
			prefix = tsutil.Unquote(args[0])
		}
		for _, member := range tsutil.NamedChildren(tsutil.Field(class, "body")) {
			if member.Kind() != "method_definition" {
				continue
			}
			x.buildOperation(member, prefix, f)
		}
	}
}

func (x *extraction) buildOperation(method *ts.Node, prefix string, f extract.File) {
	var httpMethod, route string
	for name, verb := range httpDecorators {
		args := decoratorArgs(method, f.Src, name)
		if args == nil {
			continue
		}
		httpMethod = verb
		if len(args) > 0 {
			route = tsutil.Unquote(args[0])
		}
		break
	}
	if httpMethod == "" {
		return
	}

	prov := ir.Provenance{Source: ir.SourceAST, File: f.Path, Line: tsutil.Line(method), Detail: "nest route decorator"}
	op := ir.Operation{
		Method:      httpMethod,
		Path:        normalize(extract.JoinPath(prefix, route)),
		OperationID: tsutil.Text(tsutil.Field(method, "name"), f.Src),
	}
	op.Attribute(prov, ir.Certain)
	if prefix != "" {
		op.Tags = []string{strings.Trim(prefix, "/")}
	}
	if decoratorArgs(method, f.Src, "ApiDeprecated") != nil {
		op.Deprecated = true
	}

	x.readParams(&op, method, f, prov)

	status := defaultStatus(httpMethod)
	if args := decoratorArgs(method, f.Src, "HttpCode"); len(args) > 0 {
		if n, err := strconv.Atoi(strings.TrimSpace(args[0])); err == nil {
			status = n
		}
	}

	resp := ir.Response{Status: status, Description: extract.StatusText(status)}
	if ret := typeText(method, f.Src); ret != "" {
		resp.Schema = tsType(unwrapAsync(ret), prov)
		resp.Attribute(prov, ir.Strong)
	} else {
		resp.Attribute(prov, ir.Unknown)
		x.findings = append(x.findings, ir.Finding{
			Kind: "unknown_response", Severity: ir.SeverityWarn, Operation: op.Key(),
			Message: "handler has no return type annotation; response schema is unknown", At: prov,
		})
	}
	op.Responses = append(op.Responses, resp)
	x.ops = append(x.ops, op)
}

// readParams maps @Param/@Query/@Body/@Headers decorators onto the operation.
func (x *extraction) readParams(op *ir.Operation, method *ts.Node, f extract.File, prov ir.Provenance) {
	params := tsutil.Field(method, "parameters")
	for _, p := range tsutil.NamedChildren(params) {
		if p.Kind() != "required_parameter" && p.Kind() != "optional_parameter" {
			continue
		}
		pprov := prov
		pprov.Line = tsutil.Line(p)
		schema := tsType(typeText(p, f.Src), pprov)
		name := tsutil.Text(tsutil.Field(p, "pattern"), f.Src)

		switch {
		case hasDecorator(p, f.Src, "Body"):
			op.RequestBody = schema

		case hasDecorator(p, f.Src, "Param"):
			key := decoratorKey(p, f.Src, "Param", name)
			par := ir.Param{Name: key, In: ir.InPath, Required: true, Schema: schema}
			par.Attribute(pprov, ir.Certain)
			op.Params = append(op.Params, par)

		case hasDecorator(p, f.Src, "Query"):
			key := decoratorKey(p, f.Src, "Query", name)
			par := ir.Param{Name: key, In: ir.InQuery, Required: p.Kind() == "required_parameter", Schema: schema}
			par.Attribute(pprov, ir.Strong)
			op.Params = append(op.Params, par)

		case hasDecorator(p, f.Src, "Headers"):
			key := decoratorKey(p, f.Src, "Headers", name)
			par := ir.Param{Name: key, In: ir.InHeader, Schema: schema}
			par.Attribute(pprov, ir.Strong)
			op.Params = append(op.Params, par)
		}
	}
}

// --- decorator helpers ------------------------------------------------------

// decoratorArgs returns the argument texts of @name(...) applying to n, or nil
// when the decorator is absent. A present decorator with no arguments returns
// an empty non-nil slice.
func decoratorArgs(n *ts.Node, src []byte, name string) []string {
	for _, d := range decoratorNodes(n) {
		inner := firstNamed(d)
		if inner == nil {
			continue
		}
		switch inner.Kind() {
		case "call_expression":
			if tsutil.Text(tsutil.Field(inner, "function"), src) != name {
				continue
			}
			args := []string{}
			for _, a := range tsutil.NamedChildren(tsutil.Field(inner, "arguments")) {
				args = append(args, tsutil.Text(a, src))
			}
			return args
		case "identifier":
			if tsutil.Text(inner, src) == name {
				return []string{}
			}
		}
	}
	return nil
}

// decoratorNodes collects every decorator that applies to n. The TypeScript
// grammar attaches them inconsistently: parameter decorators are children,
// method decorators are preceding siblings, and a decorator on an exported
// class hangs off the enclosing export_statement.
func decoratorNodes(n *ts.Node) []*ts.Node {
	var out []*ts.Node
	collect := func(node *ts.Node) {
		for _, c := range tsutil.NamedChildren(node) {
			if c.Kind() == "decorator" {
				out = append(out, c)
			}
		}
		for prev := node.PrevNamedSibling(); prev != nil && prev.Kind() == "decorator"; prev = prev.PrevNamedSibling() {
			out = append(out, prev)
		}
	}

	collect(n)
	if parent := n.Parent(); parent != nil && parent.Kind() == "export_statement" {
		collect(parent)
	}
	return out
}

func hasDecorator(n *ts.Node, src []byte, name string) bool {
	return decoratorArgs(n, src, name) != nil
}

// decoratorKey returns the string argument of a decorator, or the fallback when
// the decorator was used without one (e.g. `@Query() q: string`).
func decoratorKey(n *ts.Node, src []byte, name, fallback string) string {
	args := decoratorArgs(n, src, name)
	if len(args) > 0 {
		if v := tsutil.Unquote(args[0]); v != "" {
			return v
		}
	}
	return fallback
}

func firstNamed(n *ts.Node) *ts.Node {
	if n == nil || n.NamedChildCount() == 0 {
		return nil
	}
	return n.NamedChild(0)
}

// typeText returns the annotated type of a node, without the leading colon.
func typeText(n *ts.Node, src []byte) string {
	for _, c := range tsutil.NamedChildren(n) {
		if c.Kind() == "type_annotation" {
			return strings.TrimSpace(strings.TrimPrefix(tsutil.Text(c, src), ":"))
		}
	}
	if t := tsutil.Field(n, "return_type"); t != nil {
		return strings.TrimSpace(strings.TrimPrefix(tsutil.Text(t, src), ":"))
	}
	return ""
}

// unwrapAsync strips Promise<> and Observable<> wrappers from a return type.
func unwrapAsync(t string) string {
	for _, wrapper := range []string{"Promise", "Observable"} {
		if strings.HasPrefix(t, wrapper+"<") && strings.HasSuffix(t, ">") {
			return strings.TrimSuffix(strings.TrimPrefix(t, wrapper+"<"), ">")
		}
	}
	return t
}

var tsScalars = map[string][2]string{
	"string": {"string", ""}, "number": {"number", ""}, "boolean": {"boolean", ""},
	"Date": {"string", "date-time"}, "any": {"", ""}, "unknown": {"", ""},
	"void": {"null", ""}, "object": {"object", ""}, "bigint": {"integer", "int64"},
}

func tsType(t string, prov ir.Provenance) *ir.Schema {
	t = strings.TrimSpace(t)
	s := &ir.Schema{}
	if t == "" {
		s.Attribute(prov, ir.Unknown)
		return s
	}

	if strings.HasSuffix(t, "| null") || strings.HasSuffix(t, "| undefined") {
		base := strings.TrimSpace(t[:strings.LastIndex(t, "|")])
		s = tsType(base, prov)
		s.Nullable = true
		return s
	}
	if strings.HasSuffix(t, "[]") {
		s.Type = "array"
		s.Items = tsType(strings.TrimSuffix(t, "[]"), prov)
		s.Attribute(prov, ir.Strong)
		return s
	}
	if strings.HasPrefix(t, "Array<") && strings.HasSuffix(t, ">") {
		s.Type = "array"
		s.Items = tsType(strings.TrimSuffix(strings.TrimPrefix(t, "Array<"), ">"), prov)
		s.Attribute(prov, ir.Strong)
		return s
	}
	if strings.HasPrefix(t, "Record<") || strings.HasPrefix(t, "Map<") {
		s.Type = "object"
		s.Attribute(prov, ir.Strong)
		return s
	}
	if v, ok := tsScalars[t]; ok {
		s.Type, s.Format = v[0], v[1]
		s.Attribute(prov, ir.Strong)
		return s
	}
	// String-literal union: 'a' | 'b'
	if strings.Contains(t, "|") && strings.Contains(t, "'") {
		s.Type = "string"
		for _, part := range strings.Split(t, "|") {
			if v := tsutil.Unquote(strings.TrimSpace(part)); v != "" {
				s.Enum = append(s.Enum, v)
			}
		}
		s.Attribute(prov, ir.Strong)
		return s
	}
	s.Ref = t
	s.Attribute(prov, ir.Strong)
	return s
}

// normalize converts Nest's `:id` route params to OpenAPI `{id}`.
func normalize(p string) string {
	var out []string
	for _, seg := range strings.Split(p, "/") {
		if strings.HasPrefix(seg, ":") {
			seg = "{" + strings.TrimSuffix(strings.TrimPrefix(seg, ":"), "?") + "}"
		}
		out = append(out, seg)
	}
	return filepath.ToSlash(strings.Join(out, "/"))
}
