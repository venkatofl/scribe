package scan_test

import (
	"testing"

	"github.com/venkatofl/scribe/internal/ir"
)

func TestFlaskRoutesAndConverters(t *testing.T) {
	rep := run(t, "../../testdata/flask")

	// GET /healthz is removed by testdata/flask/scribe.lock.
	if got := len(rep.API.Operations); got != 4 {
		t.Fatalf("operations = %d, want 4", got)
	}
	// One decorator with methods=["GET","DELETE"] must yield two operations.
	find(t, rep.API, "GET /v2/catalog/items/{item_id}")
	op := find(t, rep.API, "DELETE /v2/catalog/items/{item_id}")

	if p := param(t, op, "item_id"); p.Schema.Type != "integer" {
		t.Errorf("<int:item_id> type = %q, want integer", p.Schema.Type)
	}
}

func TestFlaskQueryParamsFromRequestArgs(t *testing.T) {
	rep := run(t, "../../testdata/flask")
	op := find(t, rep.API, "GET /v2/catalog/items")

	for _, name := range []string{"q", "page"} {
		if p := param(t, op, name); p.In != ir.InQuery {
			t.Errorf("%s in = %q, want query", name, p.In)
		}
	}
}

func TestGoChiRouteBlocksCompose(t *testing.T) {
	rep := run(t, "../../testdata/golang")

	if got := len(rep.API.Operations); got != 4 {
		t.Fatalf("operations = %d, want 4", got)
	}
	// r.Route("/v1", ...) nests via a closure, not a variable.
	op := find(t, rep.API, "GET /v1/invoices/{invoiceID}")
	if p := param(t, op, "invoiceID"); p.In != ir.InPath {
		t.Errorf("invoiceID in = %q, want path", p.In)
	}
}

func TestGoStructsBecomeComponents(t *testing.T) {
	rep := run(t, "../../testdata/golang")

	inv, ok := rep.API.Components["Invoice"]
	if !ok {
		t.Fatal("Invoice struct was not extracted")
	}
	if inv.Properties["amount_due"].Type != "number" {
		t.Errorf("amount_due = %+v, want number", inv.Properties["amount_due"])
	}
	if inv.Properties["issued_at"].Format != "date-time" {
		t.Errorf("issued_at format = %q, want date-time", inv.Properties["issued_at"].Format)
	}
	if inv.Properties["lines"].Items.Ref != "Line" {
		t.Errorf("lines element = %+v, want ref Line", inv.Properties["lines"].Items)
	}
	// `Note *string json:"note,omitempty"` must not be required.
	for _, r := range inv.Required {
		if r == "note" {
			t.Error("omitempty pointer field should not be required")
		}
	}
}

func TestGoBoundRequestBodyResolvesToStruct(t *testing.T) {
	rep := run(t, "../../testdata/golang")
	op := find(t, rep.API, "POST /v1/invoices")

	if op.RequestBody == nil || op.RequestBody.Ref != "CreateInvoice" {
		t.Fatalf("request body = %+v, want ref CreateInvoice", op.RequestBody)
	}
	var created bool
	for _, r := range op.Responses {
		if r.Status == 201 {
			created = true
		}
	}
	if !created {
		t.Error("http.StatusCreated was not detected")
	}
}

func TestNestControllerPrefixAndDecorators(t *testing.T) {
	rep := run(t, "../../testdata/nestjs")

	if got := len(rep.API.Operations); got != 4 {
		t.Fatalf("operations = %d, want 4", got)
	}
	op := find(t, rep.API, "GET /projects/{projectId}")
	if p := param(t, op, "projectId"); p.In != ir.InPath {
		t.Errorf("projectId in = %q, want path", p.In)
	}
	// Promise<T> must be unwrapped before the schema is derived.
	if op.Responses[0].Schema.Ref != "ProjectResponse" {
		t.Errorf("response = %+v, want ref ProjectResponse", op.Responses[0].Schema)
	}
}

func TestNestHttpCodeAndBody(t *testing.T) {
	rep := run(t, "../../testdata/nestjs")

	if op := find(t, rep.API, "DELETE /projects/{projectId}"); op.Responses[0].Status != 204 {
		t.Errorf("status = %d, want 204 from @HttpCode", op.Responses[0].Status)
	}
	op := find(t, rep.API, "POST /projects")
	if op.RequestBody == nil || op.RequestBody.Ref != "CreateProjectDto" {
		t.Fatalf("request body = %+v, want ref CreateProjectDto", op.RequestBody)
	}
	dto, ok := rep.API.Components["CreateProjectDto"]
	if !ok {
		t.Fatal("CreateProjectDto was not extracted")
	}
	for _, r := range dto.Required {
		if r == "archived" {
			t.Error("optional property `archived?` should not be required")
		}
	}
}

func TestSpringMappingsAndTypes(t *testing.T) {
	rep := run(t, "../../testdata/spring")

	if got := len(rep.API.Operations); got != 4 {
		t.Fatalf("operations = %d, want 4", got)
	}
	op := find(t, rep.API, "GET /api/subscriptions/{subscriptionId}")
	if p := param(t, op, "subscriptionId"); p.Schema.Format != "uuid" {
		t.Errorf("subscriptionId format = %q, want uuid", p.Schema.Format)
	}
	// ResponseEntity<T> must be unwrapped.
	if op.Responses[0].Schema.Ref != "Subscription" {
		t.Errorf("response = %+v, want ref Subscription", op.Responses[0].Schema)
	}
}

func TestSpringRequestParamOptionality(t *testing.T) {
	rep := run(t, "../../testdata/spring")
	op := find(t, rep.API, "GET /api/subscriptions")

	if p := param(t, op, "plan"); p.Required {
		t.Error("required = false should make plan optional")
	}
	if p := param(t, op, "limit"); p.Required {
		t.Error("a defaultValue should make limit optional")
	}
}

func TestSpringResponseStatusAndRecords(t *testing.T) {
	rep := run(t, "../../testdata/spring")

	if op := find(t, rep.API, "POST /api/subscriptions"); op.Responses[0].Status != 201 {
		t.Errorf("status = %d, want 201 from @ResponseStatus", op.Responses[0].Status)
	}
	rec, ok := rep.API.Components["Subscription"]
	if !ok {
		t.Fatal("Subscription record was not extracted")
	}
	if rec.Properties["seats"].Type != "integer" {
		t.Errorf("seats = %+v, want integer", rec.Properties["seats"])
	}
	if rec.Properties["renewsAt"].Format != "date-time" {
		t.Errorf("renewsAt format = %q, want date-time", rec.Properties["renewsAt"].Format)
	}
}

func TestSpringHeaderParam(t *testing.T) {
	rep := run(t, "../../testdata/spring")
	op := find(t, rep.API, "DELETE /api/subscriptions/{subscriptionId}")

	if p := param(t, op, "X-Reason"); p.In != ir.InHeader {
		t.Errorf("X-Reason in = %q, want header", p.In)
	}
}
