package scan_test

import (
	"context"
	"testing"

	"github.com/venkatofl/scribe/internal/ir"
	"github.com/venkatofl/scribe/internal/scan"
)

func run(t *testing.T, root string) *scan.Report {
	t.Helper()
	rep, err := scan.Run(context.Background(), scan.Options{Root: root, Title: "test", Version: "1.0.0"})
	if err != nil {
		t.Fatalf("scan %s: %v", root, err)
	}
	return rep
}

func find(t *testing.T, api *ir.API, key string) ir.Operation {
	t.Helper()
	for _, op := range api.Operations {
		if op.Key() == key {
			return op
		}
	}
	var keys []string
	for _, op := range api.Operations {
		keys = append(keys, op.Key())
	}
	t.Fatalf("operation %q not found; got %v", key, keys)
	return ir.Operation{}
}

func param(t *testing.T, op ir.Operation, name string) ir.Param {
	t.Helper()
	for _, p := range op.Params {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("param %q not found on %s", name, op.Key())
	return ir.Param{}
}

func TestFastAPIRoutesAndPrefixes(t *testing.T) {
	rep := run(t, "../../testdata/fastapi")

	if got, want := len(rep.API.Operations), 5; got != want {
		t.Fatalf("operations = %d, want %d", got, want)
	}
	// include_router(prefix="/v1") must compose with APIRouter(prefix="/orders").
	op := find(t, rep.API, "GET /v1/orders/{order_id}")

	if p := param(t, op, "order_id"); p.In != ir.InPath || !p.Required {
		t.Errorf("order_id = %+v, want required path param", p)
	}
	if op.Responses[0].Schema.Ref != "Order" {
		t.Errorf("response ref = %q, want Order", op.Responses[0].Schema.Ref)
	}
}

func TestFastAPIPydanticModels(t *testing.T) {
	rep := run(t, "../../testdata/fastapi")

	order, ok := rep.API.Components["Order"]
	if !ok {
		t.Fatal("Order model was not extracted")
	}
	if order.Properties["items"].Type != "array" {
		t.Errorf("items type = %q, want array", order.Properties["items"].Type)
	}
	if order.Properties["items"].Items.Ref != "Item" {
		t.Errorf("items element ref = %q, want Item", order.Properties["items"].Items.Ref)
	}
	if order.Properties["created_at"].Format != "date-time" {
		t.Errorf("created_at format = %q, want date-time", order.Properties["created_at"].Format)
	}
	if !order.Properties["status"].Nullable && len(order.Required) == 0 {
		t.Error("expected Field(...) properties to be marked required")
	}
}

func TestFastAPIStatusCodeAndBody(t *testing.T) {
	rep := run(t, "../../testdata/fastapi")
	op := find(t, rep.API, "POST /v1/orders")

	if op.RequestBody == nil || op.RequestBody.Ref != "CreateOrder" {
		t.Fatalf("request body = %+v, want ref CreateOrder", op.RequestBody)
	}
	if op.Responses[0].Status != 201 {
		t.Errorf("status = %d, want 201", op.Responses[0].Status)
	}
}

func TestFastAPIReportsUnknowns(t *testing.T) {
	rep := run(t, "../../testdata/fastapi")

	kinds := map[string]bool{}
	for _, f := range rep.API.Findings {
		kinds[f.Kind] = true
	}
	// The DELETE handler has an untyped `reason` arg and no response model.
	for _, want := range []string{"untyped_param", "unknown_response"} {
		if !kinds[want] {
			t.Errorf("missing finding %q; got %v", want, kinds)
		}
	}
}

func TestExpressRoutesAndMounts(t *testing.T) {
	rep := run(t, "../../testdata/express")

	if got, want := len(rep.API.Operations), 5; got != want {
		t.Fatalf("operations = %d, want %d", got, want)
	}
	// app.use('/api/users', router) must prefix the router's own routes.
	op := find(t, rep.API, "GET /api/users/{userId}")
	if p := param(t, op, "userId"); p.In != ir.InPath {
		t.Errorf("userId in = %q, want path", p.In)
	}

	var statuses []int
	for _, r := range op.Responses {
		statuses = append(statuses, r.Status)
	}
	if len(statuses) != 2 {
		t.Errorf("statuses = %v, want both 200 and 404", statuses)
	}
}

func TestExpressDestructuredQueryParams(t *testing.T) {
	rep := run(t, "../../testdata/express")
	op := find(t, rep.API, "GET /api/users")

	for _, name := range []string{"page", "limit"} {
		p := param(t, op, name)
		if p.In != ir.InQuery {
			t.Errorf("%s in = %q, want query", name, p.In)
		}
		if p.Confidence >= ir.Strong {
			t.Errorf("%s confidence = %v; inferred params must not claim high confidence", name, p.Confidence)
		}
	}
}

func TestExpressBodyInferenceIsLowConfidence(t *testing.T) {
	rep := run(t, "../../testdata/express")
	op := find(t, rep.API, "POST /api/users")

	if op.RequestBody == nil {
		t.Fatal("expected a request body inferred from req.body destructuring")
	}
	if _, ok := op.RequestBody.Properties["email"]; !ok {
		t.Errorf("body properties = %v, want email", op.RequestBody.Properties)
	}
	if op.RequestBody.Confidence > ir.Weak {
		t.Errorf("body confidence = %v, want <= Weak", op.RequestBody.Confidence)
	}
}

func TestScanIsDeterministic(t *testing.T) {
	a := run(t, "../../testdata/fastapi").API
	b := run(t, "../../testdata/fastapi").API

	if len(a.Operations) != len(b.Operations) {
		t.Fatalf("operation counts differ: %d vs %d", len(a.Operations), len(b.Operations))
	}
	for i := range a.Operations {
		if a.Operations[i].Key() != b.Operations[i].Key() {
			t.Fatalf("ordering differs at %d: %q vs %q", i, a.Operations[i].Key(), b.Operations[i].Key())
		}
	}
}
