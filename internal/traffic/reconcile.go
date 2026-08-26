package traffic

import (
	"fmt"
	"sort"

	"github.com/venkatofl/scribe/internal/ir"
)

// ReconcileOptions controls how observations are fused into the spec.
type ReconcileOptions struct {
	Infer InferOptions

	// Threshold is the confidence at or above which a fact derived from source
	// code is trusted. Traffic fills in anything below it, and reports a
	// conflict rather than silently overwriting anything above it.
	Threshold ir.Confidence

	// AddUnknownEndpoints adds operations that traffic proves exist but the
	// scan never found.
	AddUnknownEndpoints bool
}

// Result summarises a reconciliation run.
type Result struct {
	Exchanges int
	Matched   int
	Unmatched int
	Refined   int
	Findings  []ir.Finding
}

// observation accumulates every exchange that mapped to one operation.
type observation struct {
	count      int
	source     string
	request    *Node
	responses  map[int]*Node
	queryNames map[string]*Node
	pathValues map[string]*Node
}

func newObservation() *observation {
	return &observation{
		request:    NewNode(),
		responses:  map[int]*Node{},
		queryNames: map[string]*Node{},
		pathValues: map[string]*Node{},
	}
}

// Reconcile fuses observed traffic into the API description.
func Reconcile(api *ir.API, exchanges []Exchange, opts ReconcileOptions) *Result {
	if opts.Threshold <= 0 {
		opts.Threshold = ir.Strong
	}
	opts.Infer = opts.Infer.withDefaults()

	res := &Result{Exchanges: len(exchanges)}
	byOp := map[int]*observation{}
	unmatched := map[string]*observation{}

	for _, ex := range exchanges {
		idx, bindings := Match(api.Operations, ex.Method, ex.Path)
		if idx < 0 {
			res.Unmatched++
			key := ex.Method + " " + Templatize(ex.Path)
			obs, ok := unmatched[key]
			if !ok {
				obs = newObservation()
				unmatched[key] = obs
			}
			absorb(obs, ex, nil)
			continue
		}
		res.Matched++
		obs, ok := byOp[idx]
		if !ok {
			obs = newObservation()
			byOp[idx] = obs
		}
		absorb(obs, ex, bindings)
	}

	for _, idx := range sortedInts(byOp) {
		res.Refined += applyObservation(api, &api.Operations[idx], byOp[idx], opts, res)
	}

	for i := range api.Operations {
		if _, seen := byOp[i]; !seen {
			res.Findings = append(res.Findings, ir.Finding{
				Kind: "never_observed", Severity: ir.SeverityInfo, Operation: api.Operations[i].Key(),
				Message: "declared in code but never seen in the captured traffic",
			})
		}
	}

	addShadowEndpoints(api, unmatched, opts, res)
	api.Sort()
	return res
}

// absorb folds one exchange into an operation's accumulated observations.
func absorb(obs *observation, ex Exchange, bindings map[string]string) {
	obs.count++
	if obs.source == "" {
		obs.source = ex.Source
	}

	if isJSON(ex.ReqMime) {
		obs.request.ObserveJSON(ex.ReqBody)
	}

	node, ok := obs.responses[ex.Status]
	if !ok {
		node = NewNode()
		obs.responses[ex.Status] = node
	}
	if isJSON(ex.RespMime) {
		node.ObserveJSON(ex.RespBody)
	} else {
		node.samples++ // the status itself is evidence even without a body
	}

	for name, values := range ex.Query {
		n, ok := obs.queryNames[name]
		if !ok {
			n = NewNode()
			obs.queryNames[name] = n
		}
		for _, v := range values {
			n.Observe(v)
		}
	}
	for name, value := range bindings {
		n, ok := obs.pathValues[name]
		if !ok {
			n = NewNode()
			obs.pathValues[name] = n
		}
		n.Observe(value)
	}
}

// applyObservation writes observed facts onto an operation and reports conflicts.
func applyObservation(api *ir.API, op *ir.Operation, obs *observation, opts ReconcileOptions, res *Result) int {
	prov := ir.Provenance{
		Source: ir.SourceTraffic, File: obs.source,
		Detail: fmt.Sprintf("observed in traffic (%d exchanges)", obs.count),
	}
	refined := 0

	refined += applyResponses(api, op, obs, prov, opts, res)
	refined += applyRequestBody(api, op, obs, prov, opts, res)
	refined += applyQueryParams(op, obs, prov, opts, res)
	refined += applyPathParams(op, obs, prov, opts)

	if refined > 0 {
		op.Attribute(prov, op.Confidence)
	}
	return refined
}

func applyResponses(api *ir.API, op *ir.Operation, obs *observation, prov ir.Provenance, opts ReconcileOptions, res *Result) int {
	refined := 0

	for _, status := range sortedInts(obs.responses) {
		node := obs.responses[status]
		observedSchema := node.Schema(prov, opts.Infer)

		idx := -1
		for i := range op.Responses {
			if op.Responses[i].Status == status {
				idx = i
				break
			}
		}
		if idx < 0 {
			r := ir.Response{Status: status, Description: statusText(status), Schema: observedSchema}
			r.Attribute(prov, node.confidence())
			op.Responses = append(op.Responses, r)
			res.Findings = append(res.Findings, ir.Finding{
				Kind: "undocumented_status", Severity: ir.SeverityWarn, Operation: op.Key(),
				Message: fmt.Sprintf("traffic returned %d, which the code does not declare", status),
				At:      prov,
			})
			refined++
			continue
		}

		existing := &op.Responses[idx]
		if existing.Schema == nil || existing.Schema.Confidence < opts.Threshold {
			existing.Schema = observedSchema
			existing.Attribute(prov, node.confidence())
			refined++
			continue
		}
		// The declared schema is trusted, so traffic only audits it.
		res.Findings = append(res.Findings, compareAgainstDeclared(api, op, existing.Schema, observedSchema, fmt.Sprintf("response %d", status), prov)...)
	}
	return refined
}

func applyRequestBody(api *ir.API, op *ir.Operation, obs *observation, prov ir.Provenance, opts ReconcileOptions, res *Result) int {
	if obs.request.Samples() == 0 {
		return 0
	}
	observed := obs.request.Schema(prov, opts.Infer)

	if op.RequestBody == nil || op.RequestBody.Confidence < opts.Threshold {
		op.RequestBody = observed
		return 1
	}
	res.Findings = append(res.Findings, compareAgainstDeclared(api, op, op.RequestBody, observed, "request body", prov)...)
	return 0
}

func applyQueryParams(op *ir.Operation, obs *observation, prov ir.Provenance, opts ReconcileOptions, res *Result) int {
	refined := 0

	for _, name := range sortedKeys(obs.queryNames) {
		node := obs.queryNames[name]
		idx := paramIndex(op.Params, name, ir.InQuery)

		if idx < 0 {
			s := node.Schema(prov, opts.Infer)
			p := ir.Param{Name: name, In: ir.InQuery, Schema: s}
			p.Attribute(prov, node.confidence())
			op.Params = append(op.Params, p)
			res.Findings = append(res.Findings, ir.Finding{
				Kind: "undocumented_query_param", Severity: ir.SeverityWarn, Operation: op.Key(),
				Message: fmt.Sprintf("clients send %q but the handler does not declare it", name),
				At:      prov,
			})
			refined++
			continue
		}

		p := &op.Params[idx]
		if p.Schema == nil || p.Schema.Confidence < opts.Threshold {
			p.Schema = node.Schema(prov, opts.Infer)
			p.Attribute(prov, node.confidence())
			refined++
			continue
		}
		if drift := enumDrift(p.Schema, node); len(drift) > 0 {
			res.Findings = append(res.Findings, ir.Finding{
				Kind: "enum_drift", Severity: ir.SeverityWarn, Operation: op.Key(),
				Message: fmt.Sprintf("parameter %q received values outside its declared enum: %v", name, drift),
				At:      prov,
			})
		}
	}

	// Declared parameters that no client ever sent are worth flagging as dead.
	for i := range op.Params {
		p := &op.Params[i]
		if p.In != ir.InQuery {
			continue
		}
		if _, seen := obs.queryNames[p.Name]; !seen {
			res.Findings = append(res.Findings, ir.Finding{
				Kind: "unused_query_param", Severity: ir.SeverityInfo, Operation: op.Key(),
				Message: fmt.Sprintf("parameter %q was never sent in the captured traffic", p.Name),
				At:      prov,
			})
		}
	}
	return refined
}

// applyPathParams sharpens untyped path parameters using the values observed
// in real URLs.
func applyPathParams(op *ir.Operation, obs *observation, prov ir.Provenance, opts ReconcileOptions) int {
	refined := 0
	for name, node := range obs.pathValues {
		idx := paramIndex(op.Params, name, ir.InPath)
		if idx < 0 {
			continue
		}
		p := &op.Params[idx]
		if p.Schema != nil && p.Schema.Confidence >= opts.Threshold {
			continue
		}
		s := node.Schema(prov, opts.Infer)
		// Path segments arrive as strings; only a format is new information.
		s.Type = "string"
		s.Enum = nil
		if s.Format == "" && p.Schema != nil {
			s.Format = p.Schema.Format
		}
		p.Schema = s
		refined++
	}
	return refined
}

// compareAgainstDeclared audits a trusted schema against what traffic shows,
// resolving component references so field drift is visible.
func compareAgainstDeclared(api *ir.API, op *ir.Operation, declared, observed *ir.Schema, where string, prov ir.Provenance) []ir.Finding {
	resolved := resolve(api, declared)
	if resolved == nil || observed == nil {
		return nil
	}
	// Compare the element schema for collections.
	if resolved.Type == "array" && observed.Type == "array" {
		return compareAgainstDeclared(api, op, resolved.Items, observed.Items, where+" item", prov)
	}
	if len(resolved.Properties) == 0 || len(observed.Properties) == 0 {
		return nil
	}

	var out []ir.Finding
	for _, name := range sortedKeys(observed.Properties) {
		if _, ok := resolved.Properties[name]; !ok {
			out = append(out, ir.Finding{
				Kind: "undocumented_field", Severity: ir.SeverityWarn, Operation: op.Key(),
				Message: fmt.Sprintf("%s contains field %q in traffic but not in the declared schema", where, name),
				At:      prov,
			})
		}
	}
	for _, name := range sortedKeys(resolved.Properties) {
		obsField, ok := observed.Properties[name]
		if !ok {
			out = append(out, ir.Finding{
				Kind: "unobserved_field", Severity: ir.SeverityInfo, Operation: op.Key(),
				Message: fmt.Sprintf("%s declares field %q but no observed payload contained it", where, name),
				At:      prov,
			})
			continue
		}
		declField := resolve(api, resolved.Properties[name])
		if declField == nil {
			continue
		}
		if obsField.Nullable && !declField.Nullable {
			out = append(out, ir.Finding{
				Kind: "unexpected_null", Severity: ir.SeverityWarn, Operation: op.Key(),
				Message: fmt.Sprintf("%s field %q is not declared nullable but traffic returned null", where, name),
				At:      prov,
			})
		}
		if declField.Type == "" || obsField.Type == "" {
			continue
		}
		if declField.Type != obsField.Type {
			out = append(out, ir.Finding{
				Kind: "field_type_drift", Severity: ir.SeverityWarn, Operation: op.Key(),
				Message: fmt.Sprintf("%s field %q is declared %s but traffic returned %s", where, name, declField.Type, obsField.Type),
				At:      prov,
			})
		}
	}
	return out
}

// addShadowEndpoints records paths that traffic proves exist but code does not.
func addShadowEndpoints(api *ir.API, unmatched map[string]*observation, opts ReconcileOptions, res *Result) {
	for _, key := range sortedKeys(unmatched) {
		obs := unmatched[key]
		prov := ir.Provenance{
			Source: ir.SourceTraffic, File: obs.source,
			Detail: fmt.Sprintf("observed in traffic (%d exchanges)", obs.count),
		}
		res.Findings = append(res.Findings, ir.Finding{
			Kind: "shadow_endpoint", Severity: ir.SeverityWarn, Operation: key,
			Message: "traffic hit this endpoint but no route was found in the scanned source",
			At:      prov,
		})
		if !opts.AddUnknownEndpoints {
			continue
		}

		method, path := splitKey(key)
		op := ir.Operation{Method: method, Path: path}
		op.Attribute(prov, ir.Moderate)
		for _, status := range sortedInts(obs.responses) {
			node := obs.responses[status]
			r := ir.Response{Status: status, Description: statusText(status), Schema: node.Schema(prov, opts.Infer)}
			r.Attribute(prov, node.confidence())
			op.Responses = append(op.Responses, r)
		}
		for _, name := range sortedKeys(obs.queryNames) {
			p := ir.Param{Name: name, In: ir.InQuery, Schema: obs.queryNames[name].Schema(prov, opts.Infer)}
			p.Attribute(prov, ir.Moderate)
			op.Params = append(op.Params, p)
		}
		api.Operations = append(api.Operations, op)
	}
}

// enumDrift returns observed values missing from a declared enum.
func enumDrift(declared *ir.Schema, node *Node) []string {
	if declared == nil || len(declared.Enum) == 0 {
		return nil
	}
	allowed := map[string]bool{}
	for _, v := range declared.Enum {
		allowed[v] = true
	}
	var out []string
	for v := range node.strings {
		if v != "\x00overflow" && !allowed[v] {
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

func resolve(api *ir.API, s *ir.Schema) *ir.Schema {
	if s == nil {
		return nil
	}
	if s.Ref == "" {
		return s
	}
	return api.Components[s.Ref]
}

func paramIndex(params []ir.Param, name string, in ir.In) int {
	for i := range params {
		if params[i].Name == name && params[i].In == in {
			return i
		}
	}
	return -1
}

func splitKey(key string) (method, path string) {
	for i := 0; i < len(key); i++ {
		if key[i] == ' ' {
			return key[:i], key[i+1:]
		}
	}
	return key, "/"
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedInts[V any](m map[int]V) []int {
	out := make([]int, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Ints(out)
	return out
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
