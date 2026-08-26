package golang

// Package golang extracts API operations from Go routers: chi, gin, echo, and
// the net/http ServeMux patterns introduced in Go 1.22.

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"
	gogrammar "github.com/tree-sitter/tree-sitter-go/bindings/go"

	"github.com/venkatofl/scribe/internal/extract"
	"github.com/venkatofl/scribe/internal/ir"
	"github.com/venkatofl/scribe/internal/tsutil"
)

func init() { extract.Register(&Extractor{}) }

type Extractor struct{}

func (e *Extractor) Name() string         { return "go" }
func (e *Extractor) Extensions() []string { return []string{".go"} }

func (e *Extractor) Detect(files []extract.File) float64 {
	for _, marker := range []string{"chi.NewRouter()", "gin.Default()", "gin.New()", "echo.New()", "http.NewServeMux()"} {
		if extract.Contains(files, marker) {
			return 1.0
		}
	}
	return 0
}

// methodNames covers chi's Get/Post style and gin/echo's GET/POST style.
var methodNames = map[string]string{
	"Get": "GET", "Post": "POST", "Put": "PUT", "Patch": "PATCH", "Delete": "DELETE",
	"Head": "HEAD", "Options": "OPTIONS",
	"GET": "GET", "POST": "POST", "PUT": "PUT", "PATCH": "PATCH", "DELETE": "DELETE",
	"HEAD": "HEAD", "OPTIONS": "OPTIONS",
}

var routerFactories = []string{"chi.NewRouter", "gin.Default", "gin.New", "echo.New", "http.NewServeMux", "mux.NewRouter"}

// colonParamRe matches gin and echo path parameters: /users/:id
var colonParamRe = regexp.MustCompile(`:([A-Za-z_][A-Za-z0-9_]*)`)

// bracePatternRe matches net/http and chi wildcards: {id} and {rest...}
var bracePatternRe = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_]*)(\.\.\.)?\}`)

// methodPatternRe matches Go 1.22 mux patterns like "POST /items/{id}".
var methodPatternRe = regexp.MustCompile(`^([A-Z]+)\s+(/.*)$`)

type extraction struct {
	ops      []ir.Operation
	schemas  map[string]*ir.Schema
	findings []ir.Finding
	routers  map[string]bool   // variables holding a router
	groups   map[string]string // variable -> accumulated prefix
	funcs    map[string]handlerRef
	structs  map[string]*ts.Node
	srcOf    map[string]extract.File
}

type handlerRef struct {
	node *ts.Node
	file extract.File
}

func (e *Extractor) Extract(ctx context.Context, files []extract.File) (*extract.Result, error) {
	p := ts.NewParser()
	defer p.Close()
	if err := p.SetLanguage(ts.NewLanguage(gogrammar.Language())); err != nil {
		return nil, fmt.Errorf("load go grammar: %w", err)
	}

	x := &extraction{
		schemas: map[string]*ir.Schema{},
		routers: map[string]bool{},
		groups:  map[string]string{},
		funcs:   map[string]handlerRef{},
		structs: map[string]*ts.Node{},
		srcOf:   map[string]extract.File{},
	}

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
		x.collectDeclarations(p.tree.RootNode(), p.file)
	}
	for _, p := range all {
		x.walk(p.tree.RootNode(), "", p.file)
	}

	return &extract.Result{Framework: e.Name(), Operations: x.ops, Schemas: x.schemas, Findings: x.findings}, nil
}

// collectDeclarations indexes routers, groups, handler functions, and structs.
func (x *extraction) collectDeclarations(root *ts.Node, f extract.File) {
	tsutil.Walk(root, func(n *ts.Node) bool {
		switch n.Kind() {
		case "function_declaration":
			name := tsutil.Text(tsutil.Field(n, "name"), f.Src)
			x.funcs[name] = handlerRef{node: n, file: f}

		case "type_declaration":
			for _, spec := range tsutil.NamedChildren(n) {
				if spec.Kind() != "type_spec" {
					continue
				}
				body := tsutil.Field(spec, "type")
				if body == nil || body.Kind() != "struct_type" {
					continue
				}
				name := tsutil.Text(tsutil.Field(spec, "name"), f.Src)
				x.structs[name] = body
				x.srcOf[name] = f
			}

		case "short_var_declaration", "assignment_statement":
			left, right := tsutil.Field(n, "left"), tsutil.Field(n, "right")
			if left == nil || right == nil {
				return true
			}
			names := tsutil.NamedChildren(left)
			values := tsutil.NamedChildren(right)
			for i, v := range values {
				if i >= len(names) {
					break
				}
				name := tsutil.Text(names[i], f.Src)
				text := strings.TrimSpace(tsutil.Text(v, f.Src))
				for _, factory := range routerFactories {
					if strings.HasPrefix(text, factory+"(") {
						x.routers[name] = true
					}
				}
				// g := r.Group("/api")  /  sub := r.Route("/api", ...)
				if prefix, parent, ok := groupCall(v, f.Src); ok {
					x.routers[name] = true
					x.groups[name] = extract.JoinPath(x.groups[parent], prefix)
				}
			}
		}
		return true
	})

	for name, node := range x.structs {
		x.schemas[name] = x.structSchema(node, x.srcOf[name])
	}
}

// groupCall recognises `parent.Group("/p")` and returns the prefix and parent.
func groupCall(n *ts.Node, src []byte) (prefix, parent string, ok bool) {
	if n.Kind() != "call_expression" {
		return "", "", false
	}
	sel := tsutil.Field(n, "function")
	if sel == nil || sel.Kind() != "selector_expression" {
		return "", "", false
	}
	if tsutil.Text(tsutil.Field(sel, "field"), src) != "Group" {
		return "", "", false
	}
	args := tsutil.NamedChildren(tsutil.Field(n, "arguments"))
	if len(args) == 0 {
		return "", "", false
	}
	return tsutil.Unquote(tsutil.Text(args[0], src)), tsutil.Text(tsutil.Field(sel, "operand"), src), true
}

// walk descends the tree carrying the route prefix contributed by enclosing
// chi Route blocks, which nest via closures rather than variables.
func (x *extraction) walk(n *ts.Node, prefix string, f extract.File) {
	if n == nil {
		return
	}
	if n.Kind() == "call_expression" {
		if sub, nested, ok := x.routeBlock(n, f); ok {
			x.walk(sub, extract.JoinPath(prefix, nested), f)
			return
		}
		x.readRoute(n, prefix, f)
	}
	for _, c := range tsutil.NamedChildren(n) {
		x.walk(c, prefix, f)
	}
}

// routeBlock recognises `r.Route("/api", func(r chi.Router) { ... })`.
func (x *extraction) routeBlock(n *ts.Node, f extract.File) (body *ts.Node, prefix string, ok bool) {
	sel := tsutil.Field(n, "function")
	if sel == nil || sel.Kind() != "selector_expression" {
		return nil, "", false
	}
	if tsutil.Text(tsutil.Field(sel, "field"), f.Src) != "Route" {
		return nil, "", false
	}
	args := tsutil.NamedChildren(tsutil.Field(n, "arguments"))
	if len(args) < 2 || args[1].Kind() != "func_literal" {
		return nil, "", false
	}
	return args[1], tsutil.Unquote(tsutil.Text(args[0], f.Src)), true
}

func (x *extraction) readRoute(n *ts.Node, prefix string, f extract.File) {
	sel := tsutil.Field(n, "function")
	if sel == nil || sel.Kind() != "selector_expression" {
		return
	}
	field := tsutil.Text(tsutil.Field(sel, "field"), f.Src)
	recv := tsutil.Text(tsutil.Field(sel, "operand"), f.Src)

	args := tsutil.NamedChildren(tsutil.Field(n, "arguments"))
	if len(args) < 2 {
		return
	}
	rawPath := tsutil.Unquote(tsutil.Text(args[0], f.Src))
	prov := ir.Provenance{Source: ir.SourceAST, File: f.Path, Line: tsutil.Line(n), Detail: "go route registration"}

	var method string
	switch {
	case methodNames[field] != "":
		method = methodNames[field]
	case field == "HandleFunc" || field == "Handle":
		// Go 1.22 mux patterns embed the method: "GET /items/{id}".
		m := methodPatternRe.FindStringSubmatch(rawPath)
		if m == nil {
			return
		}
		method, rawPath = m[1], m[2]
	default:
		return
	}
	if !x.routers[recv] && recv != "r" && recv != "mux" && recv != "router" && recv != "e" {
		return
	}

	op := ir.Operation{
		Method: method,
		Path:   normalize(extract.JoinPath(prefix, x.groups[recv], rawPath)),
	}
	op.Attribute(prov, ir.Certain)
	op.OperationID = extract.OperationID(method, op.Path)

	x.readPathParams(&op, rawPath, prov)
	x.analyzeHandler(&op, args[len(args)-1], f, prov)
	x.ops = append(x.ops, op)
}

func (x *extraction) readPathParams(op *ir.Operation, rawPath string, prov ir.Provenance) {
	add := func(name string) {
		if extract.HasParam(op.Params, name) {
			return
		}
		s := &ir.Schema{Type: "string"}
		s.Attribute(prov, ir.Moderate) // Go route patterns carry no type information
		p := ir.Param{Name: name, In: ir.InPath, Required: true, Schema: s}
		p.Attribute(prov, ir.Certain)
		op.Params = append(op.Params, p)
	}
	for _, m := range bracePatternRe.FindAllStringSubmatch(rawPath, -1) {
		add(m[1])
	}
	for _, m := range colonParamRe.FindAllStringSubmatch(rawPath, -1) {
		add(m[1])
	}
}

// analyzeHandler resolves the handler (inline literal or named function) and
// mines it for query parameters, bound request types, and status codes.
func (x *extraction) analyzeHandler(op *ir.Operation, arg *ts.Node, f extract.File, prov ir.Provenance) {
	body, file := arg, f
	if arg.Kind() == "identifier" || arg.Kind() == "selector_expression" {
		name := tsutil.Text(arg, f.Src)
		if i := strings.LastIndex(name, "."); i >= 0 {
			name = name[i+1:]
		}
		ref, ok := x.funcs[name]
		if !ok {
			x.findings = append(x.findings, ir.Finding{
				Kind: "external_handler", Severity: ir.SeverityInfo, Operation: op.Key(),
				Message: "handler is defined outside the scanned source; parameters and responses are unknown", At: prov,
			})
			x.defaultResponse(op, prov)
			return
		}
		body, file = ref.node, ref.file
	} else if arg.Kind() != "func_literal" {
		x.defaultResponse(op, prov)
		return
	}

	statuses := map[int]bool{}
	locals := map[string]string{} // local variable -> declared type name

	tsutil.Walk(body, func(n *ts.Node) bool {
		switch n.Kind() {
		case "short_var_declaration", "var_declaration", "var_spec":
			recordLocals(n, file.Src, locals)
		case "call_expression":
			x.readHandlerCall(op, n, file, locals, statuses, prov)
		}
		return true
	})

	if len(statuses) == 0 {
		x.defaultResponse(op, prov)
		return
	}
	for code := range statuses {
		r := ir.Response{Status: code, Description: extract.StatusText(code)}
		r.Attribute(prov, ir.Moderate)
		op.Responses = append(op.Responses, r)
	}
}

func (x *extraction) readHandlerCall(op *ir.Operation, n *ts.Node, f extract.File, locals map[string]string, statuses map[int]bool, prov ir.Provenance) {
	fnText := tsutil.Text(tsutil.Field(n, "function"), f.Src)
	args := tsutil.NamedChildren(tsutil.Field(n, "arguments"))

	switch {
	// r.URL.Query().Get("q") / c.Query("q") / c.QueryParam("q")
	case strings.HasSuffix(fnText, ".Query"), strings.HasSuffix(fnText, ".QueryParam"),
		strings.HasSuffix(fnText, "Query().Get"):
		if len(args) == 1 {
			x.addQueryParam(op, tsutil.Unquote(tsutil.Text(args[0], f.Src)), prov)
		}

	case strings.HasSuffix(fnText, ".Get") && strings.Contains(fnText, "Query()"):
		if len(args) == 1 {
			x.addQueryParam(op, tsutil.Unquote(tsutil.Text(args[0], f.Src)), prov)
		}

	// json.NewDecoder(r.Body).Decode(&req) / c.ShouldBindJSON(&req) / c.Bind(&req)
	case strings.HasSuffix(fnText, ".Decode"), strings.HasSuffix(fnText, ".ShouldBindJSON"),
		strings.HasSuffix(fnText, ".BindJSON"), strings.HasSuffix(fnText, ".Bind"):
		if len(args) == 1 {
			x.bindRequestBody(op, args[0], f, locals, prov)
		}

	// w.WriteHeader(http.StatusCreated)
	case strings.HasSuffix(fnText, ".WriteHeader"):
		if len(args) == 1 {
			if code := statusValue(tsutil.Text(args[0], f.Src)); code > 0 {
				statuses[code] = true
			}
		}

	// c.JSON(http.StatusOK, payload) / c.String(200, "ok")
	case strings.HasSuffix(fnText, ".JSON"), strings.HasSuffix(fnText, ".String"),
		strings.HasSuffix(fnText, ".IndentedJSON"), strings.HasSuffix(fnText, ".XML"):
		if len(args) >= 1 {
			if code := statusValue(tsutil.Text(args[0], f.Src)); code > 0 {
				statuses[code] = true
			}
		}
	}
}

// bindRequestBody resolves `&req` to the struct type req was declared with.
func (x *extraction) bindRequestBody(op *ir.Operation, arg *ts.Node, f extract.File, locals map[string]string, prov ir.Provenance) {
	text := strings.TrimPrefix(strings.TrimSpace(tsutil.Text(arg, f.Src)), "&")
	typeName := locals[text]
	if typeName == "" {
		typeName = strings.TrimSuffix(text, "{}")
	}
	typeName = baseType(typeName)

	s := &ir.Schema{}
	if _, ok := x.structs[typeName]; ok {
		s.Ref = typeName
		s.Attribute(prov, ir.Strong)
	} else {
		s.Type = "object"
		s.Attribute(prov, ir.Weak)
		x.findings = append(x.findings, ir.Finding{
			Kind: "unknown_request_body", Severity: ir.SeverityWarn, Operation: op.Key(),
			Message: "handler decodes a request body but its type could not be resolved", At: prov,
		})
	}
	op.RequestBody = s
}

func (x *extraction) addQueryParam(op *ir.Operation, name string, prov ir.Provenance) {
	if name == "" || extract.HasParam(op.Params, name) {
		return
	}
	s := &ir.Schema{Type: "string"}
	s.Attribute(prov, ir.Weak)
	p := ir.Param{Name: name, In: ir.InQuery, Schema: s}
	p.Attribute(prov, ir.Moderate)
	op.Params = append(op.Params, p)
}

func (x *extraction) defaultResponse(op *ir.Operation, prov ir.Provenance) {
	r := ir.Response{Status: 200, Description: "OK"}
	r.Attribute(prov, ir.Unknown)
	op.Responses = append(op.Responses, r)
	x.findings = append(x.findings, ir.Finding{
		Kind: "unknown_response", Severity: ir.SeverityWarn, Operation: op.Key(),
		Message: "no status code found in the handler; assumed 200 with unknown body", At: prov,
	})
}

// structSchema converts a Go struct into a component schema using json tags.
func (x *extraction) structSchema(node *ts.Node, f extract.File) *ir.Schema {
	prov := ir.Provenance{Source: ir.SourceAST, File: f.Path, Line: tsutil.Line(node), Detail: "go struct"}
	schema := &ir.Schema{Type: "object", Properties: map[string]*ir.Schema{}}
	schema.Attribute(prov, ir.Strong)

	for _, fieldList := range tsutil.NamedChildren(node) {
		if fieldList.Kind() != "field_declaration_list" {
			continue
		}
		for _, fd := range tsutil.NamedChildren(fieldList) {
			if fd.Kind() != "field_declaration" {
				continue
			}
			typeNode := tsutil.Field(fd, "type")
			name, omitempty := jsonName(fd, f.Src)
			if name == "" || name == "-" {
				continue
			}
			fprov := prov
			fprov.Line = tsutil.Line(fd)
			fs := goType(tsutil.Text(typeNode, f.Src), fprov)
			schema.Properties[name] = fs
			if !omitempty && !fs.Nullable {
				schema.Required = append(schema.Required, name)
			}
		}
	}
	return schema
}

// jsonName reads a field's json tag, falling back to the Go field name.
func jsonName(fd *ts.Node, src []byte) (name string, omitempty bool) {
	for _, c := range tsutil.NamedChildren(fd) {
		if c.Kind() == "field_identifier" && name == "" {
			name = tsutil.Text(c, src)
		}
	}
	tag := tsutil.Field(fd, "tag")
	if tag == nil {
		return name, false
	}
	text := tsutil.Text(tag, src)
	m := regexp.MustCompile(`json:"([^"]*)"`).FindStringSubmatch(text)
	if m == nil {
		return name, false
	}
	parts := strings.Split(m[1], ",")
	if parts[0] != "" {
		name = parts[0]
	}
	for _, p := range parts[1:] {
		if p == "omitempty" {
			omitempty = true
		}
	}
	return name, omitempty
}

var goScalars = map[string][2]string{
	"string": {"string", ""}, "bool": {"boolean", ""},
	"int": {"integer", ""}, "int8": {"integer", ""}, "int16": {"integer", ""},
	"int32": {"integer", "int32"}, "int64": {"integer", "int64"},
	"uint": {"integer", ""}, "uint8": {"integer", ""}, "uint16": {"integer", ""},
	"uint32": {"integer", "int32"}, "uint64": {"integer", "int64"},
	"float32": {"number", "float"}, "float64": {"number", "double"},
	"time.Time": {"string", "date-time"}, "uuid.UUID": {"string", "uuid"},
	"json.RawMessage": {"object", ""}, "any": {"", ""}, "interface{}": {"", ""},
}

func goType(t string, prov ir.Provenance) *ir.Schema {
	t = strings.TrimSpace(t)
	s := &ir.Schema{}

	if strings.HasPrefix(t, "*") {
		s = goType(strings.TrimPrefix(t, "*"), prov)
		s.Nullable = true
		return s
	}
	if strings.HasPrefix(t, "[]") {
		s.Type = "array"
		s.Items = goType(strings.TrimPrefix(t, "[]"), prov)
		s.Attribute(prov, ir.Strong)
		return s
	}
	if strings.HasPrefix(t, "map[") {
		s.Type = "object"
		s.Attribute(prov, ir.Strong)
		return s
	}
	if v, ok := goScalars[t]; ok {
		s.Type, s.Format = v[0], v[1]
		s.Attribute(prov, ir.Strong)
		return s
	}
	s.Ref = baseType(t)
	s.Attribute(prov, ir.Strong)
	return s
}

// recordLocals notes `var x T` and `x := T{}` so bound bodies can be typed.
func recordLocals(n *ts.Node, src []byte, out map[string]string) {
	switch n.Kind() {
	case "var_spec":
		name := tsutil.Text(tsutil.Field(n, "name"), src)
		if t := tsutil.Field(n, "type"); t != nil && name != "" {
			out[name] = tsutil.Text(t, src)
		}
	case "short_var_declaration":
		left, right := tsutil.Field(n, "left"), tsutil.Field(n, "right")
		names, values := tsutil.NamedChildren(left), tsutil.NamedChildren(right)
		for i, v := range values {
			if i >= len(names) || v.Kind() != "composite_literal" {
				continue
			}
			out[tsutil.Text(names[i], src)] = tsutil.Text(tsutil.Field(v, "type"), src)
		}
	}
}

// statusValue turns `http.StatusCreated` or `201` into 201.
func statusValue(text string) int {
	text = strings.TrimSpace(text)
	if code, err := strconv.Atoi(text); err == nil && code >= 100 && code < 600 {
		return code
	}
	if code, ok := httpStatusConsts[strings.TrimPrefix(text, "http.")]; ok {
		return code
	}
	return 0
}

var httpStatusConsts = map[string]int{
	"StatusOK": 200, "StatusCreated": 201, "StatusAccepted": 202, "StatusNoContent": 204,
	"StatusMovedPermanently": 301, "StatusFound": 302, "StatusNotModified": 304,
	"StatusBadRequest": 400, "StatusUnauthorized": 401, "StatusForbidden": 403,
	"StatusNotFound": 404, "StatusConflict": 409, "StatusUnprocessableEntity": 422,
	"StatusTooManyRequests": 429, "StatusInternalServerError": 500,
	"StatusBadGateway": 502, "StatusServiceUnavailable": 503,
}

// baseType strips package qualifiers except for known stdlib scalar types.
func baseType(t string) string {
	t = strings.TrimPrefix(strings.TrimSpace(t), "*")
	if _, ok := goScalars[t]; ok {
		return t
	}
	if i := strings.LastIndex(t, "."); i >= 0 {
		return t[i+1:]
	}
	return t
}

// normalize converts gin/echo `:id` params to OpenAPI `{id}` and drops Go 1.22
// wildcard suffixes.
func normalize(p string) string {
	p = colonParamRe.ReplaceAllString(p, "{$1}")
	return bracePatternRe.ReplaceAllString(p, "{$1}")
}
