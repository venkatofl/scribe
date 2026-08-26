package flask

// Package flask extracts API operations from Flask applications.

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

func (e *Extractor) Name() string         { return "flask" }
func (e *Extractor) Extensions() []string { return []string{".py"} }

func (e *Extractor) Detect(files []extract.File) float64 {
	switch {
	case extract.Contains(files, "from flask import"), extract.Contains(files, "import flask"):
		return 1.0
	case extract.Contains(files, "Blueprint("):
		return 0.6
	}
	return 0
}

var shorthandMethods = map[string]string{
	"get": "GET", "post": "POST", "put": "PUT", "patch": "PATCH",
	"delete": "DELETE", "head": "HEAD", "options": "OPTIONS",
}

// converterRe matches Flask path converters: <int:user_id>, <uuid:id>, <name>.
var converterRe = regexp.MustCompile(`<(?:([a-z]+)(?:\([^)]*\))?:)?([A-Za-z_][A-Za-z0-9_]*)>`)

// converterTypes maps Flask's built-in URL converters to JSON Schema types.
var converterTypes = map[string][2]string{
	"int":    {"integer", ""},
	"float":  {"number", "double"},
	"uuid":   {"string", "uuid"},
	"path":   {"string", "path"},
	"string": {"string", ""},
}

type blueprint struct {
	prefix string
	name   string
}

type extraction struct {
	ops        []ir.Operation
	findings   []ir.Finding
	blueprints map[string]blueprint
	mounts     map[string]string
}

func (e *Extractor) Extract(ctx context.Context, files []extract.File) (*extract.Result, error) {
	p := ts.NewParser()
	defer p.Close()
	if err := p.SetLanguage(ts.NewLanguage(python.Language())); err != nil {
		return nil, fmt.Errorf("load python grammar: %w", err)
	}

	x := &extraction{blueprints: map[string]blueprint{}, mounts: map[string]string{}}
	var trees []*ts.Tree
	defer func() {
		for _, t := range trees {
			t.Close()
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
		trees = append(trees, tree)
		x.collectDeclarations(tree.RootNode(), f)
	}
	for i, f := range files {
		if i < len(trees) {
			x.collectRoutes(trees[i].RootNode(), f)
		}
	}

	return &extract.Result{Framework: e.Name(), Operations: x.ops, Findings: x.findings}, nil
}

func (x *extraction) collectDeclarations(root *ts.Node, f extract.File) {
	tsutil.Walk(root, func(n *ts.Node) bool {
		switch n.Kind() {
		case "assignment":
			left, right := tsutil.Field(n, "left"), tsutil.Field(n, "right")
			if left == nil || right == nil || right.Kind() != "call" {
				return true
			}
			if shortName(tsutil.Text(tsutil.Field(right, "function"), f.Src)) != "Blueprint" {
				return true
			}
			kw := keywordArgs(tsutil.Field(right, "arguments"), f.Src)
			x.blueprints[tsutil.Text(left, f.Src)] = blueprint{
				prefix: strings.TrimSuffix(tsutil.Unquote(kw["url_prefix"]), "/"),
				name:   tsutil.Text(left, f.Src),
			}
		case "call":
			x.readRegister(n, f)
		}
		return true
	})
}

// readRegister handles `app.register_blueprint(bp, url_prefix="/api")`.
func (x *extraction) readRegister(n *ts.Node, f extract.File) {
	fn := tsutil.Field(n, "function")
	if fn == nil || fn.Kind() != "attribute" {
		return
	}
	if tsutil.Text(tsutil.Field(fn, "attribute"), f.Src) != "register_blueprint" {
		return
	}
	args := tsutil.Field(n, "arguments")
	pos := positionalArgs(args, f.Src)
	if len(pos) == 0 {
		return
	}
	kw := keywordArgs(args, f.Src)
	x.mounts[shortName(strings.TrimSpace(pos[0]))] = strings.TrimSuffix(tsutil.Unquote(kw["url_prefix"]), "/")
}

func (x *extraction) collectRoutes(root *ts.Node, f extract.File) {
	for _, dec := range tsutil.FindKind(root, "decorated_definition") {
		fn := tsutil.Field(dec, "definition")
		if fn == nil {
			continue
		}
		for _, child := range tsutil.NamedChildren(dec) {
			if child.Kind() != "decorator" {
				continue
			}
			x.buildOperations(child, fn, f)
		}
	}
}

func (x *extraction) buildOperations(dec, fn *ts.Node, f extract.File) {
	call := firstCall(dec)
	if call == nil {
		return
	}
	target := tsutil.Field(call, "function")
	if target == nil || target.Kind() != "attribute" {
		return
	}
	attr := tsutil.Text(tsutil.Field(target, "attribute"), f.Src)
	varName := tsutil.Text(tsutil.Field(target, "object"), f.Src)

	var methods []string
	args := tsutil.Field(call, "arguments")
	kw := keywordArgs(args, f.Src)

	switch {
	case attr == "route":
		methods = parseStringList(kw["methods"])
		if len(methods) == 0 {
			methods = []string{"GET"} // Flask's default when methods is omitted
		}
		for i := range methods {
			methods[i] = strings.ToUpper(methods[i])
		}
	case shorthandMethods[attr] != "":
		methods = []string{shorthandMethods[attr]}
	default:
		return
	}

	pos := positionalArgs(args, f.Src)
	if len(pos) == 0 {
		return
	}
	rawPath := tsutil.Unquote(pos[0])

	bp := x.blueprints[varName]
	if varName != "app" && bp.name == "" {
		return
	}
	prov := ir.Provenance{Source: ir.SourceAST, File: f.Path, Line: tsutil.Line(dec), Detail: "flask route decorator"}
	path := extract.JoinPath(x.mounts[varName], bp.prefix, converterRe.ReplaceAllString(rawPath, "{$2}"))

	for _, method := range methods {
		op := ir.Operation{
			Method:      method,
			Path:        path,
			OperationID: tsutil.Text(tsutil.Field(fn, "name"), f.Src),
		}
		op.Attribute(prov, ir.Certain)
		if doc := docstring(fn, f.Src); doc != "" {
			op.Summary = strings.TrimSpace(strings.SplitN(doc, "\n", 2)[0])
		}
		x.readPathParams(&op, rawPath, prov)
		x.readHandler(&op, fn, f, prov)
		x.ops = append(x.ops, op)
	}
}

func (x *extraction) readPathParams(op *ir.Operation, rawPath string, prov ir.Provenance) {
	for _, m := range converterRe.FindAllStringSubmatch(rawPath, -1) {
		conv, name := m[1], m[2]
		t, ok := converterTypes[conv]
		conf := ir.Strong
		if !ok {
			t = [2]string{"string", ""} // Flask's default converter
			conf = ir.Moderate
		}
		s := &ir.Schema{Type: t[0], Format: t[1]}
		s.Attribute(prov, conf)
		p := ir.Param{Name: name, In: ir.InPath, Required: true, Schema: s}
		p.Attribute(prov, ir.Certain)
		op.Params = append(op.Params, p)
	}
}

// readHandler infers query params from request.args and statuses from returns.
func (x *extraction) readHandler(op *ir.Operation, fn *ts.Node, f extract.File, prov ir.Provenance) {
	statuses := map[int]bool{}
	body := false

	tsutil.Walk(fn, func(n *ts.Node) bool {
		switch n.Kind() {
		case "call":
			text := tsutil.Text(tsutil.Field(n, "function"), f.Src)
			switch {
			case strings.HasSuffix(text, "request.args.get"), strings.HasSuffix(text, "args.get"):
				if pos := positionalArgs(tsutil.Field(n, "arguments"), f.Src); len(pos) > 0 {
					x.addQueryParam(op, tsutil.Unquote(pos[0]), prov)
				}
			case strings.HasSuffix(text, "get_json"):
				body = true
			}
		case "subscript":
			value := tsutil.Text(tsutil.Field(n, "value"), f.Src)
			key := tsutil.Unquote(tsutil.Text(tsutil.Field(n, "subscript"), f.Src))
			switch {
			case strings.HasSuffix(value, "request.args"):
				x.addQueryParam(op, key, prov)
			case strings.HasSuffix(value, "request.json"):
				body = true
			}
		case "return_statement":
			// `return jsonify(x), 201` puts the status in a tuple.
			for _, c := range tsutil.NamedChildren(n) {
				if c.Kind() != "expression_list" {
					continue
				}
				for _, part := range tsutil.NamedChildren(c) {
					if code, err := strconv.Atoi(strings.TrimSpace(tsutil.Text(part, f.Src))); err == nil {
						statuses[code] = true
					}
				}
			}
		}
		return true
	})

	if body {
		s := &ir.Schema{Type: "object"}
		s.Attribute(prov, ir.Weak)
		op.RequestBody = s
		x.findings = append(x.findings, ir.Finding{
			Kind: "untyped_body", Severity: ir.SeverityWarn, Operation: op.Key(),
			Message: "handler reads a JSON body but its shape is not declared in code", At: prov,
		})
	}

	if len(statuses) == 0 {
		statuses[200] = true
		x.findings = append(x.findings, ir.Finding{
			Kind: "unknown_response", Severity: ir.SeverityWarn, Operation: op.Key(),
			Message: "no explicit status code found; assumed 200 with unknown body", At: prov,
		})
	}
	for code := range statuses {
		r := ir.Response{Status: code, Description: extract.StatusText(code)}
		r.Attribute(prov, ir.Moderate)
		op.Responses = append(op.Responses, r)
	}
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

// --- shared python helpers --------------------------------------------------

func firstCall(dec *ts.Node) *ts.Node {
	for _, c := range tsutil.NamedChildren(dec) {
		if c.Kind() == "call" {
			return c
		}
	}
	return nil
}

func keywordArgs(args *ts.Node, src []byte) map[string]string {
	out := map[string]string{}
	for _, a := range tsutil.NamedChildren(args) {
		if a.Kind() == "keyword_argument" {
			out[tsutil.Text(tsutil.Field(a, "name"), src)] = tsutil.Text(tsutil.Field(a, "value"), src)
		}
	}
	return out
}

func positionalArgs(args *ts.Node, src []byte) []string {
	var out []string
	for _, a := range tsutil.NamedChildren(args) {
		if a.Kind() != "keyword_argument" {
			out = append(out, tsutil.Text(a, src))
		}
	}
	return out
}

func parseStringList(raw string) []string {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "[") {
		return nil
	}
	var out []string
	for _, part := range strings.Split(strings.Trim(raw, "[]"), ",") {
		if v := tsutil.Unquote(part); v != "" {
			out = append(out, v)
		}
	}
	return out
}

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

func shortName(s string) string {
	if i := strings.LastIndex(s, "."); i >= 0 {
		return s[i+1:]
	}
	return s
}
