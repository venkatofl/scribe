// Package fastapi extracts API operations from FastAPI source using tree-sitter.
// Every operation it emits is anchored to a decorator in real source code.
package fastapi

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"
	python "github.com/tree-sitter/tree-sitter-python/bindings/go"

	"github.com/venkatofl/scribe/internal/extract"
	"github.com/venkatofl/scribe/internal/ir"
	"github.com/venkatofl/scribe/internal/tsutil"
)

func init() { extract.Register(&Extractor{}) }

type Extractor struct{}

func (e *Extractor) Name() string         { return "fastapi" }
func (e *Extractor) Extensions() []string { return []string{".py"} }

func (e *Extractor) Detect(files []extract.File) float64 {
	switch {
	case extract.Contains(files, "from fastapi import"), extract.Contains(files, "import fastapi"):
		return 1.0
	case extract.Contains(files, "APIRouter("):
		return 0.7
	}
	return 0
}

var httpMethods = map[string]string{
	"get": "GET", "post": "POST", "put": "PUT", "patch": "PATCH",
	"delete": "DELETE", "head": "HEAD", "options": "OPTIONS",
}

var pathParamRe = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_]*)(?::[^}]+)?\}`)

// router records a FastAPI() or APIRouter() variable and its mount prefix.
type router struct {
	name   string
	prefix string
	tags   []string
	isApp  bool
}

type extraction struct {
	ops      []ir.Operation
	schemas  map[string]*ir.Schema
	findings []ir.Finding
	routers  map[string]*router
	mounts   map[string]string // router var -> extra prefix from include_router
}

func (e *Extractor) Extract(ctx context.Context, files []extract.File) (*extract.Result, error) {
	lang := ts.NewLanguage(python.Language())
	p := ts.NewParser()
	defer p.Close()
	if err := p.SetLanguage(lang); err != nil {
		return nil, fmt.Errorf("load python grammar: %w", err)
	}

	x := &extraction{
		schemas: map[string]*ir.Schema{},
		routers: map[string]*router{},
		mounts:  map[string]string{},
	}

	trees := make([]*ts.Tree, 0, len(files))
	defer func() {
		for _, t := range trees {
			t.Close()
		}
	}()

	// Pass 1: collect routers, mounts, and Pydantic models before resolving paths.
	for _, f := range files {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		tree := p.Parse(f.Src, nil)
		if tree == nil {
			x.findings = append(x.findings, ir.Finding{
				Kind: "parse_failed", Severity: ir.SeverityWarn,
				Message: "could not parse file", At: ir.Provenance{Source: ir.SourceAST, File: f.Path},
			})
			continue
		}
		trees = append(trees, tree)
		x.collectDeclarations(tree.RootNode(), f)
	}

	// Pass 2: resolve route decorators now that prefixes are known.
	for i, f := range files {
		if i >= len(trees) {
			break
		}
		x.collectRoutes(trees[i].RootNode(), f)
	}

	return &extract.Result{
		Framework:  e.Name(),
		Operations: x.ops,
		Schemas:    x.schemas,
		Findings:   x.findings,
	}, nil
}

// collectDeclarations finds app/router variables, include_router mounts, and BaseModel classes.
func (x *extraction) collectDeclarations(root *ts.Node, f extract.File) {
	tsutil.Walk(root, func(n *ts.Node) bool {
		switch n.Kind() {
		case "assignment":
			x.readRouterAssignment(n, f)
		case "call":
			x.readIncludeRouter(n, f)
		case "class_definition":
			x.readModel(n, f)
		}
		return true
	})
}

func (x *extraction) readRouterAssignment(n *ts.Node, f extract.File) {
	left, right := tsutil.Field(n, "left"), tsutil.Field(n, "right")
	if left == nil || right == nil || right.Kind() != "call" {
		return
	}
	fnName := shortName(tsutil.Text(tsutil.Field(right, "function"), f.Src))
	if fnName != "FastAPI" && fnName != "APIRouter" {
		return
	}
	r := &router{name: tsutil.Text(left, f.Src), isApp: fnName == "FastAPI"}
	kw := keywordArgs(tsutil.Field(right, "arguments"), f.Src)
	r.prefix = strings.TrimSuffix(tsutil.Unquote(kw["prefix"]), "/")
	r.tags = parseStringList(kw["tags"])
	x.routers[r.name] = r
}

func (x *extraction) readIncludeRouter(n *ts.Node, f extract.File) {
	fn := tsutil.Field(n, "function")
	if fn == nil || fn.Kind() != "attribute" || tsutil.Text(tsutil.Field(fn, "attribute"), f.Src) != "include_router" {
		return
	}
	args := tsutil.Field(n, "arguments")
	pos := positionalArgs(args, f.Src)
	if len(pos) == 0 {
		return
	}
	target := shortName(strings.TrimSpace(pos[0]))
	kw := keywordArgs(args, f.Src)
	prefix := strings.TrimSuffix(tsutil.Unquote(kw["prefix"]), "/")
	if existing, ok := x.mounts[target]; ok && existing != prefix {
		x.findings = append(x.findings, ir.Finding{
			Kind: "ambiguous_mount", Severity: ir.SeverityWarn,
			Message: fmt.Sprintf("router %q is mounted at both %q and %q; paths may be wrong", target, existing, prefix),
			At:      ir.Provenance{Source: ir.SourceAST, File: f.Path, Line: tsutil.Line(n)},
		})
		return
	}
	x.mounts[target] = prefix
}

// readModel turns a Pydantic BaseModel subclass into a component schema.
func (x *extraction) readModel(n *ts.Node, f extract.File) {
	supers := tsutil.Text(tsutil.Field(n, "superclasses"), f.Src)
	if !strings.Contains(supers, "BaseModel") && !strings.Contains(supers, "SQLModel") {
		return
	}
	name := tsutil.Text(tsutil.Field(n, "name"), f.Src)
	prov := ir.Provenance{Source: ir.SourceAST, File: f.Path, Line: tsutil.Line(n), Detail: "pydantic model"}

	schema := &ir.Schema{Type: "object", Properties: map[string]*ir.Schema{}}
	schema.Attribute(prov, ir.Strong)

	body := tsutil.Field(n, "body")
	for _, stmt := range tsutil.NamedChildren(body) {
		if stmt.Kind() != "expression_statement" || stmt.NamedChildCount() == 0 {
			continue
		}
		as := stmt.NamedChild(0)
		if as.Kind() != "assignment" {
			continue
		}
		typeNode := tsutil.Field(as, "type")
		if typeNode == nil {
			continue // untyped class attribute: not a schema field
		}
		field := tsutil.Text(tsutil.Field(as, "left"), f.Src)
		if strings.HasPrefix(field, "_") || field == "model_config" {
			continue
		}
		fprov := prov
		fprov.Line = tsutil.Line(as)
		fs := parseType(tsutil.Text(typeNode, f.Src), fprov)
		schema.Properties[field] = fs

		defaultNode := tsutil.Field(as, "right")
		if isRequiredField(defaultNode, f.Src, fs) {
			schema.Required = append(schema.Required, field)
		}
	}
	x.schemas[name] = schema
}

// isRequiredField reports whether a Pydantic field has no usable default.
func isRequiredField(def *ts.Node, src []byte, s *ir.Schema) bool {
	if def == nil {
		return !s.Nullable
	}
	text := strings.TrimSpace(tsutil.Text(def, src))
	// Field(...) with Ellipsis means "required".
	if strings.HasPrefix(text, "Field(") {
		return strings.Contains(text, "...")
	}
	return false
}

// collectRoutes resolves every decorated route handler into an ir.Operation.
func (x *extraction) collectRoutes(root *ts.Node, f extract.File) {
	for _, dec := range tsutil.FindKind(root, "decorated_definition") {
		fn := tsutil.Field(dec, "definition")
		if fn == nil || (fn.Kind() != "function_definition" && fn.Kind() != "async_function_definition") {
			continue
		}
		for _, child := range tsutil.NamedChildren(dec) {
			if child.Kind() != "decorator" {
				continue
			}
			if op, ok := x.buildOperation(child, fn, f); ok {
				x.ops = append(x.ops, op)
			}
		}
	}
}

func (x *extraction) buildOperation(dec, fn *ts.Node, f extract.File) (ir.Operation, bool) {
	call := decoratorCall(dec)
	if call == nil {
		return ir.Operation{}, false
	}
	target := tsutil.Field(call, "function")
	if target == nil || target.Kind() != "attribute" {
		return ir.Operation{}, false
	}
	method, ok := httpMethods[tsutil.Text(tsutil.Field(target, "attribute"), f.Src)]
	if !ok {
		return ir.Operation{}, false
	}
	varName := tsutil.Text(tsutil.Field(target, "object"), f.Src)
	r, known := x.routers[varName]
	if !known {
		// Common convention even when the assignment lives in another module.
		if varName != "app" && varName != "router" {
			return ir.Operation{}, false
		}
		r = &router{name: varName}
	}

	args := tsutil.Field(call, "arguments")
	pos := positionalArgs(args, f.Src)
	if len(pos) == 0 {
		return ir.Operation{}, false
	}
	rawPath := tsutil.Unquote(pos[0])
	prov := ir.Provenance{Source: ir.SourceAST, File: f.Path, Line: tsutil.Line(dec), Detail: "fastapi route decorator"}

	op := ir.Operation{
		Method: method,
		Path:   joinPath(x.mounts[varName], r.prefix, rawPath),
		Tags:   r.tags,
	}
	op.Attribute(prov, ir.Certain)

	kw := keywordArgs(args, f.Src)
	op.OperationID = tsutil.Unquote(kw["operation_id"])
	op.Summary = tsutil.Unquote(kw["summary"])
	op.Description = tsutil.Unquote(kw["description"])
	op.Deprecated = strings.TrimSpace(kw["deprecated"]) == "True"
	if tags := parseStringList(kw["tags"]); len(tags) > 0 {
		op.Tags = tags
	}
	if op.OperationID == "" {
		op.OperationID = tsutil.Text(tsutil.Field(fn, "name"), f.Src)
	}

	doc := docstring(fn, f.Src)
	if op.Summary == "" && doc != "" {
		op.Summary, op.Description = splitDoc(doc, op.Description)
	}

	x.readParams(&op, fn, f, prov)
	x.readResponses(&op, fn, f, kw, prov)
	return op, true
}

// readParams maps handler arguments onto path/query parameters and a request body.
func (x *extraction) readParams(op *ir.Operation, fn *ts.Node, f extract.File, prov ir.Provenance) {
	inPath := map[string]bool{}
	for _, m := range pathParamRe.FindAllStringSubmatch(op.Path, -1) {
		inPath[m[1]] = true
	}

	params := tsutil.Field(fn, "parameters")
	for _, p := range tsutil.NamedChildren(params) {
		name, annotation, def := decomposeParam(p, f.Src)
		if name == "" || name == "self" || name == "cls" {
			continue
		}
		pprov := prov
		pprov.Line = tsutil.Line(p)
		pprov.Detail = "handler signature"

		if frameworkParams[shortName(strings.TrimSpace(annotation))] || strings.HasPrefix(strings.TrimSpace(def), "Depends(") {
			continue // dependency injection, not part of the public surface
		}

		schema := parseType(annotation, pprov)
		marker := markerCall(def, annotation)

		switch {
		case inPath[name] || marker == "Path":
			par := ir.Param{Name: name, In: ir.InPath, Required: true, Schema: schema}
			par.Attribute(pprov, ir.Certain)
			op.Params = append(op.Params, par)

		case marker == "Header", marker == "Cookie":
			loc := ir.InHeader
			if marker == "Cookie" {
				loc = ir.InCookie
			}
			par := ir.Param{Name: name, In: loc, Required: def == "", Schema: schema}
			par.Attribute(pprov, ir.Strong)
			op.Params = append(op.Params, par)

		case marker == "Body", marker == "Form", marker == "File", isModelRef(schema):
			op.RequestBody = schema
			if annotation == "" {
				op.RequestBody.Confidence = ir.Weak
			}

		default:
			par := ir.Param{Name: name, In: ir.InQuery, Required: def == "", Schema: schema}
			conf := ir.Strong
			if annotation == "" {
				conf = ir.Weak
				x.findings = append(x.findings, ir.Finding{
					Kind: "untyped_param", Severity: ir.SeverityInfo, Operation: op.Key(),
					Message: fmt.Sprintf("query parameter %q has no type annotation; schema is a guess", name),
					At:      pprov,
				})
			}
			par.Attribute(pprov, conf)
			op.Params = append(op.Params, par)
		}
	}

	// A path placeholder with no matching handler argument means the route is broken.
	for name := range inPath {
		if !hasParam(op.Params, name) {
			par := ir.Param{Name: name, In: ir.InPath, Required: true, Schema: &ir.Schema{Type: "string"}}
			par.Attribute(prov, ir.Weak)
			op.Params = append(op.Params, par)
			x.findings = append(x.findings, ir.Finding{
				Kind: "unbound_path_param", Severity: ir.SeverityWarn, Operation: op.Key(),
				Message: fmt.Sprintf("path declares {%s} but the handler does not accept it", name),
				At:      prov,
			})
		}
	}
}

func (x *extraction) readResponses(op *ir.Operation, fn *ts.Node, f extract.File, kw map[string]string, prov ir.Provenance) {
	status := 200
	if s := strings.TrimSpace(kw["status_code"]); s != "" {
		if n, err := strconv.Atoi(shortNumeric(s)); err == nil {
			status = n
		}
	}

	var schema *ir.Schema
	conf := ir.Unknown
	if rm := strings.TrimSpace(kw["response_model"]); rm != "" {
		schema = parseType(rm, prov)
		conf = ir.Strong
	} else if rt := tsutil.Field(fn, "return_type"); rt != nil {
		schema = parseType(tsutil.Text(rt, f.Src), prov)
		conf = 0.85
	} else {
		x.findings = append(x.findings, ir.Finding{
			Kind: "unknown_response", Severity: ir.SeverityWarn, Operation: op.Key(),
			Message: "no response_model or return annotation; response schema is unknown",
			At:      prov,
		})
	}

	resp := ir.Response{Status: status, Description: "Successful Response", Schema: schema}
	resp.Attribute(prov, conf)
	op.Responses = append(op.Responses, resp)

	// FastAPI installs request validation on every route that takes parameters.
	if len(op.Params) > 0 || op.RequestBody != nil {
		v := ir.Response{Status: 422, Description: "Validation Error"}
		v.Attribute(ir.Provenance{Source: ir.SourceAST, File: f.Path, Line: prov.Line,
			Detail: "fastapi automatic request validation"}, ir.Strong)
		op.Responses = append(op.Responses, v)
	}
}

// --- node helpers -----------------------------------------------------------

// decoratorCall returns the call node inside a decorator, e.g. `app.get("/x")`.
func decoratorCall(dec *ts.Node) *ts.Node {
	for _, c := range tsutil.NamedChildren(dec) {
		if c.Kind() == "call" {
			return c
		}
	}
	return nil
}

// decomposeParam extracts (name, annotation, default) from any Python parameter form.
func decomposeParam(p *ts.Node, src []byte) (name, annotation, def string) {
	switch p.Kind() {
	case "identifier":
		return tsutil.Text(p, src), "", ""
	case "typed_parameter":
		for _, c := range tsutil.NamedChildren(p) {
			if c.Kind() == "identifier" {
				name = tsutil.Text(c, src)
				break
			}
		}
		return name, tsutil.Text(tsutil.Field(p, "type"), src), ""
	case "default_parameter":
		return tsutil.Text(tsutil.Field(p, "name"), src), "", tsutil.Text(tsutil.Field(p, "value"), src)
	case "typed_default_parameter":
		return tsutil.Text(tsutil.Field(p, "name"), src),
			tsutil.Text(tsutil.Field(p, "type"), src),
			tsutil.Text(tsutil.Field(p, "value"), src)
	}
	return "", "", ""
}

// markerCall identifies FastAPI parameter markers such as Query(...) or Body(...),
// whether written as a default value or inside Annotated[...].
func markerCall(def, annotation string) string {
	for _, candidate := range []string{"Path", "Query", "Header", "Cookie", "Body", "Form", "File"} {
		if strings.HasPrefix(strings.TrimSpace(def), candidate+"(") {
			return candidate
		}
		if strings.Contains(annotation, candidate+"(") {
			return candidate
		}
	}
	return ""
}

// keywordArgs collects `name=value` arguments from an argument_list.
func keywordArgs(args *ts.Node, src []byte) map[string]string {
	out := map[string]string{}
	for _, a := range tsutil.NamedChildren(args) {
		if a.Kind() == "keyword_argument" {
			out[tsutil.Text(tsutil.Field(a, "name"), src)] = tsutil.Text(tsutil.Field(a, "value"), src)
		}
	}
	return out
}

// positionalArgs collects non-keyword arguments in order.
func positionalArgs(args *ts.Node, src []byte) []string {
	var out []string
	for _, a := range tsutil.NamedChildren(args) {
		if a.Kind() != "keyword_argument" {
			out = append(out, tsutil.Text(a, src))
		}
	}
	return out
}

// docstring returns the leading string literal of a function body.
func docstring(fn *ts.Node, src []byte) string {
	body := tsutil.Field(fn, "body")
	if body == nil || body.NamedChildCount() == 0 {
		return ""
	}
	first := body.NamedChild(0)
	if first.Kind() != "expression_statement" || first.NamedChildCount() == 0 {
		return ""
	}
	s := first.NamedChild(0)
	if s.Kind() != "string" {
		return ""
	}
	return strings.TrimSpace(tsutil.Unquote(strings.Trim(tsutil.Text(s, src), `"'`)))
}

// splitDoc uses the first line as the summary and the remainder as description.
func splitDoc(doc, existing string) (summary, description string) {
	lines := strings.SplitN(strings.TrimSpace(doc), "\n", 2)
	summary = strings.TrimSpace(lines[0])
	description = existing
	if description == "" && len(lines) > 1 {
		description = strings.TrimSpace(lines[1])
	}
	return summary, description
}

func parseStringList(raw string) []string {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "[") {
		return nil
	}
	var out []string
	for _, part := range splitTop(strings.Trim(raw, "[]"), ',') {
		if v := tsutil.Unquote(part); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// shortNumeric turns `status.HTTP_201_CREATED` or `201` into `201`.
func shortNumeric(s string) string {
	if n := regexp.MustCompile(`\d{3}`).FindString(s); n != "" {
		return n
	}
	return s
}

func hasParam(params []ir.Param, name string) bool {
	for _, p := range params {
		if p.Name == name {
			return true
		}
	}
	return false
}

// joinPath composes mount prefix, router prefix, and route path into one clean path.
func joinPath(parts ...string) string {
	var b strings.Builder
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" || p == "/" {
			continue
		}
		if !strings.HasPrefix(p, "/") {
			p = "/" + p
		}
		b.WriteString(strings.TrimSuffix(p, "/"))
	}
	if b.Len() == 0 {
		return "/"
	}
	return b.String()
}
