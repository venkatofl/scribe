package traffic_test

import (
	"testing"

	"github.com/venkatofl/scribe/internal/ir"
	"github.com/venkatofl/scribe/internal/traffic"
)

func exchange(method, path string, status int, respBody string) traffic.Exchange {
	return traffic.Exchange{
		Method: method, Path: path, Status: status,
		RespMime: "application/json", RespBody: []byte(respBody),
		Source: "test.har",
	}
}

// declaredAPI mirrors a scan result: a typed response plus an unknown one.
func declaredAPI() *ir.API {
	order := &ir.Schema{Type: "object", Properties: map[string]*ir.Schema{
		"id":    {Type: "string", Tracked: ir.Tracked{Confidence: ir.Strong}},
		"total": {Type: "number", Tracked: ir.Tracked{Confidence: ir.Strong}},
	}}
	order.Confidence = ir.Strong

	typed := ir.Operation{
		Method: "GET", Path: "/orders/{id}",
		Params:    []ir.Param{{Name: "id", In: ir.InPath, Required: true, Schema: &ir.Schema{Type: "string"}, Tracked: ir.Tracked{Confidence: ir.Certain}}},
		Responses: []ir.Response{{Status: 200, Schema: &ir.Schema{Ref: "Order", Tracked: ir.Tracked{Confidence: ir.Strong}}, Tracked: ir.Tracked{Confidence: ir.Strong}}},
		Tracked:   ir.Tracked{Confidence: ir.Certain},
	}
	unknown := ir.Operation{
		Method:    "DELETE",
		Path:      "/orders/{id}",
		Responses: []ir.Response{{Status: 200, Description: "OK", Tracked: ir.Tracked{Confidence: ir.Unknown}}},
		Tracked:   ir.Tracked{Confidence: ir.Certain},
	}

	return &ir.API{
		Operations: []ir.Operation{typed, unknown},
		Components: map[string]*ir.Schema{"Order": order},
	}
}

func findingKinds(res *traffic.Result) map[string]string {
	out := map[string]string{}
	for _, f := range res.Findings {
		out[f.Kind] = f.Message
	}
	return out
}

func TestTrafficFillsUnknownResponses(t *testing.T) {
	api := declaredAPI()
	res := traffic.Reconcile(api, []traffic.Exchange{
		exchange("DELETE", "/orders/1", 200, `{"deleted":true}`),
		exchange("DELETE", "/orders/2", 200, `{"deleted":true}`),
	}, traffic.ReconcileOptions{})

	if res.Refined == 0 {
		t.Fatal("expected traffic to refine the unknown response")
	}
	for _, op := range api.Operations {
		if op.Key() != "DELETE /orders/{id}" {
			continue
		}
		schema := op.Responses[0].Schema
		if schema == nil || schema.Properties["deleted"] == nil {
			t.Fatalf("unknown response was not filled from traffic: %+v", schema)
		}
		if op.Responses[0].From[len(op.Responses[0].From)-1].Source != ir.SourceTraffic {
			t.Error("refined response is not attributed to traffic")
		}
	}
}

// A schema the code states confidently must be audited, never overwritten.
func TestTrafficAuditsButDoesNotOverwriteTypedSchemas(t *testing.T) {
	api := declaredAPI()
	res := traffic.Reconcile(api, []traffic.Exchange{
		exchange("GET", "/orders/1", 200, `{"id":"1","total":null,"extra":7}`),
	}, traffic.ReconcileOptions{})

	kinds := findingKinds(res)
	if _, ok := kinds["undocumented_field"]; !ok {
		t.Errorf("extra field was not reported; got %v", kinds)
	}
	if _, ok := kinds["unexpected_null"]; !ok {
		t.Errorf("null in a non-nullable field was not reported; got %v", kinds)
	}
	if api.Operations[0].Responses[0].Schema.Ref != "Order" {
		t.Error("declared schema reference was overwritten by traffic")
	}
}

func TestTrafficReportsFieldTypeDrift(t *testing.T) {
	api := declaredAPI()
	res := traffic.Reconcile(api, []traffic.Exchange{
		exchange("GET", "/orders/1", 200, `{"id":"1","total":"49.50"}`),
	}, traffic.ReconcileOptions{})

	if _, ok := findingKinds(res)["field_type_drift"]; !ok {
		t.Errorf("number-to-string drift was not reported; got %v", findingKinds(res))
	}
}

func TestTrafficReportsUndocumentedStatus(t *testing.T) {
	api := declaredAPI()
	res := traffic.Reconcile(api, []traffic.Exchange{
		exchange("GET", "/orders/999", 404, `{"detail":"not found"}`),
	}, traffic.ReconcileOptions{})

	if _, ok := findingKinds(res)["undocumented_status"]; !ok {
		t.Errorf("undeclared 404 was not reported; got %v", findingKinds(res))
	}
	var has404 bool
	for _, r := range api.Operations[0].Responses {
		if r.Status == 404 {
			has404 = true
		}
	}
	if !has404 {
		t.Error("observed 404 was not added to the operation")
	}
}

func TestTrafficAddsUndocumentedQueryParams(t *testing.T) {
	api := declaredAPI()
	ex := exchange("GET", "/orders/1", 200, `{"id":"1","total":1}`)
	ex.Query = map[string][]string{"expand": {"items"}}

	res := traffic.Reconcile(api, []traffic.Exchange{ex}, traffic.ReconcileOptions{})
	if _, ok := findingKinds(res)["undocumented_query_param"]; !ok {
		t.Errorf("undeclared query param was not reported; got %v", findingKinds(res))
	}

	var found bool
	for _, p := range api.Operations[0].Params {
		if p.Name == "expand" && p.In == ir.InQuery {
			found = true
		}
	}
	if !found {
		t.Error("observed query param was not added")
	}
}

func TestShadowEndpointsAreReportedAndOptionallyAdded(t *testing.T) {
	api := declaredAPI()
	before := len(api.Operations)

	res := traffic.Reconcile(api, []traffic.Exchange{
		exchange("POST", "/orders/1/refunds", 201, `{"refund":"r1"}`),
	}, traffic.ReconcileOptions{})

	if res.Unmatched != 1 {
		t.Errorf("unmatched = %d, want 1", res.Unmatched)
	}
	if _, ok := findingKinds(res)["shadow_endpoint"]; !ok {
		t.Errorf("shadow endpoint was not reported; got %v", findingKinds(res))
	}
	if len(api.Operations) != before {
		t.Error("shadow endpoints must not be added unless requested")
	}

	api2 := declaredAPI()
	traffic.Reconcile(api2, []traffic.Exchange{
		exchange("POST", "/orders/1/refunds", 201, `{"refund":"r1"}`),
	}, traffic.ReconcileOptions{AddUnknownEndpoints: true})

	var added bool
	for _, op := range api2.Operations {
		if op.Key() == "POST /orders/{id}/refunds" {
			added = true
		}
	}
	if !added {
		t.Error("AddUnknownEndpoints did not add the observed endpoint")
	}
}

func TestNeverObservedOperationsAreFlagged(t *testing.T) {
	api := declaredAPI()
	res := traffic.Reconcile(api, []traffic.Exchange{
		exchange("GET", "/orders/1", 200, `{"id":"1","total":1}`),
	}, traffic.ReconcileOptions{})

	if _, ok := findingKinds(res)["never_observed"]; !ok {
		t.Errorf("the untouched DELETE was not flagged; got %v", findingKinds(res))
	}
}

func TestEnumDriftReported(t *testing.T) {
	api := declaredAPI()
	declared := &ir.Schema{Type: "string", Enum: []string{"paid", "pending"}}
	declared.Confidence = ir.Strong
	p := ir.Param{Name: "status", In: ir.InQuery, Schema: declared}
	p.Confidence = ir.Strong
	api.Operations[0].Params = append(api.Operations[0].Params, p)

	ex := exchange("GET", "/orders/1", 200, `{"id":"1","total":1}`)
	ex.Query = map[string][]string{"status": {"refunded"}}

	res := traffic.Reconcile(api, []traffic.Exchange{ex}, traffic.ReconcileOptions{})
	if _, ok := findingKinds(res)["enum_drift"]; !ok {
		t.Errorf("value outside the declared enum was not reported; got %v", findingKinds(res))
	}
}
