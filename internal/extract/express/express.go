// Package express extracts API operations from Express applications (JS and TS).
package express

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"
	javascript "github.com/tree-sitter/tree-sitter-javascript/bindings/go"
	typescript "github.com/tree-sitter/tree-sitter-typescript/bindings/go"

	"github.com/venkatofl/scribe/internal/extract"
	"github.com/venkatofl/scribe/internal/ir"
	"github.com/venkatofl/scribe/internal/tsutil"
)

func init() { extract.Register(&Extractor{}) }

type Extractor struct{}

func (e *Extractor) Name() string { return "express" }
func (e *Extractor) Extensions() []string {
	return []string{".js", ".mjs", ".cjs", ".jsx", ".ts", ".tsx"}
}

func (e *Extractor) Detect(files []extract.File) float64 {
	switch {
	case extract.Contains(files, "require('express')"), extract.Contains(files, `require("express")`),
		extract.Contains(files, "from 'express'"), extract.Contains(files, `from "express"`):
		return 1.0
	case extract.Contains(files, "express.Router("):
		return 0.7
	}
	return 0
}

var httpMethods = map[string]string{
	"get": "GET", "post": "POST", "put": "PUT", "patch": "PATCH",
	"delete": "DELETE", "head": "HEAD", "options": "OPTIONS", "all": "GET",
}

// pathParamRe matches Express route params: /users/:id and optional /users/:id?
var pathParamRe = regexp.MustCompile(`:([A-Za-z_][A-Za-z0-9_]*)(\?)?`)

type extraction struct {
	ops      []ir.Operation
	findings []ir.Finding
	apps     map[string]bool   // variables holding an app or router
	mounts   map[string]string // router var -> mount prefix from app.use
}

func (e *Extractor) Extract(ctx context.Context, files []extract.File) (*extract.Result, error) {
	x := &extraction{apps: map[string]bool{}, mounts: map[string]string{}}

	parsers, closeAll, err := newParsers()
	if err != nil {
		return nil, err
	}
	defer closeAll()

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
		p := parsers[dialect(f.Path)]
		if p == nil {
			p = parsers["javascript"]
		}
		tree := p.Parse(f.Src, nil)
		if tree == nil {
			x.findings = append(x.findings, ir.Finding{
				Kind: "parse_failed", Severity: ir.SeverityWarn,
				Message: "could not parse file", At: ir.Provenance{Source: ir.SourceAST, File: f.Path},
			})
			continue
		}
		all = append(all, parsed{f, tree})
	}

	for _, p := range all {
		x.collectDeclarations(p.tree.RootNode(), p.file)
	}
	for _, p := range all {
		x.collectRoutes(p.tree.RootNode(), p.file)
	}

	return &extract.Result{Framework: e.Name(), Operations: x.ops, Findings: x.findings}, nil
}

// newParsers builds one parser per dialect, since TS and JSX need different grammars.
func newParsers() (map[string]*ts.Parser, func(), error) {
	langs := map[string]*ts.Language{
		"javascript": ts.NewLanguage(javascript.Language()),
		"typescript": ts.NewLanguage(typescript.LanguageTypescript()),
		"tsx":        ts.NewLanguage(typescript.LanguageTSX()),
	}
	parsers := map[string]*ts.Parser{}
	closeAll := func() {
		for _, p := range parsers {
			p.Close()
		}
	}
	for name, lang := range langs {
		p := ts.NewParser()
		if err := p.SetLanguage(lang); err != nil {
			p.Close()
			if name == "javascript" {
				closeAll()
				return nil, nil, fmt.Errorf("load javascript grammar: %w", err)
			}
			continue // a missing TS grammar degrades to JS parsing, it is not fatal
		}
		parsers[name] = p
	}
	return parsers, closeAll, nil
}

func dialect(path string) string {
	switch filepath.Ext(path) {
	case ".ts":
		return "typescript"
	case ".tsx", ".jsx":
		return "tsx"
	default:
		return "javascript"
	}
}

// collectDeclarations records app/router variables and their mount prefixes.
func (x *extraction) collectDeclarations(root *ts.Node, f extract.File) {
	tsutil.Walk(root, func(n *ts.Node) bool {
		switch n.Kind() {
		case "variable_declarator":
			name := tsutil.Text(tsutil.Field(n, "name"), f.Src)
			value := tsutil.Text(tsutil.Field(n, "value"), f.Src)
			if isAppFactory(value) {
				x.apps[name] = true
			}
		case "call_expression":
			x.readMount(n, f)
		}
		return true
	})
}

func isAppFactory(value string) bool {
	value = strings.TrimSpace(value)
	return strings.HasPrefix(value, "express()") ||
		strings.HasPrefix(value, "express.Router(") ||
		strings.HasPrefix(value, "Router(") ||
		strings.HasPrefix(value, "new Router(")
}

// readMount handles `app.use('/api', router)`.
func (x *extraction) readMount(n *ts.Node, f extract.File) {
	fn := tsutil.Field(n, "function")
	if fn == nil || fn.Kind() != "member_expression" {
		return
	}
	if tsutil.Text(tsutil.Field(fn, "property"), f.Src) != "use" {
		return
	}
	args := tsutil.NamedChildren(tsutil.Field(n, "arguments"))
	if len(args) < 2 || !isStringNode(args[0]) {
		return
	}
	prefix := strings.TrimSuffix(tsutil.Unquote(tsutil.Text(args[0], f.Src)), "/")
	for _, a := range args[1:] {
		if a.Kind() != "identifier" {
			continue
		}
		target := tsutil.Text(a, f.Src)
		if existing, ok := x.mounts[target]; ok && existing != prefix {
			x.findings = append(x.findings, ir.Finding{
				Kind: "ambiguous_mount", Severity: ir.SeverityWarn,
				Message: fmt.Sprintf("router %q is mounted at both %q and %q; paths may be wrong", target, existing, prefix),
				At:      ir.Provenance{Source: ir.SourceAST, File: f.Path, Line: tsutil.Line(n)},
			})
			continue
		}
		x.mounts[target] = prefix
	}
}

// collectRoutes finds `app.METHOD(path, ...handlers)` calls.
func (x *extraction) collectRoutes(root *ts.Node, f extract.File) {
	for _, call := range tsutil.FindKind(root, "call_expression") {
		fn := tsutil.Field(call, "function")
		if fn == nil || fn.Kind() != "member_expression" {
			continue
		}
		method, ok := httpMethods[tsutil.Text(tsutil.Field(fn, "property"), f.Src)]
		if !ok {
			continue
		}
		varName := tsutil.Text(tsutil.Field(fn, "object"), f.Src)
		if !x.apps[varName] && varName != "app" && varName != "router" {
			continue
		}
		args := tsutil.NamedChildren(tsutil.Field(call, "arguments"))
		if len(args) == 0 || !isStringNode(args[0]) {
			continue
		}

		prov := ir.Provenance{Source: ir.SourceAST, File: f.Path, Line: tsutil.Line(call), Detail: "express route registration"}
		rawPath := tsutil.Unquote(tsutil.Text(args[0], f.Src))
		op := ir.Operation{
			Method: method,
			Path:   normalizePath(joinPath(x.mounts[varName], rawPath)),
		}
		op.Attribute(prov, ir.Certain)
		op.OperationID = operationID(method, op.Path)

		x.readPathParams(&op, rawPath, prov)

		handler := lastFunction(args)
		if handler == nil {
			x.findings = append(x.findings, ir.Finding{
				Kind: "external_handler", Severity: ir.SeverityInfo, Operation: op.Key(),
				Message: "handler is a reference defined elsewhere; parameters and responses are unknown",
				At:      prov,
			})
			x.defaultResponse(&op, prov)
		} else {
			x.readHandler(&op, handler, f, prov)
		}
		x.ops = append(x.ops, op)
	}
}

func (x *extraction) readPathParams(op *ir.Operation, rawPath string, prov ir.Provenance) {
	for _, m := range pathParamRe.FindAllStringSubmatch(rawPath, -1) {
		s := &ir.Schema{Type: "string"}
		s.Attribute(prov, ir.Moderate) // Express paths are untyped; string is an assumption
		p := ir.Param{Name: m[1], In: ir.InPath, Required: m[2] != "?", Schema: s}
		p.Attribute(prov, ir.Certain)
		op.Params = append(op.Params, p)
	}
}

// readHandler infers query params, body shape, and status codes from handler code.
func (x *extraction) readHandler(op *ir.Operation, handler *ts.Node, f extract.File, prov ir.Provenance) {
	reqName, resName := handlerParamNames(handler, f.Src)
	body := map[string]bool{}
	statuses := map[int]bool{}

	tsutil.Walk(handler, func(n *ts.Node) bool {
		switch n.Kind() {
		case "member_expression":
			root, field := memberChain(n, f.Src)
			if len(root) < 2 || root[0] != reqName {
				return true
			}
			switch root[1] {
			case "query":
				if field != "" {
					x.addQueryParam(op, field, prov)
				}
			case "body":
				if field != "" {
					body[field] = true
				}
			}
		case "variable_declarator":
			// const { page, limit } = req.query
			name, value := tsutil.Field(n, "name"), tsutil.Field(n, "value")
			if name == nil || name.Kind() != "object_pattern" || value == nil {
				return true
			}
			src := strings.TrimSpace(tsutil.Text(value, f.Src))
			for _, key := range destructuredKeys(name, f.Src) {
				switch src {
				case reqName + ".query":
					x.addQueryParam(op, key, prov)
				case reqName + ".body":
					body[key] = true
				}
			}
		case "call_expression":
			if s := statusCall(n, f.Src, resName); s > 0 {
				statuses[s] = true
			}
		}
		return true
	})

	if len(body) > 0 {
		schema := &ir.Schema{Type: "object", Properties: map[string]*ir.Schema{}}
		schema.Attribute(prov, ir.Weak)
		for k := range body {
			ps := &ir.Schema{}
			ps.Attribute(prov, ir.Unknown) // field exists; its type is not observable from code
			schema.Properties[k] = ps
		}
		op.RequestBody = schema
		x.findings = append(x.findings, ir.Finding{
			Kind: "untyped_body", Severity: ir.SeverityWarn, Operation: op.Key(),
			Message: "request body fields were inferred from req.body usage; types are unknown",
			At:      prov,
		})
	}

	if len(statuses) == 0 {
		x.defaultResponse(op, prov)
		return
	}
	for code := range statuses {
		r := ir.Response{Status: code, Description: statusText(code)}
		r.Attribute(prov, ir.Moderate)
		op.Responses = append(op.Responses, r)
	}
}

func (x *extraction) addQueryParam(op *ir.Operation, name string, prov ir.Provenance) {
	if hasParam(op.Params, name) {
		return
	}
	s := &ir.Schema{Type: "string"}
	s.Attribute(prov, ir.Weak)
	p := ir.Param{Name: name, In: ir.InQuery, Required: false, Schema: s}
	p.Attribute(prov, ir.Moderate)
	op.Params = append(op.Params, p)
}

func (x *extraction) defaultResponse(op *ir.Operation, prov ir.Provenance) {
	r := ir.Response{Status: 200, Description: "OK"}
	r.Attribute(prov, ir.Unknown)
	op.Responses = append(op.Responses, r)
	x.findings = append(x.findings, ir.Finding{
		Kind: "unknown_response", Severity: ir.SeverityWarn, Operation: op.Key(),
		Message: "no response schema could be derived; assumed 200 with unknown body",
		At:      prov,
	})
}

// --- node helpers -----------------------------------------------------------

func isStringNode(n *ts.Node) bool {
	return n != nil && (n.Kind() == "string" || n.Kind() == "template_string")
}

// lastFunction returns the final function-valued argument, i.e. the route handler.
func lastFunction(args []*ts.Node) *ts.Node {
	for i := len(args) - 1; i >= 0; i-- {
		switch args[i].Kind() {
		case "arrow_function", "function_expression", "function_declaration", "function":
			return args[i]
		}
	}
	return nil
}

// handlerParamNames returns the identifiers bound to the request and response objects.
func handlerParamNames(fn *ts.Node, src []byte) (req, res string) {
	req, res = "req", "res"
	params := tsutil.Field(fn, "parameters")
	if params == nil {
		if p := tsutil.Field(fn, "parameter"); p != nil {
			return tsutil.Text(p, src), res
		}
		return req, res
	}
	named := tsutil.NamedChildren(params)
	if len(named) > 0 && named[0].Kind() == "identifier" {
		req = tsutil.Text(named[0], src)
	}
	if len(named) > 1 && named[1].Kind() == "identifier" {
		res = tsutil.Text(named[1], src)
	}
	return req, res
}

// memberChain flattens `req.query.page` into (["req","query"], "page").
func memberChain(n *ts.Node, src []byte) (root []string, field string) {
	field = tsutil.Text(tsutil.Field(n, "property"), src)
	obj := tsutil.Field(n, "object")
	if obj == nil {
		return nil, ""
	}
	parts := strings.Split(tsutil.Text(obj, src), ".")
	return parts, field
}

func destructuredKeys(pattern *ts.Node, src []byte) []string {
	var out []string
	for _, c := range tsutil.NamedChildren(pattern) {
		switch c.Kind() {
		case "shorthand_property_identifier_pattern":
			out = append(out, tsutil.Text(c, src))
		case "pair_pattern":
			out = append(out, tsutil.Text(tsutil.Field(c, "key"), src))
		case "object_assignment_pattern":
			if len(tsutil.NamedChildren(c)) > 0 {
				out = append(out, tsutil.Text(tsutil.NamedChildren(c)[0], src))
			}
		}
	}
	return out
}

// statusCall returns the numeric code in `res.status(201)`, or 0.
func statusCall(n *ts.Node, src []byte, resName string) int {
	fn := tsutil.Field(n, "function")
	if fn == nil || fn.Kind() != "member_expression" {
		return 0
	}
	if tsutil.Text(tsutil.Field(fn, "property"), src) != "status" {
		return 0
	}
	if !strings.HasPrefix(tsutil.Text(tsutil.Field(fn, "object"), src), resName) {
		return 0
	}
	args := tsutil.NamedChildren(tsutil.Field(n, "arguments"))
	if len(args) != 1 {
		return 0
	}
	code, err := strconv.Atoi(strings.TrimSpace(tsutil.Text(args[0], src)))
	if err != nil {
		return 0
	}
	return code
}

func hasParam(params []ir.Param, name string) bool {
	for _, p := range params {
		if p.Name == name {
			return true
		}
	}
	return false
}

// normalizePath converts Express `:id` syntax to OpenAPI `{id}`.
func normalizePath(p string) string {
	return pathParamRe.ReplaceAllString(p, "{$1}")
}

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

func operationID(method, path string) string {
	clean := strings.NewReplacer("/", " ", "{", "", "}", "", "-", " ", ".", " ").Replace(path)
	fields := strings.Fields(clean)
	id := strings.ToLower(method)
	for _, f := range fields {
		id += strings.ToUpper(f[:1]) + f[1:]
	}
	return id
}

var statusTexts = map[int]string{
	200: "OK", 201: "Created", 202: "Accepted", 204: "No Content",
	301: "Moved Permanently", 302: "Found", 304: "Not Modified",
	400: "Bad Request", 401: "Unauthorized", 403: "Forbidden", 404: "Not Found",
	409: "Conflict", 422: "Unprocessable Entity", 429: "Too Many Requests",
	500: "Internal Server Error", 502: "Bad Gateway", 503: "Service Unavailable",
}

func statusText(code int) string {
	if t, ok := statusTexts[code]; ok {
		return t
	}
	return "Response"
}
